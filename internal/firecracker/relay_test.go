package firecracker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
	"github.com/buildwarden/buildwarden/driver/relaysource"
)

// settingsOf are command's settings from a config file with body, read
// through the kit as a build reads them, and the file.
func settingsOf(t *testing.T, command, body string) (driver.Settings, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "warden.toml")
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := drivercmd.ResolveRelay("firecracker", Settings,
		drivercmd.RelayKeys{Compatible: []string{relayEntry}}, command, nil, file, nil)
	if err != nil {
		t.Fatal(err)
	}
	return set, file
}

// useHostMemory makes the host's memory n MiB.
func useHostMemory(t *testing.T, n int) {
	t.Helper()
	old := hostMemoryMiB
	hostMemoryMiB = func() (int, error) { return n, nil }
	t.Cleanup(func() { hostMemoryMiB = old })
}

// useRelay puts get in place of the kit's relaysource.Get.
func useRelay(t *testing.T, get func(relaysource.Request) (*relaysource.Relay, error)) {
	t.Helper()
	old := getRelay
	getRelay = func(_ context.Context, q relaysource.Request) (*relaysource.Relay, error) {
		return get(q)
	}
	t.Cleanup(func() { getRelay = old })
}

// With nothing set the relay is the pinned release's Linux VM, of which
// nothing is checked (GLOBAL-12) and whose VM's size is the kit's to decide.
// Each key is read from [driver.firecracker] before [driver], for run and doctor
// alike, and replaces no default but its own.
func TestRelaySettings(t *testing.T) {
	const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	byDefaults := relayChoice{source: defaultRelaySource, where: byDefault,
		shapes: relaysource.Preference{Entries: []string{"linux-vm/v1"}, Where: byDefault}}
	if got, err := relaySettings(nil); err != nil || !reflect.DeepEqual(got, byDefaults) {
		t.Errorf("no settings: %+v, %v", got, err)
	}
	for _, command := range []string{drivercmd.CmdRun, drivercmd.CmdDoctor} {
		set, _ := settingsOf(t, command, "")
		if got, err := relaySettings(set); err != nil || !reflect.DeepEqual(got, byDefaults) {
			t.Errorf("%s, nothing set: %+v, %v", command, got, err)
		}

		set, file := settingsOf(t, command, "[driver]\nrelay_source = \"/other\"\n"+
			"relay_verify = \"manifest\"\nrelay_cpus = 3\nrelay_memory_mb = 700\n"+
			"[driver.firecracker]\nrelay_source = \"/srv/relay\"\n"+
			"relay_shapes = [\"linux-vm/v1\"]\nrelay_verify = \"sha256:"+digest+"\"\n"+
			"relay_memory_mb = 900\n")
		got, err := relaySettings(set)
		want := relayChoice{source: "/srv/relay", where: "in " + file,
			shapes: relaysource.Preference{Entries: []string{"linux-vm/v1"}, Where: "in " + file},
			check: relaysource.Check{Kind: relaysource.CheckSHA256, Digest: digest,
				Asked: "relay_verify = sha256:" + digest + " in " + file},
			memory: relaysource.VMSetting{Set: true, Value: 900,
				Where: file + " [driver.firecracker] relay_memory_mb"},
			cpus: relaysource.VMSetting{Set: true, Value: 3,
				Where: file + " [driver] relay_cpus"}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s, the keys set:\n%+v, %v\nwant\n%+v", command, got, err, want)
		}
	}
}

// describe lists the relay's five keys for run and doctor, with no flag, and
// each key's help states its default. It lists no other key, and none twice:
// each one seen leaves help, so what is not in it is one too many.
func TestDescribeRelayKeys(t *testing.T) {
	desc, err := Command().Description()
	if err != nil {
		t.Fatal(err)
	}
	help := map[string]string{"driver.relay_source": defaultRelaySource,
		"driver.relay_shapes": `["linux-vm/v1"]`, "driver.relay_verify": "none (default)",
		"driver.relay_memory_mb": "default and least: what the relay's release states",
		"driver.relay_cpus": "1 to 32 (default 4, or half this host's, rounded up, " +
			"whichever is lower)"}
	for _, k := range desc.Keys {
		want, ok := help[k.Key]
		if !ok {
			t.Errorf("describe lists %s, which is not one of the relay's five keys, "+
				"each once", k.Key)
			continue
		}
		delete(help, k.Key)
		if !strings.Contains(k.Usage, want) ||
			!slices.Equal(k.Commands, []string{"run", "doctor"}) {
			t.Errorf("%s for %v: %q does not say %q", k.Key, k.Commands, k.Usage, want)
		}
	}
	if len(help) != 0 {
		t.Errorf("describe lists no %v", help)
	}
	for _, f := range desc.Flags {
		if strings.HasPrefix(f.Name, "relay") {
			t.Errorf("the flag --%s", f.Name)
		}
	}
}

