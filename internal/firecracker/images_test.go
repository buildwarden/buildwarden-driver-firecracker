package firecracker

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/linuxguest"
	"github.com/buildwarden/buildwarden/ledger"
)

func TestCheckImageInfo(t *testing.T) {
	for name, tt := range map[string]struct {
		json, format string
	}{
		"qcow2": {`{"format":"qcow2","virtual-size":3758096384}`, "qcow2"},
		"raw":   {`{"format":"raw"}`, "raw"},
		"backing file": {`{"format":"qcow2","backing-filename":"/home/u/.ssh/id_rsa"}`,
			""},
		"data file": {`{"format":"qcow2",` +
			`"format-specific":{"type":"qcow2",` +
			`"data":{"data-file":"/etc/shadow"}}}`, ""},
		"vmdk":        {`{"format":"vmdk"}`, ""},
		"unparseable": {`not json`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := checkImageInfo("img", []byte(tt.json))
			if tt.format == "" {
				if err == nil {
					t.Fatalf("accepted as %q", got)
				}
				var fe *driver.FixableError
				if name != "unparseable" && !errors.As(err, &fe) {
					t.Fatalf("refusal is not fixable: %v", err)
				}
				return
			}
			if err != nil || got != tt.format {
				t.Fatalf("checkImageInfo = %q, %v", got, err)
			}
		})
	}
}

func TestRawCacheKeyAndProvenance(t *testing.T) {
	sum := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if got := rawName("/c/images/ubuntu_24_04.qcow2",
		sum); got != "ubuntu_24_04-0123456789ab.raw" {
		t.Fatalf("rawName = %q", got)
	}
	if got := rawName("/x/my disk.v2.img", sum); got != "my_disk_v2-0123456789ab.raw" {
		t.Fatalf("rawName = %q", got)
	}
	src := rawSource(sum)
	if src.Kind != ledger.SourcePrepared || src.PreparedBy != driver.PreparedBy() ||
		len(src.Inputs) != 1 || src.Inputs[0].SHA256 != sum {
		t.Fatalf("rawSource = %+v", src)
	}
}

// TestConverted checks that a cached raw image is reused only while it is
// recorded as converted from the same source hash.
func TestConverted(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("LocalAppData", os.Getenv("XDG_CACHE_HOME"))
	t.Setenv("HOME", os.Getenv("XDG_CACHE_HOME"))
	if err := os.MkdirAll(ImageDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(ImageDir(), "x-0123456789ab.raw")
	if converted(raw, "aa") {
		t.Fatal("a missing raw image counted as converted")
	}
	if err := os.WriteFile(raw, []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if converted(raw, "aa") {
		t.Fatal("an unrecorded raw image counted as converted")
	}
	sum, _ := driver.HashFileSHA256(raw)
	if err := LayerCache().Record(raw, sum, "", rawSource("aa")); err != nil {
		t.Fatal(err)
	}
	if !converted(raw, "aa") || converted(raw, "bb") {
		t.Fatal("converted does not follow the recorded source hash")
	}
}

// The file image prepare prints is the build's image as it is, with no second
// conversion, until it changes: then it is a file like any other, which the
// conversion judges. With no qemu-img on PATH a conversion is an error.
func TestEnsureRawOfAPreparedImage(t *testing.T) {
	isolateCache(t)
	t.Setenv("PATH", t.TempDir())
	if err := os.MkdirAll(ImageDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(ImageDir(), "x-0123456789ab.raw")
	if err := os.WriteFile(raw, []byte("disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum, err := driver.HashFileSHA256(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := LayerCache().Record(raw, sum, "", rawSource("aa")); err != nil {
		t.Fatal(err)
	}
	if got, err := EnsureRaw(raw); err != nil || got != raw {
		t.Errorf("EnsureRaw of a prepared image = %q, %v; want it as it is", got, err)
	}
	if err := os.WriteFile(raw, []byte("another disk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := EnsureRaw(raw); fixOrNone(err) != qemuImgFix {
		t.Errorf("EnsureRaw of a changed one = %q, %v; want a conversion", got, err)
	}
}

// What another driver records as prepared in the cloud image cache, as qemu
// does its installed Windows base, a qcow2, is no raw image of this driver's:
// it still reaches the conversion, whose gate judges it.
func TestEnsureRawOfAnotherDriversPreparedImage(t *testing.T) {
	isolateCache(t)
	t.Setenv("PATH", t.TempDir()) // with no qemu-img a conversion is an error
	if err := os.MkdirAll(linuxguest.ImageDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(linuxguest.ImageDir(), "windows-amd64.qcow2")
	if err := os.WriteFile(base, []byte("QFI\xfb"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum, err := driver.HashFileSHA256(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := linuxguest.LayerCache().Record(base, sum, "", ledger.LayerSource{
		Kind: ledger.SourcePrepared, PreparedBy: driver.PreparedBy()}); err != nil {
		t.Fatal(err)
	}
	if info, err := sourceInfo(base); err != nil || info.Source.Kind != ledger.SourcePrepared {
		t.Fatalf("the base is recorded as %+v, %v; want prepared", info, err)
	}
	if got, err := EnsureRaw(base); fixOrNone(err) != qemuImgFix {
		t.Errorf("EnsureRaw = %q, %v; want a conversion", got, err)
	}
}

// A build takes no catalog name, so neither the refusal of one nor that of an
// image with no root partition says to pass one: both name the command that
// makes the file to pass.
func TestImageRefusalsNameImagePrepare(t *testing.T) {
	isolateCache(t)
	t.Chdir(t.TempDir())
	_, catalogName := EnsureRaw("ubuntu:24.04")
	if err := os.WriteFile("disk.raw", []byte("no partitions"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, noRoot := rootPartUUID("disk.raw")
	for name, err := range map[string]error{"catalog name": catalogName, "no root": noRoot} {
		if fix := fixOrNone(err); !strings.HasSuffix(fix, "run `warden image prepare "+
			"--driver firecracker ubuntu:24.04` and give the file it prints as --image") {
			t.Errorf("%s: %v has the fix %q", name, err, fix)
		}
	}
}
