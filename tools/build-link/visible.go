//go:build linux

package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/buildwarden/buildwarden-driver-firecracker/tools/build-link/report"
)

// caseVisible is case 3 for way: a build writes markers; the next build on
// the same slot sees none; the cached image is unchanged; a build kept with
// --keep-vms leaves nothing a build on another slot sees.
func (p *prog) caseVisible(way string) {
	var bad []string
	token := fmt.Sprintf("build-link %s %d", way, time.Now().UnixNano())
	mark := report.Spec{Mode: report.ModeMark, Token: token}
	look := report.Spec{Mode: report.ModeLook}

	if b := p.build("mark-"+way, way, mark); b.code != 0 ||
		len(b.result.Found) != len(report.Markers) {
		bad = append(bad, fmt.Sprintf("the first build (exit %d) wrote markers %v",
			b.code, b.result.Found))
	}
	if b := p.build("look-"+way, way, look); b.code != 0 || !b.hasResult ||
		len(b.result.Found) > 0 {
		bad = append(bad, fmt.Sprintf("the next build on the slot (exit %d) sees %v",
			b.code, b.result.Found))
	}
	if way == wayDisk {
		if code, _ := p.cmd("image-verify", true, p.warden, "image", "verify",
			"--driver", "firecracker"); code != 0 {
			bad = append(bad, fmt.Sprintf("warden image verify exited %d", code))
		}
	}
	if b := p.build("keep-"+way, way, mark, "--keep-vms"); b.code != 0 {
		bad = append(bad, fmt.Sprintf("the kept build exited %d", b.code))
	}
	if b := p.build("look-kept-"+way, way, look); b.code != 0 || !b.hasResult ||
		len(b.result.Found) > 0 {
		bad = append(bad, fmt.Sprintf("a build beside the kept one (exit %d) sees %v",
			b.code, b.result.Found))
	}
	if code, _ := p.cmd("clean-"+way, true, p.warden, "clean", "--driver",
		"firecracker"); code != 0 || vmms() != 0 {
		bad = append(bad, fmt.Sprintf("warden clean exited %d and left %d VMM(s)", code,
			vmms()))
	}
	p.result("3", way+": nothing of another build is visible (the next build on the "+
		"slot, the cached image, a kept build)", len(bad) == 0, strings.Join(bad, "; "))
}
