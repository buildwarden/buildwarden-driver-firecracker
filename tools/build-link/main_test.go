//go:build linux

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestEvidenceDirBesideTheBinary: with no -out, the evidence directory is
// made beside a built dist/build-link, which is a file (review f1).
func TestEvidenceDirBesideTheBinary(t *testing.T) {
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("dist", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("dist", "build-link"), []byte("binary"),
		0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 6, 1, 2, 0, time.FixedZone("CET", 3600))
	got, made, err := evidenceDir("", now)
	if err != nil {
		t.Fatalf("evidenceDir: %v", err)
	}
	want := filepath.Join(wd, "dist", "build-link-evidence", "20261218T050102Z")
	if got != want {
		t.Errorf("evidenceDir = %s, want %s", got, want)
	}
	if fi, err := os.Stat(got); err != nil || !fi.IsDir() {
		t.Errorf("%s is not a directory: %v", got, err)
	}
	if w := []string{filepath.Join(wd, "dist", "build-link-evidence")}; !slices.Equal(made, w) {
		t.Errorf("made = %q, want %q", made, w)
	}
	if fi, err := os.Stat(filepath.Join("dist", "build-link")); err != nil || fi.IsDir() {
		t.Errorf("dist/build-link is no longer the file: %v", err)
	}
}

// TestEvidenceDirOut: -out is made as given, with the directories above it
// that did not exist listed outermost first, so that the run gives them to
// the build user.
func TestEvidenceDirOut(t *testing.T) {
	base := t.TempDir()
	out := filepath.Join(base, "a", "b", "run")
	got, made, err := evidenceDir(out, time.Now())
	if err != nil {
		t.Fatalf("evidenceDir: %v", err)
	}
	if got != out {
		t.Errorf("evidenceDir = %s, want %s", got, out)
	}
	want := []string{filepath.Join(base, "a"), filepath.Join(base, "a", "b")}
	if !slices.Equal(made, want) {
		t.Errorf("made = %q, want %q", made, want)
	}
	if _, made, err := evidenceDir(out, time.Now()); err != nil || len(made) != 0 {
		t.Errorf("evidenceDir of an existing directory = %q, %v", made, err)
	}
}

// TestEvidenceDirRefuses: a path under a file is refused, saying so.
func TestEvidenceDirRefuses(t *testing.T) {
	file := filepath.Join(t.TempDir(), "build-link")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := evidenceDir(filepath.Join(file, "run"), time.Now()); err == nil {
		t.Fatal("evidenceDir made a directory under a file")
	}
}

// TestDiskWayNamesThePreparedImage: each way runs its script, and the disk way
// alone in the file image prepare printed, so that the two ways stay two.
func TestDiskWayNamesThePreparedImage(t *testing.T) {
	const file = "/home/b/.cache/warden/firecracker/images/ubuntu_24_04-0123456789ab.raw"
	p := &prog{warden: "warden", disk: preparedFile("[warden] converting ubuntu_24_04.qcow2 " +
		"to raw (once per image)...\nBase image ready: " + file + "\n")}
	for way, want := range map[string]bool{wayDisk: true, wayDirect: false} {
		args := strings.Join(p.buildArgs("/d", way, nil), " ")
		if !strings.Contains(args, " --script /d/ctx/build.sh") ||
			strings.Contains(args, " --image "+file+" ") != want ||
			strings.Contains(args, "--image") != want {
			t.Errorf("%s: %s", way, args)
		}
	}
	if got := preparedFile("warden: no such image\n"); got != "" {
		t.Errorf("a failed prepare names %q", got)
	}
}
