package firecracker

import (
	"fmt"

	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

// relayCommands are the commands that read the relay's keys.
var relayCommands = []string{drivercmd.CmdRun, drivercmd.CmdDoctor}

// Settings are the firecracker driver's flag and keys
// (specs/driver-contract/v1.md, Configuration): setup's --slots, and the five
// common keys of the relay's release and its VM's size, read in
// [driver.firecracker] and then in [driver].
var Settings = []drivercmd.Setting{
	{Name: "slots", Type: drivercmd.Int, Flag: "slots",
		Commands: []string{drivercmd.CmdSetup},
		Usage: fmt.Sprintf("network slots to create, 1-%d (default %d)",
			MaxSlots, DefaultSlots)},
	{Name: "relay-source", Type: drivercmd.String, Common: "relay_source",
		Commands: relayCommands,
		Usage: "where the relay's release comes from, a path or an https URL " +
			"(default " + defaultRelaySource + ")"},
	{Name: "relay-shapes", Type: drivercmd.StringList, Common: "relay_shapes",
		Commands: relayCommands,
		Usage: "what to take from the relay's release, in order (default [\"" +
			relayEntry + "\"], the one entry this driver runs)"},
	{Name: "relay-verify", Type: drivercmd.String, Common: "relay_verify",
		Commands: relayCommands,
		Usage: "what to check of the relay's release: none (default), manifest or " +
			"sha256:<hex>"},
	{Name: "relay-memory", Type: drivercmd.Int, Common: "relay_memory_mb",
		Commands: relayCommands,
		Usage: "the relay VM's memory in MiB (default and least: what the relay's " +
			"release states)"},
	{Name: "relay-cpus", Type: drivercmd.Int, Common: "relay_cpus",
		Commands: relayCommands,
		Usage: "the relay VM's CPUs, 1 to 32 (default 4, or half this host's, " +
			"rounded up, whichever is lower)"},
}
