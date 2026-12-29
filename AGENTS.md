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
| The relay it runs: the pinned release, its keys, its VM's size, its console | `internal/firecracker/relay.go`, `console.go`; the release is [`buildwarden/buildwarden-relay`](https://github.com/buildwarden/buildwarden-relay)'s |
| The guest files the driver embeds (the build VM's kernel, the direct-boot initramfs and its stamp, `warden-io`) | [`internal/firecracker/guestfiles/`](internal/firecracker/guestfiles/), written there untracked by `make assets`, which `make build` runs; nothing else finds a guest file, and a test in `cmd/warden-driver-firecracker` checks that no file names a lookup of the kit's |
| The build VM's kernel and the direct-boot initramfs, and their pins | [`tools/firecracker-vm/`](tools/firecracker-vm/); when a kernel pin moves, its `output/kernel.config` is checked in as `kernel.config`; a pin moves with its source, in `sources` and `source-offer.txt` there |
| How the driver is released: tags, a release's files, a dry run, the source attached | [`docs/releasing.md`](docs/releasing.md); `.github/workflows/release.yml`, whose steps common to every driver are the kit's `driver-release` |
| The native proof of the build link (DRV-83) | [`tools/build-link/`](tools/build-link/), built by `make build-link` |
| What a user reads | [`docs/driver.md`](docs/driver.md) and [`docs/installation.md`](docs/installation.md) |
| The kit, `warden`, `warden-io` and the contract's suite | `github.com/buildwarden/buildwarden` at the version `go.mod` requires (the kit pin), moved by an ordinary item; `make build` and `make driver-conformance` build them from it |

The driver imports only the kit of buildwarden's module: `driver`,
`driver/buildlink`, `driver/drivercmd`, `driver/linuxguest`,
`driver/relaysource`, `driver/relayvm`, `driver/resolvers`,
`driver/winguest`, `ledger` and `relaycfg` (a test in
`cmd/warden-driver-firecracker` checks). buildwarden keeps a frozen copy of
the driver, linked into `warden`, until its removal; changes are made here.

## Tests

`make test` runs the unit tests: the commands over a fake host, reap over
live processes (Linux), the relay's keys, size, console and end over a program
in Firecracker's place (Linux), `tools/build-link`'s verdicts, the kernel
config, the source pinned for what `tools/firecracker-vm` makes, and a released
driver's `describe`. CI also runs `make lint` for
Linux, macOS and Windows, `make build`, which compiles the guest kernel, `make
test-assets`, which checks the four files embedded, and the driver contract's
static tier (`make driver-conformance DRIVER_CONFORMANCE_FLAGS="--tier
static"`). A pull request labelled `release` also gets a dry run of the release.

CI's `vm-build` boots VMs on a hosted runner with KVM: the driver CI just built,
named by its file, under a released `warden` and Firecracker, each pinned in
`.github/workflows/ci.yml` by version and digest. It runs setup and doctor, a
direct-boot build, an Ubuntu 24.04 build with a file of the context and an HTTPS
page, and builds ended by `SIGINT`, by `SIGTERM` and by their VMMs killed, and
checks that none leaves a VM or a directory behind. Everything else that needs a
VM only the `linux-kvm` round below covers: `warden` at the kit pin, `kill -9`
of `warden` or the driver, `--keep-vms` and `clean`, the suite's lifecycle tier,
the proof of the build link, the relay's options and failures, and timing.

How `linux-kvm` validates, from this repository at the pushed head, with no
other `warden-driver-firecracker` on `PATH`, after `make build`, with
`dist/warden`. Every case runs unattended; a session that cannot run `sudo`
gives the step back with the reason. `$S` is a scratch directory outside the worktree. A build with keys
set takes them from a file, `--config $S/<case>.toml`.

1. Setup and doctor: `sudo dist/warden setup --driver firecracker --slots 2`,
   which leaves exactly two slots (it removes any others and says how many),
   then `dist/warden doctor --driver firecracker` as root and as the user;
   `dist/warden driver list` shows the driver beside warden.
2. Builds, each naming its script with `--script`: a direct-boot build and
   `warden inspect`; `warden image prepare --driver firecracker`, which prints
   the file of the Ubuntu 24.04 image, then a build with `--image` on that file,
   whose script fetches a file of the context (`warden-io fetch`) and an HTTPS
   page, and `warden inspect --verify-disks`; the build converts nothing, so
   `image list` names the same files before and after it; `image verify`.
   `--dockerfile` is refused, and so is a build that names nothing in a
   directory that holds a `Dockerfile` and a `build.sh`; neither starts a
   Firecracker.
3. Ends: a build ended by `SIGINT` (exit 130), by `SIGTERM` (exit 1) and by
   its VMMs killed (exit 1); `kill -9` of `warden` mid-build, after which the
   driver tears down by itself; `kill -9` of the driver alone, after which
   `warden` reaps; the driver stopped with `kill -STOP` and `warden` killed,
   after which `warden clean --driver firecracker` kills the run process and
   the VMMs and removes the work directories, and a second clean removes 0;
   `--keep-vms` on a build whose script finishes, after which the relay VM
   still runs once the driver has ended (within seconds `pgrep -x
   firecracker` lists its pid alone) and `relay.console` is still in the work
   directory, then `warden clean`, which removes both. The build VM is not
   expected there: it resets when its script ends, and its VMM exits by itself
   (direct boot: warden-io, its init, exits, so the kernel panics and resets;
   a disk image: the seed's last command is `reboot -f`). The case protects
   that what is kept outlives the driver, and that `warden clean` then removes
   it; the relay VM, which nothing in it ends, shows both. After each, `pgrep
   -x firecracker` finds nothing of the build and the work root is empty.
4. The suite: `make driver-conformance` with both tiers, the flags used
   recorded: `DRIVER_CONFORMANCE_FLAGS="--image <the file case 2 prepared>
   --exit-script $S/exit.sh"`, `exit.sh` being `reboot -f`.
5. Comparison: setup, doctor, image list, image verify and a direct-boot
   build's output, against a `warden` at the same pin with no driver binary
   (the linked copy) on the same host. That copy boots its own Go relay, so it
   runs from a buildwarden checkout at the pin: `git worktree add --detach` of
   its clone at the version `go.mod` requires, there `make build` and `make
   relay-vm ARCH=x86_64 NO_MODULES=1`, then into its `dist/`, copy
   `tools/relay-vm/output/x86_64/initramfs.cpio.gz` as
   `firecracker-relay-initramfs.cpio.gz`, and from this repository's
   `internal/firecracker/guestfiles/` `vmlinux` as `firecracker-vmlinux`,
   `initramfs.cpio.gz` as `firecracker-build-initramfs.cpio.gz` and
   `link-channel` as `firecracker-build-initramfs.cpio.gz.link-channel`. They
   differ only by the relay (the download line,
   `relay.log`, the relay VM's own refusals and size, and what a build
   reaches through it) and the binary's own changes (the driver list's line,
   doctor's final `ok`, the kit's error prefix, clean's reaping of dead
   builds, the fix texts naming `make build`, doctor's `guest files` line and
   its refusal's own words, the kernel's and initramfs's lines of `image
   verify`, the bug URL, `image list` printing firecracker's line before the linked
   drivers' while any of them has a cached image, setup's line of the slots it
   removed, and the build link: the per-build check, doctor's `build link:`
   lines and host firewall posture line, setup's repair of a slot and its
   firewalld check).
6. The build link (DRV-83 cases 1 to 4): `make build-link`, then `sudo
   dist/build-link`, on at least two slots with none in use and firewalld
   installed on the host (it need not run) for its firewalld case. Each case
   runs a disk-image build (`ubuntu:24.04`, which it prepares) and a direct-boot
   one. In case 2 a private LAN address and `169.254.169.254` through the relay are its
   `502`, recorded; the line `2 upstream-allow` is a direct-boot build with
   `[vm] upstream_allow` listing the metadata address, which the relay then
   carries, and each private address of the host, which stay `502`. Its
   lines and its evidence directory are the step's evidence; a case it
   reports `not run` gives the step back with the reason.
7. The relay's release: a default direct-boot build twice, with no relay in
   the cache before the first (`~/.cache/warden/relay` moved aside, and put
   back after the case): the first says `Downloading relay`, the second does
   not; `warden inspect` passes, and `relay.log` has `started: mode vm`,
   `<claim token>` and no token, which is what follows `warden.claim_token=`
   in `relay.json`, in the build's work directory (`<--tmpdir>/warden-firecracker-*`)
   while a build runs. The clock: a build with `-v`, each line of its output
   given the host's UTC time as it comes, has the relay's `started: mode vm`
   line, which starts with the relay's own time, within 2 s of it. A local copy
   of the release (`gh release download <tag> --repo
   buildwarden/buildwarden-relay`) as `relay_source` with `relay_verify =
   "manifest"` builds; with `relay_verify` naming a wrong `sha256:` it is
   refused with no VM started.
8. A relay VM that does not boot: a copy of the release whose
   `linux-vm_amd64_initramfs` is an empty file, as `relay_source`, ends the
   build within seconds with `the relay VM stopped`, the console's last lines
   and the path of `relay.log`; `pgrep -x firecracker` then finds nothing, and
   a default build takes slot 0 (`starting relay on slot 0`).
9. The relay VM's size, read from `machine-config` in `relay.json` in the
   build's work directory while a build runs: with nothing set, the release's
   memory (512 MiB) and the default CPUs (4, or half the host's rounded up,
   whichever is lower: 1 on a host with 2); with `relay_memory_mb = 1024` and
   `relay_cpus = 2`, those, and the build passes. `relay_memory_mb = 256` and
   `relay_cpus = 33` are each refused with no VM started, and `relay_cpus = 0`
   by `doctor`.
10. Timing, evidence with no limit: a direct-boot build of a script of one
    line, `true`, three times each, the wall time of `warden build` recorded
    (`time -p`), at `git merge-base HEAD origin/program/componentization` and
    at the head, on the same slots with nothing else running, after one build
    of each that is not counted. The first is a worktree of this repository at
    that commit, after `make build` there. Where that commit still read its
    guest files from `dist/` (its `Makefile` writes `dist/firecracker-vmlinux`),
    its `dist/` gets the head's under the names of case 5, where
    `tools/firecracker-vm` builds the same (else `make assets` there); where it
    still ran the Go relay (its `Makefile` builds `warden-relay-linux-amd64`),
    also case 5's `firecracker-relay-initramfs.cpio.gz`.
11. One file:
    - After `make build` alone, copy the driver into an empty directory and
      `warden` into another, neither with a source tree above it. With the
      driver's directory first on `PATH`, and no `go` there: `doctor` ends with
      `ok`; a direct-boot build and one in case 2's Ubuntu 24.04 image pass,
      with `warden inspect`. Each `driver.json` names that copy, and its directory still
      holds one file. The kernel's digest in both records, the initrd's in the
      direct-boot one and `warden-io`'s in both seeds are those of `vmlinux`,
      `initramfs.cpio.gz` and `warden-io` in `internal/firecracker/guestfiles/`.
    - The same two builds with junk files beside the driver named
      `firecracker-vmlinux`, `firecracker-build-initramfs.cpio.gz`,
      `firecracker-build-initramfs.cpio.gz.link-channel` and
      `warden-io-linux-amd64`, and above it a `go.mod` that declares
      buildwarden's module: both pass, with the same digests.
    - After these, `warden image verify --driver firecracker` names no build's
      work directory.
    - A driver made by plain `go build ./cmd/warden-driver-firecracker` is
      refused by a build, and `doctor` fails on its `guest files` line, both
      with `this warden-driver-firecracker was built without its guest files`
      and its fix, and no Firecracker starts.
12. A release's file, when the pull request has the label `release`, from the
    artifact `release` of the dry run at the pushed head, downloaded as
    [`docs/releasing.md`](docs/releasing.md), "A dry run", says, its execute
    permission restored there:
    - `go tool driver-release check
      release/registry-entry-firecracker-linux-amd64.json
      release/warden-driver-firecracker-linux-amd64` passes and says that
      `describe was run`.
    - Copied alone into an empty directory as `warden-driver-firecracker`, that
      file passes `make driver-conformance DRIVER=<it>
      DRIVER_CONFORMANCE_FLAGS="--tier static"`.
    - With that directory first on `PATH`, `warden` in another and no `go`
      there: `doctor` ends with `ok`, and two builds pass, each naming its script
      with `--script`, with `warden inspect`: a direct-boot one, and one in
      Ubuntu 24.04 with `--image` on the file that `warden image prepare --driver
      firecracker` prints. Their kernel is the one GitHub's Linux compiled, not
      this host's.

At the end the host's own slots are put back as they were found (its
`warden-firecracker.service`, or `setup` with their number), and `sudo
dist/warden doctor --driver firecracker` passes.

## Working here

- `program/componentization` is the program trunk. It is not a trunk: it moves only by
  merged pull requests, and no agent pushes to it directly, force-pushes it or
  deletes it.
- Never push `main`, force-push, or delete a remote branch (FLOW-16, FLOW-17).
- Agent sessions are recorded only to `buildwarden/buildwarden-sessions` (FLOW-18):
  `.entire/settings.json` names it, and the `sessions-private` check enforces
  it.
