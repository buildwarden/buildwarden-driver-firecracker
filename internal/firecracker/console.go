package firecracker

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/buildwarden/buildwarden/driver"
)

// secretMark stands for the claim token wherever a VM's console has it.
const secretMark = "<claim token>"

const (
	// consoleKept is how much of a console's end is kept for lastLines:
	// more than the trace a kernel prints after it says why it panicked.
	consoleKept = 8 << 10
	// consoleLines is how many lines lastLines gives: enough for the reason
	// and what the kernel and Firecracker each say after it as the VM ends.
	consoleLines = 8
	// followEvery is how often a console's file is read for more.
	followEvery = 100 * time.Millisecond
)

// console takes what a Firecracker writes, its VM's serial console and its own
// messages, and passes it on with secret replaced: a kernel prints its command
// line, claim token included, among its first lines. It keeps the end of it,
// for the message of a VM that stopped.
type console struct {
	// vm is the VM's name, for a warning.
	vm     string
	mu     sync.Mutex
	outs   []io.Writer
	secret []byte
	// held is the end of the output that may be the start of a secret cut
	// between two writes.
	held []byte
	tail []byte
	// failed is set once an output could not be written, which is said once.
	failed bool
}

func newConsole(vm, secret string, outs ...io.Writer) *console {
	return &console{vm: vm, secret: []byte(secret), outs: outs}
}

// follow passes on what the VMM writes to f, the file its console goes to,
// until ended is closed, and then what f holds by then, and closes f. The VMM
// writes a file of its own and no pipe of the driver's, which would break
// under a VM kept past the driver's end (--keep-vms).
func (c *console) follow(f *os.File, ended <-chan struct{}) {
	defer f.Close()
	defer c.close()
	for last := false; !last; {
		select {
		case <-ended:
			last = true
		case <-time.After(followEvery):
		}
		if _, err := io.Copy(c, f); err != nil {
			c.warn(err)
			return
		}
	}
}

// Write never fails: an output that cannot be written, as on a full disk,
// must not keep the others from the console.
func (c *console) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := append(c.held, p...)
	if len(c.secret) > 0 {
		b = bytes.ReplaceAll(b, c.secret, []byte(secretMark))
	}
	n := len(b) - c.cut(b)
	c.emit(b[:n])
	c.held = bytes.Clone(b[n:])
	return len(p), nil
}

// cut is the length of b's longest end that starts the secret.
func (c *console) cut(b []byte) int {
	for n := min(len(b), len(c.secret)-1); n > 0; n-- {
		if bytes.HasPrefix(c.secret, b[len(b)-n:]) {
			return n
		}
	}
	return 0
}

func (c *console) emit(b []byte) {
	if len(b) == 0 {
		return
	}
	for _, w := range c.outs {
		if _, err := w.Write(b); err != nil && !c.failed {
			c.failed = true
			c.warn(err)
		}
	}
	c.tail = append(c.tail, b...)
	if over := len(c.tail) - consoleKept; over > 0 {
		c.tail = bytes.Clone(c.tail[over:])
	}
}

func (c *console) warn(err error) {
	fmt.Fprintf(os.Stderr, "[warden] warning: the %s VM's console is not passed on "+
		"whole: %v\n", c.vm, err)
}

// close ends the output. What is held then is part of the token, unless a
// console ended, with no newline, in the character the token starts with: it
// is not worth a leak to tell the two apart.
func (c *console) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.held) > 0 {
		c.emit([]byte(secretMark))
		c.held = nil
	}
}

// lastLines are the console's last lines, safe to print in one line. A kernel
// that panicked prints a trace after it says why, which would push the reason
// out, so the lines then end at the panic's.
func (c *console) lastLines() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var lines []string
	for _, l := range strings.Split(string(c.tail), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		lines = append(lines, driver.EscapeOutside(l))
		if strings.Contains(l, "Kernel panic - not syncing") {
			break
		}
	}
	return lines[max(0, len(lines)-consoleLines):]
}

// prefixWriter writes each line to w with a prefix, so the two VMs' consoles
// stay apart on stderr under --verbose.
type prefixWriter struct {
	prefix  string
	w       io.Writer
	partial bool
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	var out bytes.Buffer
	for _, line := range strings.SplitAfter(string(b), "\n") {
		if line == "" {
			continue
		}
		if !p.partial {
			out.WriteString(p.prefix)
		}
		out.WriteString(line)
		p.partial = !strings.HasSuffix(line, "\n")
	}
	if _, err := p.w.Write(out.Bytes()); err != nil {
		return 0, err
	}
	return len(b), nil
}

// consoleTail returns the last n lines of a console file, for a failed
// build's error ("" when there is none).
func consoleTail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(b), "\r\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
