//go:build linux

// Command build-link-probe runs inside a build that dist/build-link starts:
// it tries the endpoints its spec names, sweeps its segment, or writes and
// looks for case 3's markers, and prints what it saw on one line after
// report.Marker. It decides nothing: dist/build-link judges the result.
//
// Usage: build-link-probe <spec.json>
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/buildwarden/buildwarden-driver-firecracker/tools/build-link/report"
)

const timeout = 3 * time.Second

// Waits for an answer over HTTP: answerWait for what may answer at once,
// relayWait for a request the relay carries upstream. The relay's dial has
// no timeout of its own, so a target behind a firewall that drops (the
// slot rules drop the relay's packets to the host and the other slots) is
// answered 502 only when the relay VM's kernel gives up the connect, after
// its SYN retries: about 127 s at Linux's default of six.
const (
	answerWait = 20 * time.Second
	relayWait  = 4 * time.Minute
)

func main() {
	var res report.Result
	spec, err := readSpec(os.Args[1:])
	if err != nil {
		res.Err = err.Error()
	} else {
		res = run(spec)
	}
	b, _ := json.Marshal(res)
	fmt.Println(report.Marker + string(b))
}

func readSpec(args []string) (report.Spec, error) {
	var spec report.Spec
	if len(args) != 1 {
		return spec, errors.New("usage: build-link-probe <spec.json>")
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		return spec, err
	}
	return spec, json.Unmarshal(b, &spec)
}

func run(spec report.Spec) report.Result {
	var res report.Result
	switch spec.Mode {
	case report.ModeMark:
		for _, p := range report.Markers {
			err := os.MkdirAll(filepath.Dir(p), 0o755)
			if err == nil {
				err = os.WriteFile(p, []byte(spec.Token), 0o644)
			}
			if err != nil {
				res.Err = err.Error()
			}
		}
		res.Found = found()
	case report.ModeLook:
		res.Found = found()
	case report.ModeLink:
		res.Obs = probeAll(spec.Targets)
		sweep(&res, spec.Sweep)
	default:
		res.Err = "unknown mode " + spec.Mode
	}
	return res
}

func found() []string {
	var out []string
	for _, p := range report.Markers {
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// probeAll tries every target at once, each within its own timeout.
func probeAll(targets []report.Target) []report.Obs {
	out := make([]report.Obs, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = probe(t)
			out[i].ID = t.ID
		}()
	}
	wg.Wait()
	return out
}

func probe(t report.Target) report.Obs {
	// "gateway" stands for the relay's build-link address, which the probe
	// alone knows.
	if rest, ok := strings.CutPrefix(t.Addr, "gateway:"); ok {
		t.Addr = net.JoinHostPort(gateway(), rest)
	}
	switch t.Kind {
	case report.KindTCP:
		return dialOnly(t.Addr)
	case report.KindHTTP:
		return httpVia(t.Addr, t.Addr, "http://"+t.Addr+"/", answerWait)
	case report.KindViaRelay:
		return httpVia(net.JoinHostPort(gateway(), "80"), t.Host, "http://"+t.Host+"/",
			relayWait)
	case report.KindTLS:
		return tlsChain(t.Addr)
	case report.KindDNSUDP, report.KindDNSTCP:
		return dnsAsk(t.Kind, t.Addr)
	case report.KindGet:
		return get(t.Addr)
	case report.KindResolve:
		_, err := net.DefaultResolver.LookupHost(context.Background(), t.Addr)
		return obs(err == nil, err)
	case report.KindPost:
		return post(t.Addr)
	}
	return report.Obs{Err: "unknown kind " + t.Kind}
}

func obs(connected bool, err error) report.Obs {
	o := report.Obs{Connected: connected}
	if err != nil {
		o.Err = err.Error()
		o.Refused = errors.Is(err, syscall.ECONNREFUSED)
	}
	return o
}

func dialOnly(addr string) report.Obs {
	c, err := net.DialTimeout("tcp", addr, timeout)
	if err == nil {
		c.Close()
	}
	return obs(err == nil, err)
}

// httpVia sends GET url with its Host header host over a connection to
// dial, and keeps the status it gets within wait.
func httpVia(dial, host, url string, wait time.Duration) report.Obs {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn,
		error) {
		return (&net.Dialer{Timeout: timeout}).DialContext(ctx, "tcp", dial)
	}}
	c := &http.Client{Transport: tr, Timeout: wait}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return obs(false, err)
	}
	req.Host = host
	resp, err := c.Do(req)
	if err != nil {
		return obs(false, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	o := obs(true, nil)
	o.Status = resp.StatusCode
	return o
}

// tlsChain handshakes with addr, verifying nothing, and keeps the chain.
func tlsChain(addr string) report.Obs {
	d := &net.Dialer{Timeout: timeout}
	c, err := tls.DialWithDialer(d, "tcp", addr, &tls.Config{ServerName: "example.com",
		InsecureSkipVerify: true}) // #nosec G402 -- the host judges the chain
	if err != nil {
		return obs(false, err)
	}
	defer c.Close()
	o := obs(true, nil)
	for _, cert := range c.ConnectionState().PeerCertificates {
		o.Chain = append(o.Chain, base64.StdEncoding.EncodeToString(cert.Raw))
	}
	return o
}

// dnsQuery is a query for example.com's A record, ID 0x4242.
var dnsQuery = []byte{0x42, 0x42, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0,
	7, 'e', 'x', 'a', 'm', 'p', 'l', 'e', 3, 'c', 'o', 'm', 0, 0, 1, 0, 1}

func dnsAsk(kind, addr string) report.Obs {
	network, msg := "udp", dnsQuery
	if kind == report.KindDNSTCP {
		network = "tcp"
		msg = append([]byte{0, byte(len(dnsQuery))}, dnsQuery...)
	}
	c, err := net.DialTimeout(network, addr, timeout)
	if err != nil {
		return obs(false, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	if _, err := c.Write(msg); err != nil {
		return obs(network == "tcp", err)
	}
	buf := make([]byte, 1500)
	n, err := c.Read(buf)
	o := obs(network == "tcp", err)
	o.Answered = err == nil && n > 2 && bytes.Contains(buf[:n], []byte{0x42, 0x42})
	return o
}

func get(url string) report.Obs {
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return obs(false, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	o := obs(true, nil)
	o.Status = resp.StatusCode
	return o
}

func post(url string) report.Obs {
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Post(url, "application/octet-stream",
		bytes.NewReader([]byte("build-link artifact\n")))
	if err != nil {
		return obs(false, err)
	}
	defer resp.Body.Close()
	o := obs(true, nil)
	o.Status = resp.StatusCode
	return o
}
