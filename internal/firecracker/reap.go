package firecracker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// state is the driver's state file: what reap needs to find a build again
// that its ID does not give (DRV-61). run saves it before it creates
// anything, and again once it holds a slot, before it starts a VMM.
type state struct {
	// Run is the run process of the build. reap kills it only when its ID,
	// start time and executable all still match, so a reused ID is never
	// killed.
	Run process `json:"run"`
	// TmpRoot is the directory the work directory is made in: the request's
	// tmpdir, else the system's as the build saw it, which a later warden
	// clean may see differently (under sudo most of all).
	TmpRoot string `json:"tmp_root"`
	// Slot is the network slot the build holds, once it holds one.
	Slot *Slot `json:"slot,omitempty"`
}

// process is one process as Linux identifies it.
type process struct {
	PID int `json:"pid"`
	// Started is its start time in clock ticks since boot (/proc/<pid>/stat
	// field 22).
	Started uint64 `json:"started"`
	// Executable is the path of the file it runs.
	Executable string `json:"executable"`
}

// tmpRoot is the directory a build's work directory is made in, absolute:
// tempDir, the request's, else the system's.
func tmpRoot(tempDir string) (string, error) {
	if tempDir == "" {
		tempDir = os.TempDir()
	}
	root, err := filepath.Abs(tempDir)
	if err != nil {
		return "", fmt.Errorf("the temporary directory %s: %w", tempDir, err)
	}
	return root, nil
}

// reapWait is how long reap waits for a process it killed to be gone.
var reapWait = 10 * time.Second

// reap removes what build req.BuildID left, from its state file (DRV-24).
func reap(_ context.Context, req *drivercmd.ReapRequest) (int, error) {
	return reapBuild(hostProcesses, stderrOf(req.Streams), req.BuildID, req.StateFile)
}

// processes is the host's process table as reap reads it.
type processes struct {
	// matches reports whether a live process has p's ID, start time and
	// executable, and when none has, what was found instead; an error is a
	// process it could not look at.
	matches func(p process) (ok bool, found string, err error)
	// kill sends SIGKILL to pid; a process already gone is no error.
	kill func(pid int) error
}

// reapBuild removes what the build id left, in this order: its run process,
// when the process the state file names still has the recorded start time
// and executable; the VMMs recorded on its slot, when no build holds the
// slot; and its work directories, once its own build lock is free. It
// returns how many processes it killed and directories it removed, and
// exits 0 only when nothing of the build is left: whatever it could not
// look at, kill or remove is a fixable error. With no state file the build
// created nothing, and nothing is removed.
func reapBuild(ps processes, w io.Writer, id, stateFile string) (int, error) {
	var st state
	found, err := drivercmd.LoadState(stateFile, &st)
	if err != nil || !found {
		return 0, err
	}
	if st.TmpRoot == "" {
		return 0, driver.Fixable("remove the file if the build left nothing",
			"the state file %s names no temporary directory to look in", stateFile)
	}
	removed := 0
	if st.Run.PID > 0 {
		alive, _, err := ps.matches(st.Run)
		if err != nil {
			return removed, cannotLook("process %d: %v", st.Run.PID, err)
		}
		if alive {
			if err := killAndWait(ps, st.Run); err != nil {
				return removed, err
			}
			fmt.Fprintf(w, "Killed the firecracker driver of build %s (pid %d)\n", id,
				st.Run.PID)
			removed++
		}
	}
	if st.Slot != nil {
		n, err := reapSlot(ps, w, *st.Slot)
		removed += n
		if err != nil {
			return removed, err
		}
	}
	n, err := reapBuildDirs(w, id, st.TmpRoot)
	return removed + n, err
}

