package firecracker

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The claim token is replaced wherever the console has it, on more than one
// line and cut between writes at any place, and nothing else is changed.
func TestConsoleRedacts(t *testing.T) {
	const token = "aab-aac"
	in := "[0] Command line: console=ttyS0 warden.claim_token=" + token + "\r\n" +
		"[0] Kernel command line: warden.claim_token=" + token + " aab-aa\n" + token
	want := strings.ReplaceAll(in, token, secretMark)
	for size := 1; size <= len(in); size++ {
		var a, b bytes.Buffer
		c := newConsole("relay", token, &a, &b)
		for p := range slices.Chunk([]byte(in), size) {
			if n, err := c.Write(p); n != len(p) || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}
		c.close()
		if a.String() != want || b.String() != want {
			t.Fatalf("in writes of %d: %q and %q, want %q", size, a.String(), b.String(), want)
		}
	}
}

// A machine that ends in the middle of the token leaves no part of it.
func TestConsoleEndsInsideTheToken(t *testing.T) {
	var out bytes.Buffer
	c := newConsole("relay", "secret-token", &out)
	_, _ = c.Write([]byte("warden.claim_token=secret-to"))
	c.close()
	if got := out.String(); got != "warden.claim_token="+secretMark {
		t.Errorf("%q", got)
	}
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space left") }

// An output that cannot be written neither ends the console's following nor
// keeps the others from it.
func TestConsoleOutlivesAnOutput(t *testing.T) {
	var out bytes.Buffer
	c := newConsole("build", "", fullDisk{}, &out)
	if n, err := c.Write([]byte("line\n")); n != 5 || err != nil || out.String() != "line\n" {
		t.Errorf("Write = %d, %v; the other output has %q", n, err, out.String())
	}
}

// The last lines are the image's reason, printable, with what the kernel and
// Firecracker say after it; a kernel's panic is given by the lines that end
// with why, not by the end of its trace.
func TestConsoleLastLines(t *testing.T) {
	trace := strings.Repeat("[1.4]  some_function+0x1/0x2\r\n", 25)
	for _, tc := range []struct{ name, in, want string }{
		{"the image's init", strings.Repeat("[1.0] boot\r\n", 20) +
			"init: stopped: warden.claim_token is missing\r\n\r\n" +
			"[1.8] reboot: Restarting system\r\n[1.9] reboot: machine \x1b[1mrestart\r\n" +
			"[main] Vmm is stopping.\n[main] Firecracker exiting successfully. exit_code=0\n",
			"[1.0] boot|[1.0] boot|[1.0] boot|init: stopped: warden.claim_token is missing|" +
				`[1.8] reboot: Restarting system|[1.9] reboot: machine \x1b[1mrestart|` +
				"[main] Vmm is stopping.|[main] Firecracker exiting successfully. exit_code=0"},
		{"a panic", strings.Repeat("boot\n", 2000) + "[1.3] No filesystem\n" +
			"[1.3] Kernel panic - not syncing: VFS: Unable to mount root fs\r\n" + trace,
			strings.Repeat("boot|", 6) + "[1.3] No filesystem|" +
				"[1.3] Kernel panic - not syncing: VFS: Unable to mount root fs"},
		{"nothing", "", ""},
	} {
		c := newConsole("relay", "t0ken")
		_, _ = c.Write([]byte(tc.in))
		c.close()
		if got := strings.Join(c.lastLines(), "|"); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// What a VMM writes to its console's file is passed on, a token split between
// two reads of it replaced, up to all the file holds when the VMM ends.
func TestConsoleFollows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.console")
	w, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	r, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var out syncBuffer
	c := newConsole("relay", "secret-token", &out)
	ended, followed := make(chan struct{}), make(chan struct{})
	go func() { c.follow(r, ended); close(followed) }()
	write := func(s string) {
		if _, err := w.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	write("warden.claim_token=secret-")
	// Held until the rest of it is read, or the console ends.
	for i := 0; out.String() != "warden.claim_token=" && i < 200; i++ {
		time.Sleep(followEvery / 2)
	}
	if got := out.String(); got != "warden.claim_token=" {
		t.Fatalf("while the VM runs: %q", got)
	}
	write("token\nlast line")
	close(ended)
	<-followed
	if got := out.String(); got != "warden.claim_token="+secretMark+"\nlast line" {
		t.Errorf("once it ended: %q", got)
	}
}

// syncBuffer is a buffer written and read at once.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