// The relay is asked of the kit for x86-64, into the
// build's directory, as the one entry the driver runs.
func TestGetRelayRequest(t *testing.T) {
	isolateCache(t)
	var got relaysource.Request
	useRelay(t, func(q relaysource.Request) (*relaysource.Relay, error) {
		q.Log("Downloading")
		got = q
		return nil, errors.New("stop")
	})
	c, _ := relaySettings(nil)
	c.check = relaysource.Check{Kind: relaysource.CheckManifest}
	var logged string
	if _, err := c.get(context.Background(), "/w", func(s string) { logged = s }); err == nil {
		t.Error("the kit's error is lost")
	}
	got.Log = nil
	want := relaysource.Request{Source: defaultRelaySource, Where: byDefault,
		Shapes: c.shapes, Compatible: []string{"linux-vm/v1"}, Arch: "amd64",
		Check: c.check, Dir: "/w", CacheDir: driver.CacheDir()}
	if !reflect.DeepEqual(got, want) || logged != "Downloading" {
		t.Errorf("asked %+v (logged %q), want %+v", got, logged, want)
	}
}

// The VM's size is what the kit decides from the two keys, the release's
// figure and this driver's two limits; without a relay, a memory nobody set
// is left open, and what is set is judged already.
func TestRelayVMSize(t *testing.T) {
	useHostMemory(t, 2048)
	rel := &relaysource.Relay{Entry: relayEntry, MemoryMiB: 512, Version: "9", Origin: "/r"}
	set := func(n int, where string) relaysource.VMSetting {
		return relaysource.VMSetting{Set: true, Value: n, Where: where}
	}
	halfUp := min(4, (runtime.NumCPU()+1)/2)
	for _, tc := range []struct {
		name  string
		c     relayChoice
		relay *relaysource.Relay
		want  relaysource.VMSize
		msg   string
		fix   string
	}{
		{name: "unset", relay: rel, want: relaysource.VMSize{MemoryMiB: 512, CPUs: halfUp}},
		{name: "unset, before the relay", want: relaysource.VMSize{CPUs: halfUp}},
		{name: "set, at the limits", c: relayChoice{memory: set(2048, "m"), cpus: set(32, "c")},
			relay: rel, want: relaysource.VMSize{MemoryMiB: 2048, CPUs: 32}},
		{name: "too many CPUs", c: relayChoice{cpus: set(128, "f [driver] relay_cpus")},
			msg: "f [driver] relay_cpus: 128 is more than the 32 CPUs that Firecracker " +
				"gives a VM", fix: "set it to 32 or less"},
		{name: "more memory than the host's",
			c: relayChoice{memory: set(65536, "f [driver] relay_memory_mb")},
			msg: "f [driver] relay_memory_mb: 65536 is more than the 2048 MiB that this " +
				"host has", fix: "set it to 2048 or less"},
		{name: "below the release's figure", c: relayChoice{memory: set(256, "f")}, relay: rel,
			msg: "f: 256 MiB is below the floor of 512 MiB, which the relay release 9 from " +
				"/r states for linux-vm/v1", fix: "set it to 512 or more, or remove it to " +
				"use 512"},
	} {
		got, err := tc.c.size(tc.relay)
		if got != tc.want || problemOf(err) != tc.msg || fixOrNone(err) != tc.fix {
			t.Errorf("%s: %+v, %q (%s)", tc.name, got, problemOf(err), fixOrNone(err))
		}
	}
}

// The host's memory is read, on the system builds run on.
func TestHostMemory(t *testing.T) {
	n, err := physicalMemoryMiB()
	if runtime.GOOS != "linux" {
		if err == nil {
			t.Errorf("%s: %d MiB and no error", runtime.GOOS, n)
		}
		return
	}
	if err != nil || n < 256 {
		t.Errorf("%d MiB, %v", n, err)
	}
}

// problemOf and fixOrNone are the two parts of a refusal, empty for none.
func problemOf(err error) string {
	var fe *driver.FixableError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &fe):
		return fe.Msg
	}
	return err.Error()
}

func fixOrNone(err error) string {
	var fe *driver.FixableError
	if errors.As(err, &fe) {
		return fe.Fix
	}
	return ""
}

// haveAssets gives the driver its boot assets, with a current stamp, and
// returns their directory.
func haveAssets(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := assetsDir
	assetsDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { assetsDir = old })
	for name, content := range map[string]string{buildKernel: "k", buildInitrd: "i",
		buildInitrd + ".link-channel": "WARDEN_LINK_CHANNEL=1\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The boot assets are the build VM's two, beside the driver, with nothing of
// the relay's: with either gone they are not found, and a launcher without a
// current stamp is refused.
func TestAssetsBesideTheDriver(t *testing.T) {
	dir := haveAssets(t)
	kernel, initrd := filepath.Join(dir, "firecracker-vmlinux"),
		filepath.Join(dir, "firecracker-build-initramfs.cpio.gz")
	if a, err := findAssets(); err != nil || a != (assets{Kernel: kernel,
		BuildInitramfs: initrd}) {
		t.Errorf("%+v, %v", a, err)
	}
	if err := launcherStamp().Check(); err != nil {
		t.Errorf("a current stamp: %v", err)
	}
	_ = os.Remove(initrd + ".link-channel")
	if err := launcherStamp().Check(); fixOrNone(err) != rebuildLauncher {
		t.Errorf("no stamp: %v", err)
	}
	for _, p := range []string{initrd, kernel} {
		haveAssets(t)
		dir, _ := assetsDir()
		_ = os.Remove(filepath.Join(dir, filepath.Base(p)))
		_, err := findAssets()
		if problemOf(err) != "firecracker boot assets (vmlinux and direct-boot initramfs) "+
			"not found" || fixOrNone(err) != assetsFix {
			t.Errorf("without %s: %v", filepath.Base(p), err)
		}
	}
}
