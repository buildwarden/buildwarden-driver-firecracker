//go:build linux

package main

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

func (p *prog) lookupUser() error {
	u, err := user.Lookup(p.user)
	if err != nil {
		return fmt.Errorf("looking up %s: %w", p.user, err)
	}
	p.home = u.HomeDir
	if p.uid, err = strconv.Atoi(u.Uid); err == nil {
		p.gid, err = strconv.Atoi(u.Gid)
	}
	if err != nil {
		return err
	}
	ids, err := u.GroupIds()
	if err != nil {
		return fmt.Errorf("the groups of %s: %w", p.user, err)
	}
	for _, id := range ids {
		g, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return fmt.Errorf("group %q of %s: %w", id, p.user, err)
		}
		p.groups = append(p.groups, uint32(g))
	}
	return nil
}

// userEnv is the whole environment of what runs as the build user.
func (p *prog) userEnv() []string {
	return []string{"HOME=" + p.home, "USER=" + p.user, "LOGNAME=" + p.user,
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
}

// countSlots counts the slots from 0 up to the first missing one.
func countSlots() int {
	n := 0
	for exists(fmt.Sprintf("/sys/class/net/wfc%du", n)) {
		n++
	}
	return n
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// busySlots are the slots a process has a TAP of attached (the kernel shows
// carrier on a TAP only then) or a build holds the lock of.
func (p *prog) busySlots() []string {
	var busy []string
	for i := 0; i < p.slots; i++ {
		in := false
		for _, t := range "rgu" {
			b, err := os.ReadFile(fmt.Sprintf("/sys/class/net/wfc%d%c/carrier", i, t))
			in = in || err == nil && strings.TrimSpace(string(b)) == "1"
		}
		lock := filepath.Join(p.home, ".cache", "buildwarden", "locks",
			fmt.Sprintf("firecracker-slot-%d.lock", i))
		if f, err := os.Open(lock); err == nil {
			if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
				in = true
			}
			f.Close()
		}
		if in {
			busy = append(busy, strconv.Itoa(i))
		}
	}
	return busy
}

// cmd runs args, as the build user when asUser, and keeps its command line,
// exit code and output as evidence. It returns the exit code (-1 when it
// could not start) and the output.
func (p *prog) cmd(name string, asUser bool, args ...string) (int, string) {
	p.seq++
	var c *exec.Cmd
	if asUser {
		c = exec.Command("runuser", append(append([]string{"-u", p.user, "--", "env",
			"-i"}, p.userEnv()...), args...)...)
	} else {
		c = exec.Command(args[0], args[1:]...)
		c.Env = append(os.Environ(), "SUDO_USER="+p.user)
	}
	c.Dir = p.out
	out, err := c.CombinedOutput()
	code := 0
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		code = ee.ExitCode()
	case err != nil:
		code = -1
		out = append(out, []byte("\n"+err.Error())...)
	}
	who := "root"
	if asUser {
		who = p.user
	}
	ev := fmt.Sprintf("$ %s (as %s)\nexit %d\n%s", strings.Join(args, " "), who, code, out)
	_ = os.WriteFile(filepath.Join(p.out, fmt.Sprintf("%03d-%s.log", p.seq, name)),
		[]byte(ev), 0o644)
	return code, string(out)
}

// root runs a command of a break or a restore as root; a failure is kept
// as evidence and returned.
func (p *prog) root(name string, args ...string) error {
	if code, out := p.cmd(name, false, args...); code != 0 {
		return fmt.Errorf("%s: exit %d: %s", strings.Join(args, " "), code,
			strings.TrimSpace(out))
	}
	return nil
}

// setup re-runs warden setup with the slots found, as root under sudo.
func (p *prog) setup(name string) (int, string) {
	return p.cmd(name, false, p.warden, "setup", "--driver", "firecracker", "--slots",
		strconv.Itoa(p.slots))
}

// doctor runs warden doctor as root (under sudo) or as the user.
func (p *prog) doctor(name string, asRoot bool) (int, string) {
	return p.cmd(name, !asRoot, p.warden, "doctor", "--driver", "firecracker")
}

// vmms counts the firecracker processes running.
func vmms() int {
	out, _ := exec.Command("pgrep", "-x", "firecracker").Output()
	return len(strings.Fields(string(out)))
}

// workLeft lists what a build left in its tmpdir and the driver's work root.
func (p *prog) workLeft(tmp string) []string {
	var left []string
	for _, dir := range []string{tmp, filepath.Join(p.home, ".cache", "warden",
		"firecracker", "work")} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			left = append(left, filepath.Join(dir, e.Name()))
		}
	}
	return left
}

// hostAddrs are the host's addresses, IPv4 and IPv6, but loopback.
func hostAddrs() (v4, v6 []string) {
	out, _ := exec.Command("ip", "-o", "addr", "show").Output()
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		for i := 2; i+1 < len(f); i++ {
			if f[i] != "inet" && f[i] != "inet6" {
				continue
			}
			a, _, _ := strings.Cut(f[i+1], "/")
			switch {
			case strings.HasPrefix(a, "127.") || a == "::1":
			case f[i] == "inet":
				v4 = append(v4, a)
			default:
				v6 = append(v6, a)
			}
			break
		}
	}
	return v4, v6
}

// lanAddr is the host's default gateway, an address on its local network.
func lanAddr() string {
	out, _ := exec.Command("ip", "route", "show", "default").Output()
	f := strings.Fields(string(out))
	for i := 0; i+1 < len(f); i++ {
		if f[i] == "via" {
			return f[i+1]
		}
	}
	return ""
}

// privateV4 are the addresses of v4 that a relay refuses unless upstream_allow
// lists them and that the key takes, each once.
func privateV4(v4 []string) []string {
	var out []string
	for _, s := range v4 {
		a, err := netip.ParseAddr(s)
		if err == nil && a.IsPrivate() && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// slotAddr is 100.64.88.0 + 4i + off, as the driver numbers the slots.
func slotAddr(i, off int) string {
	n := 4*i + off
	return fmt.Sprintf("100.64.%d.%d", 88+n/256, n%256)
}
