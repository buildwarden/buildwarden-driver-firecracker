//go:build linux

package firecracker

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// vmm is one running firecracker process.
type vmm struct {
	vmSpec
	cmd *exec.Cmd
	// done is closed once the VMM has ended and out has all it wrote.
	done chan struct{}
	// console is the private file the VMM writes its VM's console to.
	console string
	rec     vmmRecord
	// unfollow, closed once, ends out's following of console, and followed
	// is closed when it has ended.
	unfollow, followed chan struct{}
	once               sync.Once
}

// vmmCommand is the firecracker invocation for a config file: no API socket,
// stdin /dev/null (the serial console is output only, so no host bytes reach
// the guest through it), its own process group, and SIGKILL when warden dies,
// unless the VM is kept (--keep-vms) to outlive it.
func vmmCommand(bin, configPath string, keep bool) *exec.Cmd {
	c := exec.Command(bin, "--no-api", "--config-file", configPath)
	c.Stdin = nil
	attr := &syscall.SysProcAttr{Setpgid: true}
	if !keep {
		attr.Pdeathsig = syscall.SIGKILL
	}
	c.SysProcAttr = attr
	return c
}

// vmSpec is a VM to start.
type vmSpec struct {
	name string
	cfg  vmConfig
	keep bool
	// out is where its console is passed on to.
	out *console
	// ended says that the VM stopped by itself, once it has.
	ended func(*vmm) string
}

// startVMM writes the VM's configuration to <work>/<name>.json and starts its
// VMM, which writes its console to the private file <work>/<name>.console;
// out follows that file.
func startVMM(work string, spec vmSpec) (*vmm, error) {
	name := spec.name
	configPath := filepath.Join(work, name+".json")
	if err := spec.cfg.write(configPath); err != nil {
		return nil, err
	}
	bin, err := exec.LookPath("firecracker")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(work, name+".console")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close() // the VMM has its own once it has started
	console, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	c := vmmCommand(bin, configPath, spec.keep)
	c.Stdout, c.Stderr = f, f

	v := &vmm{vmSpec: spec, cmd: c, console: path, done: make(chan struct{}),
		unfollow: make(chan struct{}), followed: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		// Pdeathsig fires when the thread that started the child exits, not
		// the process: hold this thread for the child's whole life.
		runtime.LockOSThread()
		if err := c.Start(); err != nil {
			started <- err
			return
		}
		started <- nil
		_ = c.Wait() // how it ended is in cmd.ProcessState
		v.detach()
		close(v.done)
	}()
	if err := <-started; err != nil {
		console.Close()
		return nil, fmt.Errorf("starting the %s VM: %w", name, err)
	}
	go func() {
		spec.out.follow(console, v.unfollow)
		close(v.followed)
	}()
	if v.rec, err = processRecord(c.Process.Pid, spec.keep); err != nil {
		// A VMM its pid file cannot name would never be found and reaped.
		v.stop()
		return nil, fmt.Errorf("starting the %s VM: recording its process: %w; %s", name,
			err, v.ended(v))
	}
	return v, nil
}

// detach passes on what the VM's console holds now, and nothing after: once
// the VMM has ended, and for a VM that is kept, which outlives the driver.
func (v *vmm) detach() {
	v.once.Do(func() { close(v.unfollow) })
	<-v.followed
}

// processRecord is a started VMM's pid-file entry, read from /proc. It fails
// rather than record an entry liveVMMs could never match.
func processRecord(pid int, keep bool) (vmmRecord, error) {
	r := vmmRecord{pid: pid, keep: keep}
	proc := "/proc/" + strconv.Itoa(pid)
	stat, err := os.ReadFile(proc + "/stat")
	if err != nil {
		return r, err
	}
	if r.start, err = procStartTime(string(stat)); err != nil {
		return r, fmt.Errorf("%s/stat: %w", proc, err)
	}
	if r.exe, err = os.Readlink(proc + "/exe"); err != nil {
		return r, err
	}
	if strings.ContainsAny(r.exe, "\n") {
		return r, fmt.Errorf("the firecracker path %q holds a newline", r.exe)
	}
	return r, nil
}

// stop kills the VMM and waits for it to exit.
func (v *vmm) stop() {
	select {
	case <-v.done:
		return
	default:
	}
	_ = v.cmd.Process.Kill()
	<-v.done
}

// exited reports whether the VMM has exited.
func (v *vmm) exited() bool {
	select {
	case <-v.done:
		return true
	default:
		return false
	}
}
