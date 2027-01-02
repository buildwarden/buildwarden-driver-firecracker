package firecrackervm

import (
	"crypto/sha256"
	"crypto/sha512"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// source is one program of the file sources: the kernel, which build-kernel.sh
// compiles and which has no commit, or one of Alpine's recipes; its upstream
// files' lines and its licence texts.
type source struct {
	name, version, commit, license string
	files                          [][2]string // the sum and the URL
	texts                          []string
}

func sources(t *testing.T) []source {
	t.Helper()
	var out []source
	for _, line := range strings.Split(read(t, "sources"), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 0 || strings.HasPrefix(line, "#"):
		case f[0] == "build" && len(f) == 4:
			out = append(out, source{name: f[1], version: f[2], license: f[3]})
		case f[0] == "recipe" && len(f) == 5:
			out = append(out, source{name: f[1], version: f[2], commit: f[3], license: f[4]})
		case f[0] == "file" && len(f) == 3 && len(out) > 0:
			s := &out[len(out)-1]
			s.files = append(s.files, [2]string{f[1], f[2]})
		case f[0] == "license" && len(f) == 2 && len(out) > 0 && len(out[len(out)-1].files) > 0:
			s := &out[len(out)-1]
			s.texts = append(s.texts, f[1])
		default:
			t.Errorf("sources: a line of no form: %q", line)
		}
	}
	return out
}

// The source pinned is that of the kernel build-kernel.sh compiles, by its
// version and with exactly the files it downloads, of the BusyBox
// build-initramfs.sh pins, and of the three libraries in that BusyBox, each
// recipe with a whole commit, and each with an upstream file, its sum and a
// licence text; and the offer every release makes names each version, recipe
// and file of it, and nothing else as source.
func TestSourcesAreOfThePinsAndOffered(t *testing.T) {
	kernel, initramfs := read(t, "build-kernel.sh"), read(t, "build-initramfs.sh")
	offer := read(t, "source-offer.txt")
	pins := map[string]string{"linux": "KERNEL_VERSION", "busybox": "BUSYBOX_VERSION",
		"musl": "", "utmps": "", "skalibs": ""}
	links := 0
	for _, s := range sources(t) {
		pin, ok := pins[s.name]
		if !ok {
			t.Errorf("sources has %s twice, or it is in no file of the driver", s.name)
		}
		delete(pins, s.name)
		script, sumForm := initramfs, `^[0-9a-f]{128}$`
		wants := []string{" " + s.version}
		if s.name == "linux" {
			script, sumForm = kernel, `^[0-9a-f]{64}$`
			var sums []string
			for _, m := range regexp.MustCompile(`(?m)^\w+_SHA256="([0-9a-f]{64})"`).
				FindAllStringSubmatch(kernel, -1) {
				sums = append(sums, m[1])
			}
			var have []string
			for _, f := range s.files {
				have = append(have, f[0])
			}
			if strings.Join(have, " ") != strings.Join(sums, " ") {
				t.Errorf("sources has the kernel's files %v, and build-kernel.sh takes %v",
					have, sums)
			}
			firecracker := regexp.MustCompile(`FIRECRACKER_VERSION="([^"]+)"`).
				FindStringSubmatch(kernel)
			if firecracker == nil || !strings.Contains(s.files[len(s.files)-1][1],
				"/"+firecracker[1]+"/") {
				t.Errorf("the guest configuration in sources is not of build-kernel.sh's "+
					"Firecracker %v", firecracker)
			}
		} else {
			if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(s.commit) {
				t.Errorf("sources: %s lacks a whole commit", s.name)
			}
			wants = append(wants, "- https://github.com/alpinelinux/aports/tree/"+s.commit+
				"/main/"+s.name+"\n")
			links++
		}
		if pin != "" && !strings.Contains(script, pin+`="`+s.version+`"`) {
			t.Errorf("sources has %s %s, which is not the scripts' %s", s.name, s.version, pin)
		}
		if len(s.files) == 0 || len(s.texts) == 0 {
			t.Errorf("sources: %+v lacks a file or a licence text", s)
		}
		for _, f := range s.files {
			if !regexp.MustCompile(sumForm).MatchString(f[0]) ||
				!strings.HasPrefix(f[1], "https://") {
				t.Errorf("sources: the file %v lacks its sum or an https URL", f)
			}
			wants = append(wants, fmt.Sprintf("- %s (sha%d %s)\n", f[1], 4*len(f[0]), f[0]))
			links++
		}
		for _, want := range wants {
			if !strings.Contains(offer, want) {
				t.Errorf("source-offer.txt lacks %q, of %s", want, s.name)
			}
		}
	}
	for name := range pins {
		t.Errorf("sources lacks %s", name)
	}
	// Besides the pinned source, the offer links the licence, this repository,
	// which has the kernel's script and configuration, and where to ask.
	if n := strings.Count(offer, "\n- "); n != links+3 {
		t.Errorf("source-offer.txt has %d links, want %d of the source and 3 more", n, links)
	}
	// The offer sends the reader to the archive by the name release.yml gives it.
	const archive = "warden-driver-firecracker-sources.tar"
	if !strings.Contains(offer, " the release itself, "+archive+".\n") ||
		!strings.Contains(read(t, "../../.github/workflows/release.yml"), "-cf release/"+archive+" ") {
		t.Errorf("source-offer.txt and release.yml do not both name the archive %s", archive)
	}
	alpine := regexp.MustCompile(`ALPINE_VERSION="([^"]+)"`).FindStringSubmatch(initramfs)
	if alpine == nil || !strings.Contains(offer, "from Alpine "+alpine[1]+",") {
		t.Errorf("source-offer.txt does not name build-initramfs.sh's Alpine %v", alpine)
	}
}

