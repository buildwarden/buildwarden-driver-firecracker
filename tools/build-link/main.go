//go:build linux

// Command build-link proves the firecracker driver's build link natively
// (DRV-83, cases 1 to 4): `make build-link`, then `sudo dist/build-link` on a
// linux-kvm host with at least two slots, none in use. It runs every build
// and `warden doctor` as the user who ran sudo, with dist/warden, and breaks
// each part of the build link for real, as root, one at a time, restoring it
// before the next. It prints one line per case, `<case id> <what> :
// pass|fail|not run: <why>`, keeps the evidence under -out, and exits 0 when
// every case passes, 1 when one fails, otherwise 2 when one was not run; a
// refusal to start is exit 2 too.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	// dist/build-link hold-tap <tap>: case 4's process holding a TAP.
	if len(os.Args) == 3 && os.Args[1] == "hold-tap" {
		if err := holdTap(os.Args[2]); err != nil {
			fmt.Fprintf(os.Stderr, "build-link: %v\n", err)
			os.Exit(1)
		}
	}
	out := flag.String("out", "", "the evidence directory (default "+
		"dist/build-link/<UTC time>/)")
	flag.Parse()
	p, err := start(*out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "build-link: %v\n", err)
		os.Exit(2)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		s := <-sig
		p.say("build-link: %v: restoring the host before exiting", s)
		p.restoreAll()
		p.finish()
		os.Exit(2)
	}()
	p.run()
	p.restoreAll()
	os.Exit(p.finish())
}

// prog is one run: its paths, the build user and what it found.
type prog struct {
	out, warden, probe string
	user, home         string
	uid, gid, slots    int
	seq                int
	summary            io.Writer
	failed, notRun     bool
	// undo restores what the case in progress broke, last first.
	undo []func()
}

// start checks that the run can start (decision 8: root through sudo, at
// least two slots, none in use) and makes its evidence directory.
func start(out string) (*prog, error) {
	if os.Geteuid() != 0 {
		return nil, fmt.Errorf("it breaks host networking for real and must run as " +
			"root: sudo dist/build-link")
	}
	p := &prog{user: os.Getenv("SUDO_USER")}
	if p.user == "" || p.user == "root" {
		return nil, fmt.Errorf("it runs builds as the user who ran sudo, and there " +
			"is none: run it with sudo as the user builds run as")
	}
	if err := p.lookupUser(); err != nil {
		return nil, err
	}
	for name, path := range map[string]*string{"dist/warden": &p.warden,
		"dist/build-link-probe": &p.probe} {
		abs, err := filepath.Abs(name)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(abs); err != nil {
			return nil, fmt.Errorf("%s is missing: run make build build-link "+
				"(and make assets) in the repository first", name)
		}
		*path = abs
	}
	p.slots = countSlots()
	if p.slots < 2 {
		return nil, fmt.Errorf("it needs two slots and found %d: sudo dist/warden "+
			"setup --driver firecracker --slots 2", p.slots)
	}
	if busy := p.busySlots(); len(busy) > 0 {
		return nil, fmt.Errorf("slot(s) %s are in use: wait for their builds, or "+
			"stop VMs left by --keep-vms (warden clean --driver firecracker)",
			strings.Join(busy, ", "))
	}
	if out == "" {
		now := time.Now().UTC().Format("20060102T150405Z")
		out = filepath.Join("dist", "build-link", now)
	}
	abs, err := filepath.Abs(out)
	if err != nil {
		return nil, err
	}
	p.out = abs
	if err := os.MkdirAll(p.out, 0o755); err != nil {
		return nil, err
	}
	f, err := os.Create(filepath.Join(p.out, "results.txt"))
	if err != nil {
		return nil, err
	}
	p.summary = io.MultiWriter(os.Stdout, f)
	return p, nil
}

// run runs every case.
func (p *prog) run() {
	p.say("build-link: %d slot(s) of %s; evidence in %s", p.slots, p.user, p.out)
	if code, _ := p.setup("setup"); code != 0 {
		p.result("0", "setup before the cases", false, "warden setup failed: see "+
			"its evidence")
		return
	}
	for _, way := range []string{wayDisk, wayDirect} {
		p.caseLink(way)
	}
	for _, way := range []string{wayDisk, wayDirect} {
		p.caseVisible(way)
	}
	p.caseBroken()
	p.caseFirewalld()
}

// say prints a progress line to stderr.
func (p *prog) say(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

// result prints a case's line and keeps the run's verdict.
func (p *prog) result(id, what string, pass bool, why string) {
	verdict := "pass"
	if !pass {
		verdict = "fail"
		p.failed = true
	}
	if why != "" && !pass {
		verdict += ": " + why
	}
	fmt.Fprintf(p.summary, "%s %s : %s\n", id, what, verdict)
}

// skipped prints a case that was not run.
func (p *prog) skipped(id, what, why string) {
	p.notRun = true
	fmt.Fprintf(p.summary, "%s %s : not run: %s\n", id, what, why)
}

// restoreAll undoes what a case left broken, last first, and remakes the
// slots.
func (p *prog) restoreAll() {
	for len(p.undo) > 0 {
		f := p.undo[len(p.undo)-1]
		p.undo = p.undo[:len(p.undo)-1]
		f()
	}
	p.setup("setup-restore")
}

// finish gives the evidence to the build user and returns the exit code.
func (p *prog) finish() int {
	_ = filepath.Walk(p.out, func(path string, _ os.FileInfo, err error) error {
		if err == nil {
			_ = os.Lchown(path, p.uid, p.gid)
		}
		return nil
	})
	switch {
	case p.failed:
		return 1
	case p.notRun:
		return 2
	}
	return 0
}
