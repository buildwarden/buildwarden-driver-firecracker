//go:build linux

package firecracker

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/buildwarden/buildwarden/driver"
)

// child starts a process that lives until killed, and returns it as a state
// file names it, once it runs its own executable, and a channel closed once it
// has exited.
func child(t *testing.T) (process, <-chan struct{}) {
	t.Helper()
	cmd := exec.Command("sleep", "600")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	rec, err := startedRecord(realHost{}, cmd.Process.Pid, false)
	if err != nil {
		t.Fatal(err)
	}
	return process{PID: rec.pid, Started: rec.start, Executable: rec.exe}, done
}

func exited(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	case <-time.After(5 * time.Second):
		return false
	}
}

// TestReapRunProcess checks the three-way match on a live process: all three
// match and it is killed; the ID alive with another start time or
// executable is left, and the rest is removed.
func TestReapRunProcess(t *testing.T) {
	isolateCache(t)
	run, done := child(t)
	stateFile, dirs := deadBuild(t, run, nil)
	var w bytes.Buffer
	if n, err := reapBuild(hostProcesses, &w, reapID, stateFile); err != nil || n != 3 {
		t.Fatalf("reap = %d, %v:\n%s", n, err, w.String())
	}
	if !exited(done) {
		t.Error("the run process was not killed")
	}
	assertGone(t, dirs)
	if n, err := reapBuild(hostProcesses, &w, reapID, stateFile); err != nil || n != 0 {
		t.Errorf("a second reap = %d, %v; want 0", n, err)
	}

	for name, change := range map[string]func(*process){
		"start time": func(p *process) { p.Started++ },
		"executable": func(p *process) { p.Executable = "/usr/bin/false" },
	} {
		t.Run(name, func(t *testing.T) {
			run, done := child(t)
			change(&run)
			stateFile, dirs := deadBuild(t, run, nil)
			if n, err := reapBuild(hostProcesses, &bytes.Buffer{}, reapID,
				stateFile); err != nil || n != 2 {
				t.Fatalf("reap = %d, %v; want the two directories", n, err)
			}
			select {
			case <-done:
				t.Error("a process that is not the build's was killed")
			default:
			}
			assertGone(t, dirs)
		})
	}
}

// TestReapSlot checks that reap kills the VMMs recorded on the build's slot
// when no build holds it, and leaves a slot another process holds.
func TestReapSlot(t *testing.T) {
	isolateCache(t)
	slot := Slot(3)
	writeSlot := func(p process) {
		t.Helper()
		if err := os.MkdirAll(driver.LockDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		pids := formatPidFile([]vmmRecord{{pid: p.PID, start: p.Started, exe: p.Executable,
			keep: true}})
		if err := os.WriteFile(pidFilePath(slot), []byte(pids), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	vmm, done := child(t)
	writeSlot(vmm)
	stateFile, dirs := deadBuild(t, process{}, &slot)
	var w bytes.Buffer
	if n, err := reapBuild(hostProcesses, &w, reapID, stateFile); err != nil || n != 3 {
		t.Fatalf("reap = %d, %v:\n%s", n, err, w.String())
	}
	if !exited(done) {
		t.Error("the kept VMM on the free slot was not killed")
	}
	if _, err := os.Stat(pidFilePath(slot)); !os.IsNotExist(err) {
		t.Error("the slot's pid file is still there")
	}
	if !strings.Contains(w.String(), "Killed 1 VMM(s) on firecracker slot 3\n") {
		t.Errorf("reap printed:\n%s", w.String())
	}
	assertGone(t, dirs)

	vmm, done = child(t)
	writeSlot(vmm)
	unlock, err := driver.HostLock(slot.LockName())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	stateFile, dirs = deadBuild(t, process{}, &slot)
	if n, err := reapBuild(hostProcesses, &bytes.Buffer{}, reapID, stateFile); err != nil ||
		n != 2 {
		t.Fatalf("reap = %d, %v; want the two directories", n, err)
	}
	select {
	case <-done:
		t.Error("a VMM on a slot another build holds was killed")
	default:
	}
	if _, err := os.Stat(pidFilePath(slot)); err != nil {
		t.Error("the held slot's pid file was removed")
	}
	assertGone(t, dirs)
}

// leaderExitsEnv makes the test binary, at its start, a process whose main
// thread exits once its stdin closes while another thread runs on: what a
// VMM killed with a large guest is for seconds, its executable unreadable
// and its files, the slot's TAPs among them, still open.
const leaderExitsEnv = "FIRECRACKER_TEST_LEADER_EXITS"

func init() {
	if os.Getenv(leaderExitsEnv) == "" {
		return
	}
	// init runs on the main thread; the runtime's other threads (sysmon at
	// least) keep the process running once it exits.
	runtime.LockOSThread()
	_, _ = io.Copy(io.Discard, os.Stdin)
	_, _, _ = syscall.RawSyscall(syscall.SYS_EXIT, 0, 0, 0)
}

// exitingChild starts a process whose main thread has exited while another
// runs on, and returns it as a pid file records it and a channel closed once
// it has exited.
func exitingChild(t *testing.T) (process, <-chan struct{}) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), leaderExitsEnv+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	// The child runs this test binary, so what it shows before its exec is the
	// same, and startedRecord could not tell the two apart.
	rec, err := processRecord(realHost{}, cmd.Process.Pid, false)
	if err != nil {
		t.Fatal(err)
	}
	stdin.Close()
	stat := "/proc/" + strconv.Itoa(rec.pid) + "/stat"
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		b, err := os.ReadFile(stat)
		if err == nil && procState(string(b)) == "Z" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child's main thread did not exit: %q, %v", b, err)
		}
	}
	return process{PID: rec.pid, Started: rec.start, Executable: rec.exe}, done
}