func posix(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range append([]string{"sh"}, tools...) {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on this host", tool)
		}
	}
}

func write(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

// A busybox-static that says another source built it than sources pins stops
// the script, naming what it says, before anything is made of it, though its
// checksum is the one pinned; so the pin does not move without the source.
func TestAnotherSourceStopsTheBuild(t *testing.T) {
	posix(t, "tar", "gzip", "sha256sum")
	script := read(t, "build-initramfs.sh")
	var busybox source
	for _, s := range sources(t) {
		if s.name == "busybox" {
			busybox = s
		}
	}
	info := fmt.Sprintf("pkgname = busybox-static\npkgver = %s\norigin = busybox\n"+
		"commit = %s\nlicense = %s\n", busybox.version, busybox.commit, busybox.license)
	for name, tc := range map[string]struct{ old, new, want string }{
		// The package holds nothing but what it says of itself, so the script
		// goes on to miss the program in it.
		"the pinned source": {"", "", "bin/busybox.static"},
		"another version":   {"pkgver = ", "pkgver = 9", "  recipe busybox 9"},
		"another commit": {"commit = ", "commit = 0",
			"tools/firecracker-vm/sources does not have"},
		"another recipe":        {"origin = busybox", "origin = toybox", "  recipe toybox "},
		"another licence":       {"GPL-2.0-only", "GPL-3.0-only", " GPL-3.0-only"},
		"no word of its source": {info, "", "\n  recipe    \n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "apk", ".PKGINFO"),
				strings.Replace(info, tc.old, tc.new, 1), 0o600)
			apk := filepath.Join(dir, ".cache", "busybox-static-"+busybox.version+".apk")
			if err := os.MkdirAll(filepath.Dir(apk), 0o755); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command("tar", "-czf", apk, "-C", filepath.Join(dir, "apk"),
				".PKGINFO").CombinedOutput(); err != nil {
				t.Fatalf("tar: %v %s", err, out)
			}
			write(t, filepath.Join(dir, "build-initramfs.sh"),
				regexp.MustCompile(`BUSYBOX_SHA256="[0-9a-f]{64}"`).ReplaceAllString(script,
					fmt.Sprintf(`BUSYBOX_SHA256="%x"`, sha256.Sum256([]byte(read(t, apk))))), 0o600)
			write(t, filepath.Join(dir, "sources"), read(t, "sources"), 0o600)
			out, err := exec.Command("sh", filepath.Join(dir, "build-initramfs.sh")).
				CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Errorf("%v, want a stop with %q:\n%s", err, tc.want, out)
			}
			if _, err := os.Stat(filepath.Join(dir, "output", "initramfs.cpio.gz")); err == nil {
				t.Error("the script made an initramfs of the package")
			}
		})
	}
}

