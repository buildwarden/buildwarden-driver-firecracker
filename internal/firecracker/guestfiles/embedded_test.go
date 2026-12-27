//go:build guestfiles

package guestfiles

import (
	"bytes"
	"debug/buildinfo"
	"debug/elf"
	"os/exec"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver/buildlink"
)

const kitModule = "github.com/buildwarden/buildwarden"

// What make assets made is what the driver needs: all four files, an
// uncompressed x86-64 kernel, which is what Firecracker boots, warden-io built
// from the kit pin for the guest, and an initramfs of this kit's link channel.
// CI runs it after make build.
func TestEmbedded(t *testing.T) {
	files, err := Get()
	if err != nil {
		t.Fatal(err)
	}
	if len(files.Initramfs) == 0 {
		t.Error("the initramfs is empty")
	}
	if k, err := elf.NewFile(bytes.NewReader(files.Kernel)); err != nil {
		t.Errorf("the kernel: %v", err)
	} else if k.Machine != elf.EM_X86_64 || k.Type != elf.ET_EXEC {
		t.Errorf("the kernel is %v %v, want an x86-64 executable", k.Machine, k.Type)
	}
	if err := buildlink.CheckEmbeddedStamp(files.Stamp, buildlink.Channel); err != nil {
		t.Error(err)
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Version}}", kitModule).Output()
	if err != nil {
		t.Fatalf("reading the kit pin: %v", err)
	}
	pin := strings.TrimSpace(string(out))
	info, err := buildinfo.Read(bytes.NewReader(files.WardenIO))
	if err != nil {
		t.Fatalf("warden-io: %v", err)
	}
	set := map[string]string{}
	for _, s := range info.Settings {
		set[s.Key] = s.Value
	}
	if info.Path != kitModule+"/cmd/warden-io" || info.Main.Version != pin ||
		set["GOOS"] != "linux" || set["GOARCH"] != "amd64" {
		t.Errorf("warden-io is %s %s for %s/%s, want the pin %s for linux/amd64",
			info.Path, info.Main.Version, set["GOOS"], set["GOARCH"], pin)
	}
}