// TestReapWaitsForExitingVMM checks that a VMM whose executable is gone
// while a thread of it runs on counts as present, so reap kills it and
// waits for it, rather than leave it holding the slot's TAPs for the next
// build to find held.
func TestReapWaitsForExitingVMM(t *testing.T) {
	isolateCache(t)
	slot := Slot(4)
	vmm, done := exitingChild(t)
	if _, err := os.Readlink("/proc/" + strconv.Itoa(vmm.PID) + "/exe"); err == nil {
		t.Fatal("the exiting child's executable can still be read")
	}
	if ok, _, err := processMatches(vmm); !ok || err != nil {
		t.Fatalf("processMatches(exiting child) = %v, %v; want present", ok, err)
	}
	if err := os.MkdirAll(driver.LockDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	pids := formatPidFile([]vmmRecord{{pid: vmm.PID, start: vmm.Started,
		exe: vmm.Executable}})
	if err := os.WriteFile(pidFilePath(slot), []byte(pids), 0o600); err != nil {
		t.Fatal(err)
	}
	if look := lookAtSlot(os.ReadFile, processMatches, pidFilePath(slot)); len(look.live) != 1 {
		t.Fatalf("lookAtSlot = %+v; want the exiting child live", look)
	}
	stateFile, dirs := deadBuild(t, process{}, &slot)
	var w bytes.Buffer
	if n, err := reapBuild(hostProcesses, &w, reapID, stateFile); err != nil || n != 3 {
		t.Fatalf("reap = %d, %v:\n%s", n, err, w.String())
	}
	if !exited(done) {
		t.Fatal("reap left the exiting VMM running")
	}
	assertGone(t, dirs)
}

// TestBeginSavesState checks that run saves its state file before it
// creates anything, and again once it holds a slot, before its work
// directory exists and so before any VMM starts.
func TestBeginSavesState(t *testing.T) {
	isolateCache(t)
	tmp := t.TempDir()
	req := &driver.BuildRequest{TempDir: tmp}
	type saved struct {
		st        state
		workDirs  int
		buildLock bool
	}
	var saves []saved
	save := func(st state) error {
		entries, err := os.ReadDir(tmp)
		if err != nil {
			return err
		}
		unlock, ok, err := driver.TryHostLock(buildLockName(reapID))
		if err != nil {
			return err
		}
		if ok {
			unlock()
		}
		saves = append(saves, saved{st: st, workDirs: len(entries), buildLock: !ok})
		return nil
	}
	slot, workDir, end, err := begin(req, reapID, []Slot{5}, save)
	if err != nil {
		t.Fatal(err)
	}
	if slot != 5 || !strings.HasPrefix(workDir, tmp+"/warden-firecracker-"+reapID+"-") {
		t.Errorf("begin = slot %d, %s", slot, workDir)
	}
	if len(saves) != 2 {
		t.Fatalf("saved the state %d times, want 2", len(saves))
	}
	first, second := saves[0], saves[1]
	if first.st.Slot != nil || first.buildLock || first.workDirs != 0 {
		t.Errorf("the first save %+v came after something was created", first)
	}
	if second.st.Slot == nil || *second.st.Slot != 5 || second.workDirs != 0 {
		t.Errorf("the second save %+v does not name the slot before the work directory",
			second)
	}
	for _, s := range saves {
		if s.st.Run.PID != os.Getpid() || s.st.Run.Executable == "" ||
			s.st.Run.Started == 0 || s.st.TmpRoot != tmp {
			t.Errorf("a save names %+v", s.st)
		}
	}
	end()
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Error("end left the work directory")
	}
}
