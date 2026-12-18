//go:build linux

package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/buildwarden/buildwarden-driver-firecracker/tools/build-link/report"
)

// foreignType is an ethertype nothing on a build segment speaks (IEEE
// 802.1 local experimental).
const foreignType = 0x88b5

// gateway is the default route's gateway, the relay, from /proc/net/route.
func gateway() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		if len(fl) < 3 || fl[1] != "00000000" {
			continue
		}
		var gw uint32
		if _, err := fmt.Sscanf(fl[2], "%x", &gw); err == nil {
			b := make([]byte, 4)
			binary.LittleEndian.PutUint32(b, gw)
			return net.IP(b).String()
		}
	}
	return ""
}

// link is the build VM's one interface other than loopback.
func link() (*net.Interface, net.IP, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, nil, err
	}
	for i := range ifs {
		if ifs[i].Flags&net.FlagLoopback != 0 || len(ifs[i].HardwareAddr) != 6 {
			continue
		}
		addrs, err := ifs[i].Addrs()
		if err != nil {
			return nil, nil, err
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				return &ifs[i], n.IP.To4(), nil
			}
		}
	}
	return nil, nil, fmt.Errorf("no IPv4 interface")
}

func htons(v uint16) uint16 { return v<<8 | v>>8 }

// sweep asks for each address by ARP and sends a frame of foreignType, and
// records every MAC that answers either.
func sweep(res *report.Result, addrs []string) {
	ifi, me, err := link()
	if err != nil {
		res.Err = "sweep: " + err.Error()
		return
	}
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW, int(htons(unix.ETH_P_ALL)))
	if err != nil {
		res.Err = "sweep: " + err.Error()
		return
	}
	defer unix.Close(fd)
	if err := unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: htons(unix.ETH_P_ALL),
		Ifindex: ifi.Index}); err != nil {
		res.Err = "sweep: " + err.Error()
		return
	}
	bcast := []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
	send := func(frame []byte) {
		to := &unix.SockaddrLinklayer{Ifindex: ifi.Index, Halen: 6}
		copy(to.Addr[:], bcast)
		_ = unix.Sendto(fd, frame, 0, to)
	}
	gw := gateway()
	for _, a := range append([]string{gw}, addrs...) {
		if ip := net.ParseIP(a).To4(); ip != nil {
			send(arpRequest(ifi.HardwareAddr, me, ip))
		}
	}
	send(etherFrame(bcast, ifi.HardwareAddr, foreignType, []byte("build-link")))
	res.Replies = map[string][]string{}
	listen(fd, ifi.HardwareAddr, 2*time.Second, func(src net.HardwareAddr, typ uint16,
		payload []byte) {
		switch {
		case typ == unix.ETH_P_ARP && len(payload) >= 28 &&
			binary.BigEndian.Uint16(payload[6:8]) == 2:
			ip := net.IP(payload[14:18]).String()
			res.Replies[ip] = appendNew(res.Replies[ip], src.String())
			if ip == gw {
				res.RelayMAC = src.String()
			}
		case typ == foreignType:
			res.Foreign = appendNew(res.Foreign, src.String())
		}
	})
}

func appendNew(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// listen reads frames for d, passing each not sent by me to f.
func listen(fd int, me net.HardwareAddr, d time.Duration,
	f func(net.HardwareAddr, uint16, []byte)) {
	tv := unix.NsecToTimeval((200 * time.Millisecond).Nanoseconds())
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
	buf := make([]byte, 2048)
	for end := time.Now().Add(d); time.Now().Before(end); {
		n, _, err := unix.Recvfrom(fd, buf, 0)
		if err != nil || n < 14 {
			continue
		}
		src := net.HardwareAddr(append([]byte(nil), buf[6:12]...))
		if src.String() == me.String() {
			continue
		}
		f(src, binary.BigEndian.Uint16(buf[12:14]), buf[14:n])
	}
}

func etherFrame(dst, src []byte, typ uint16, payload []byte) []byte {
	f := append(append(append([]byte{}, dst...), src...), byte(typ>>8), byte(typ))
	f = append(f, payload...)
	for len(f) < 60 {
		f = append(f, 0)
	}
	return f
}

func arpRequest(mac net.HardwareAddr, me, target net.IP) []byte {
	p := []byte{0, 1, 8, 0, 6, 4, 0, 1}
	p = append(p, mac...)
	p = append(p, me...)
	p = append(p, 0, 0, 0, 0, 0, 0)
	p = append(p, target...)
	return etherFrame([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, mac, unix.ETH_P_ARP, p)
}