// fetch-sources.sh keeps what the kernel is built with and each recipe's whole
// directory, their upstream files and the licence texts in those, and downloads
// nothing it has; and it stops, saying which, at a file with another content,
// at a sum or a version the recipe does not give, and at a source that does not
// answer. Local files stand in for the network: git's configuration maps the
// address of aports to a repository here, and curl is a script.
func TestFetchSources(t *testing.T) {
	posix(t, "git", "tar", "gzip")
	dir := t.TempDir()
	run := func(name string, args ...string) string {
		t.Helper()
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v %s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	upstream := filepath.Join(dir, "upstream")
	write(t, filepath.Join(upstream, "lib-1.2", "COPYING"), "the terms\n", 0o600)
	write(t, filepath.Join(upstream, "lib-1.2", "legal", "NOTE"), "a note\n", 0o600)
	tarball := filepath.Join(upstream, "lib-1.2.tar.gz")
	run("tar", "-czf", tarball, "-C", upstream, "lib-1.2")
	data, err := os.ReadFile(tarball)
	if err != nil {
		t.Fatal(err)
	}
	sum := fmt.Sprintf("%x", sha512.Sum512(data))

	aports := filepath.Join(dir, "aports")
	write(t, filepath.Join(aports, "main", "lib", "APKBUILD"),
		"pkgver=1.2\npkgrel=3\nsha512sums=\"\n"+sum+"  lib-1.2.tar.gz\n\"\n", 0o600)
	write(t, filepath.Join(aports, "main", "lib", "fix.patch"), "a patch\n", 0o600)
	run("git", "init", "-q", aports)
	run("git", "-C", aports, "config", "uploadpack.allowFilter", "true")
	run("git", "-C", aports, "add", ".")
	run("git", "-C", aports, "-c", "user.name=t", "-c", "user.email=t", "-c",
		"commit.gpgsign=false", "commit", "-q", "-m", "lib")
	commit := run("git", "-C", aports, "rev-parse", "HEAD")

	bin := filepath.Join(dir, "bin")
	write(t, filepath.Join(bin, "curl"), `#!/bin/sh
while [ $# -gt 1 ]; do
    if [ "$1" = -o ]; then out="$2"; fi
    shift
done
echo "fetched $1"
cp "$UPSTREAM/${1##*/}" "$out"
`, 0o755)
	script := filepath.Join(dir, "tools", "fetch-sources.sh")
	write(t, script, read(t, "fetch-sources.sh"), 0o755)
	const url = "https://example.com/lib-1.2.tar.gz"
	fetch := func(out string, lines ...string) (string, error) {
		write(t, filepath.Join(dir, "tools", "sources"), "# a comment\n\n"+
			strings.Join(lines, "\n")+"\n", 0o600)
		c := exec.Command("sh", script, out)
		c.Env = append(os.Environ(), "UPSTREAM="+upstream,
			"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=url.file://"+aports+".insteadOf",
			"GIT_CONFIG_VALUE_0=https://github.com/alpinelinux/aports")
		said, err := c.CombinedOutput()
		return string(said), err
	}

	recipe := "recipe lib 1.2-r3 " + commit + " MIT"
	// The kernel is a build of the scripts beside this one, whose sums are SHA-256.
	kernelSum := fmt.Sprintf("%x", sha256.Sum256(data))
	write(t, filepath.Join(dir, "tools", "build-kernel.sh"),
		"KERNEL_VERSION=\"6.1\"\nKERNEL_SHA256=\""+kernelSum+"\"\n", 0o600)
	write(t, filepath.Join(dir, "tools", "kernel-required.config"), "CONFIG_X=y\n", 0o600)
	const build = "build linux 6.1 GPL-2.0-only"
	good := []string{build, "file " + kernelSum + " " + url, "license lib-1.2/COPYING", recipe,
		"file " + sum + " " + url, "license lib-1.2/COPYING",
		"license lib-1.2/legal/NOTE"}
	out := filepath.Join(dir, "out")
	if said, err := fetch(out, good...); err != nil {
		t.Fatalf("%v %s", err, said)
	}
	for name, want := range map[string]string{
		"linux-6.1/recipe/kernel-required.config": "CONFIG_X=y\n",
		"linux-6.1/lib-1.2.tar.gz":                string(data),
		"licenses/linux-COPYING":                  "the terms\n",
		"lib-1.2-r3/recipe/fix.patch":             "a patch\n",
		"lib-1.2-r3/lib-1.2.tar.gz":               string(data),
		"licenses/lib-COPYING":                    "the terms\n",
		"licenses/lib-legal-NOTE":                 "a note\n",
	} {
		if got := read(t, filepath.Join(out, filepath.FromSlash(name))); got != want {
			t.Errorf("%s has %d bytes, want %d", name, len(got), len(want))
		}
	}
	if said, err := fetch(out, good...); err != nil || strings.Contains(said, "fetched") {
		t.Errorf("a second run downloads again, or fails: %v %s", err, said)
	}
	for _, name := range []string{"lib-1.2-r3", "linux-6.1"} {
		write(t, filepath.Join(out, name, "lib-1.2.tar.gz"), "another", 0o600)
		if said, err := fetch(out, good...); err == nil || !strings.Contains(said,
			name+"/lib-1.2.tar.gz is not the file tools/firecracker-vm/sources pins") {
			t.Errorf("another content of %s: %v %s", name, err, said)
		}
	}
	for want, lines := range map[string][]string{
		"builds another version of lib than 1.2-r4":     {strings.Replace(recipe, "-r3", "-r4", 1)},
		"builds another version of the kernel than 6.2": {"build linux 6.2 GPL-2.0-only"},
		"build-kernel.sh does not give the sum":         {build, "file " + sum + " " + url},
		"does not give the commit": {strings.Replace(recipe, commit,
			strings.Repeat("0", 40), 1)},
		"APKBUILD does not give the sum":                       {recipe, "file " + strings.Repeat("0", 128) + " " + url},
		"https://example.com/gone.tar.gz cannot be downloaded": {recipe, "file " + sum + " https://example.com/gone.tar.gz"},
		"has no lib-1.2/LICENSE":                               {recipe, "file " + sum + " " + url, "license lib-1.2/LICENSE"},
		"a line that starts with files":                        {"files x"},
	} {
		if said, err := fetch(filepath.Join(t.TempDir(), "out"), lines...); err == nil ||
			!strings.Contains(said, want) || strings.Contains(said, "Every pinned") {
			t.Errorf("%v, want a stop with %q:\n%s", err, want, said)
		}
	}
}