// reapSlot kills the VMMs recorded on slot s, kept ones included, and
// removes its pid file, when no build holds the slot; when one does, the
// slot is another build's and nothing of this build is on it. A VMM it cannot
// look at or kill does not stop it killing the slot's others: the pid file is
// then kept, and the error says why and how to free the slot.
func reapSlot(ps processes, w io.Writer, s Slot) (int, error) {
	unlock, ok, err := driver.TryHostLock(s.LockName())
	if err != nil {
		return 0, cannotLook("slot %d's lock: %v", s, err)
	}
	if !ok {
		return 0, nil
	}
	defer unlock()
	path := pidFilePath(s)
	look := lookAtSlot(os.ReadFile, ps.matches, path)
	killed := 0
	var kept []error
	for _, r := range look.live {
		if err := killAndWait(ps, r.process()); err != nil {
			kept = append(kept, err)
			continue
		}
		killed++
	}
	if killed > 0 {
		fmt.Fprintf(w, "Killed %d VMM(s) on firecracker slot %d\n", killed, s)
	}
	for _, u := range look.unseen {
		kept = append(kept, driver.Fixable(
			unseenFix(path)+", then run warden clean again", "%s", u))
	}
	if err := joinFixable(kept); err != nil {
		return killed, driver.Fixable(remedyOf(err),
			"slot %d's record is kept: %v", s, err)
	}
	for _, d := range look.dropped {
		fmt.Fprintf(w, "Slot %d: %s\n", s, d)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return killed, driver.Fixable("remove it, then run warden clean again",
			"removing slot %d's pid file: %v", s, err)
	}
	return killed, nil
}

// reapBuildDirs removes the build id's work directories, the rootfs copy
// under WorkRoot and warden-firecracker-<id>-* under root, once the build's
// own lock is free. A lock still held is a process reap did not stop.
func reapBuildDirs(w io.Writer, id, root string) (int, error) {
	unlock, ok, err := driver.TryHostLock(buildLockName(id))
	if err != nil {
		return 0, cannotLook("build %s's lock: %v", id, err)
	}
	if !ok {
		return 0, driver.Fixable("stop the process that holds it (fuser on the "+
			"lock file names it), then run warden clean again",
			"build %s's lock %s is still held by a process that is not the "+
				"build's recorded driver", id,
			filepath.Join(driver.LockDir(), buildLockName(id)+".lock"))
	}
	defer unlock()
	dirs := []string{filepath.Join(WorkRoot(), id)}
	temps, err := filepath.Glob(filepath.Join(root, "warden-firecracker-"+id+"-*"))
	if err != nil {
		return 0, cannotLook("the temporary directory %s: %v", root, err)
	}
	dirs = append(dirs, temps...)
	removed := 0
	for _, dir := range dirs {
		if _, err := os.Lstat(dir); os.IsNotExist(err) {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return removed, driver.Fixable("remove it, as the user who owns it or "+
				"with sudo, then run warden clean again",
				"removing the build's work directory: %v", err)
		}
		fmt.Fprintf(w, "Removed firecracker work dir: %s\n", dir)
		removed++
	}
	return removed, nil
}

// killAndWait sends p SIGKILL and waits up to reapWait for it to be gone
// (matches false): a VMM still exiting holds its slot's TAPs, which the next
// build on the slot would find held.
func killAndWait(ps processes, p process) error {
	if err := ps.kill(p.PID); err != nil {
		return driver.Fixable("run warden clean as the user who ran the build, or "+
			"with sudo",
			"killing process %d (%s): %v", p.PID, p.Executable, err)
	}
	deadline := time.Now().Add(reapWait)
	for {
		alive, _, err := ps.matches(p)
		if err != nil {
			return cannotLook("process %d: %v", p.PID, err)
		}
		if !alive {
			return nil
		}
		if !time.Now().Before(deadline) {
			return driver.Fixable("run warden clean again",
				"process %d (%s) was killed and is not gone after %s", p.PID,
				p.Executable, reapWait)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// joinFixable is errs as one error, nil when there are none: warden prints
// one message and one fix, so it holds every message, and each fix once.
func joinFixable(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	var msgs, fixes []string
	for _, err := range errs {
		msgs = append(msgs, err.Error())
		if fix := remedyOf(err); fix != "" && !slices.Contains(fixes, fix) {
			fixes = append(fixes, fix)
		}
	}
	return driver.Fixable(strings.Join(fixes, "; "), "%s", strings.Join(msgs, "; "))
}

// remedyOf is the fix err carries, empty when it has none.
func remedyOf(err error) string {
	var fe *driver.FixableError
	if errors.As(err, &fe) {
		return fe.Fix
	}
	return ""
}

// cannotLook is the error of something reap could not look at (DRV-24).
func cannotLook(format string, args ...any) error {
	return driver.Fixable("run warden clean again on the host the build ran on, as "+
		"the user who ran it or with sudo",
		"the firecracker driver could not look at "+format, args...)
}
