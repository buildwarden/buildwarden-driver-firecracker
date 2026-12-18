# AGENTS.md

Context for AI agents working in this repository.

This is the BuildWarden firecracker driver (`buildwarden/buildwarden-driver-firecracker`), a component of the
componentization program. Its design, and the standards it follows until it
has its own, live in
[`buildwarden/buildwarden`](https://github.com/buildwarden/buildwarden):

- the program: `docs/design/componentization.md` and
  `docs/design/program-north-star.md`;
- the standards: `docs/development/README.md`;
- the Loop Contract (LOOP-01 to LOOP-09), the rules the development loop runs
  under in every repository it works in: `docs/development/loop-contract.md`,
  until it moves to
  [`buildwarden/buildwarden-ai-workflow`](https://github.com/buildwarden/buildwarden-ai-workflow), the
  loop's repository.

How work is designed, queued, reviewed and merged here is `LOOP.md` in
[`buildwarden/buildwarden-ai-workflow`](https://github.com/buildwarden/buildwarden-ai-workflow);
this repository's profile under it is [`loop-profile.yaml`](loop-profile.yaml).
Before pushing, run `make lint` and `make test`, and `make lint` with
`GOOS=darwin` and `GOOS=windows` when you touched files built for them.

## Where things are

| You need | Read |
|---|---|
| The binary's `main` | [`cmd/warden-driver-firecracker/`](cmd/warden-driver-firecracker/) |
| The driver: its commands for the kit, run, reap, doctor, setup, images, clean | [`internal/firecracker/`](internal/firecracker/); `command.go` maps the contract's commands |
| The guest kernel and the direct-boot initramfs | [`tools/firecracker-vm/`](tools/firecracker-vm/), built by `make assets` |
| The native proof of the build link (DRV-83) | [`tools/build-link/`](tools/build-link/), built by `make build-link` |
| What a user reads | [`docs/driver.md`](docs/driver.md) and [`docs/installation.md`](docs/installation.md) |
| The kit, `warden`, the Go relay, `warden-io` and the contract's suite | `github.com/buildwarden/buildwarden` at the version `go.mod` requires (the kit pin), moved by an ordinary item; `make build` and `make driver-conformance` build them from it |

The driver imports only the kit of buildwarden's module: `driver`,
`driver/buildlink`, `driver/drivercmd`, `driver/linuxguest`,
`driver/relaysource`, `driver/relayvm`, `driver/resolvers`,
`driver/winguest`, `ledger` and `relaycfg` (a test in
`cmd/warden-driver-firecracker` checks). buildwarden keeps a frozen copy of
the driver, linked into `warden`, until its removal; changes are made here.

## Tests

`make test` runs the unit tests: the commands over a fake host, reap over
live processes (Linux), and the kernel config. CI also runs `make lint` for
Linux, macOS and Windows, `make build`, and the driver contract's static tier
(`make driver-conformance DRIVER_CONFORMANCE_FLAGS="--tier static"`).

How `linux-kvm` validates, from this repository at the pushed head, after
`make build` and `make assets`, with `dist/warden`:

1. Setup and doctor: `sudo dist/warden setup --driver firecracker --slots 2`,
   which leaves exactly two slots (it removes any others and says how many),
   then `dist/warden doctor --driver firecracker` as root and as the user;
   `dist/warden driver list` shows the driver beside warden. A session that
   cannot run `sudo` gives the step back with the reason.
2. Builds: a direct-boot build and `warden inspect`; an Ubuntu 24.04 build
   with a `COPY` and an HTTPS fetch and `warden inspect --verify-disks`;
   `warden image prepare --driver firecracker`, then `image list` and
   `image verify`.
3. Ends: a build ended by `SIGINT` (exit 130), by `SIGTERM` (exit 1) and by
   its VMMs killed (exit 1); `kill -9` of `warden` mid-build, after which the
   driver tears down by itself; `kill -9` of the driver alone, after which
   `warden` reaps; the driver stopped with `kill -STOP` and `warden` killed,
   after which `warden clean --driver firecracker` kills the run process and
   the VMMs and removes the work directories, and a second clean removes 0;
   `--keep-vms`, then `warden clean`. After each, `pgrep -x firecracker`
   finds nothing of the build and the work root is empty.
4. The suite: `make driver-conformance` with both tiers, the flags used
   recorded.
5. Comparison: setup, doctor, image list, image verify and a direct-boot
   build's output, against a `warden` at the same pin with no driver binary
   (the linked copy) on the same host: they differ only by the binary's own
   changes (the driver list's line, doctor's final `ok`, the kit's error
   prefix, clean's reaping of dead builds, the fix texts naming `make
   assets`, the bug URL, `image list` printing firecracker's line
   before the linked drivers' while any of them has a cached image, and
   the build link: the per-build check, doctor's `build link:` lines and
   host firewall posture line, setup's repair of a slot and its firewalld
   check).
6. The build link (DRV-83 cases 1 to 4): `make build-link`, then `sudo
   dist/build-link`, on at least two slots with none in use and firewalld
   installed on the host (it need not run) for its firewalld case. Each case
   runs a disk-image (`FROM ubuntu:24.04`) and a direct-boot build. Its
   lines and its evidence directory are the step's evidence; a case it
   reports `not run` gives the step back with the reason.

## Working here

- `program/componentization` is the program trunk. It is not a trunk: it moves only by
  merged pull requests, and no agent pushes to it directly, force-pushes it or
  deletes it.
- Never push `main`, force-push, or delete a remote branch (FLOW-16, FLOW-17).
- Agent sessions are recorded only to `buildwarden/buildwarden-sessions` (FLOW-18):
  `.entire/settings.json` names it, and the `sessions-private` check enforces
  it.
