# Installation

The driver runs on an x86_64 Linux host with KVM. It is one file, which `warden`
[downloads](#install-the-driver). You can also install a
[release's](#from-a-release) by hand, or [build it from this
repository](#from-source).

## Prerequisites

Requires an x86_64 Linux host with KVM (`/dev/kvm`), your user in the `kvm`
group, and the `firecracker` binary (v1.17.0 or later) on `PATH`:

```sh
sudo usermod -aG kvm "$USER"     # then log in again
v=v1.17.0
curl -fsSLO https://github.com/firecracker-microvm/firecracker/releases/download/$v/firecracker-$v-x86_64.tgz
curl -fsSLO https://github.com/firecracker-microvm/firecracker/releases/download/$v/firecracker-$v-x86_64.tgz.sha256.txt
sha256sum -c firecracker-$v-x86_64.tgz.sha256.txt
tar -xzf firecracker-$v-x86_64.tgz
sudo install -m 0755 release-$v-x86_64/firecracker-$v-x86_64 /usr/local/bin/firecracker

# Host networking and disk-image tools (Debian/Ubuntu)
sudo apt install iproute2 nftables iptables qemu-utils genisoimage
```

## Install the driver

It needs `warden` later than v0.7.0-dev.9, and no Go. Install it as yourself,
without `sudo`, before the [first-time setup](#first-time-setup), which `sudo` runs:
under `sudo`, `warden` downloads nothing, and finds the drivers of the user who ran
`sudo`.

```sh
warden driver install firecracker
warden driver list        # firecracker: installed
```

It comes from [BuildWarden's driver
registry](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/configuration.md#driver-registries).
v0.7.0-dev.10 knows no registry, so name it in the command:

```sh
WARDEN_REGISTRIES=https://buildwarden.github.io/buildwarden-registry warden driver install firecracker
```

A `warden` later than that one also downloads the driver by itself when a build needs
it and it is not installed; the slots still need the setup first. Install it with
v0.7.0-dev.10 even if `--driver firecracker` seems to work without: versions up to it
have an old firecracker driver compiled into them, which they run when they find no
other. This documentation is not about that one, and a later `warden` has none.

The installed file is yours, and `sudo warden setup` runs it as root. Where that will
not do, install a release's by hand, owned by root, as below.

## From a release

By hand, take the driver from the
[releases](https://github.com/buildwarden/buildwarden-driver-firecracker/releases),
and its registry entry, which has its digest:

```sh
version=v1.0.0-dev.1
base=https://github.com/buildwarden/buildwarden-driver-firecracker/releases/download/$version
curl -fLO $base/warden-driver-firecracker-linux-amd64
curl -fLO $base/registry-entry-firecracker-linux-amd64.json
grep "sha256:$(sha256sum warden-driver-firecracker-linux-amd64 | cut -d' ' -f1)\"" registry-entry-firecracker-linux-amd64.json
```

The last line prints the entry's `location` when the file has the digest there,
and nothing when it has not. The digest shows that the file is the one released,
not who made it: nothing is signed. Then save the file as
`warden-driver-firecracker` beside `warden`, which looks there too when it runs
under `sudo`, whose `PATH` is not yours. A driver that `warden` installed goes
before one beside it: remove that one with `warden driver uninstall firecracker`.

```sh
sudo install -m 0755 warden-driver-firecracker-linux-amd64 \
  "$(dirname "$(command -v warden)")/warden-driver-firecracker"
warden driver list        # firecracker: this file
```

Then do the [first-time setup](#first-time-setup).

## From source

This builds the driver with `warden` beside it, both at the kit pin: the version
of `github.com/buildwarden/buildwarden` that `go.mod` requires.

Building needs Go (the version `go.mod` names), `curl`, `cpio`, `gzip`, `tar`,
`xz`, `sha256sum`, `make`, `gcc`, `flex`, `bison`, `bc`, `libelf-dev` and
`libssl-dev`, and the first time the network: `make build` downloads the guest
kernel's source and busybox once, and compiles the kernel, which takes
about eight minutes on four CPUs.

```sh
make build                       # dist/: the driver, with its guest files, and warden
dist/warden driver list          # firecracker: beside warden
```

`dist/warden` finds `dist/warden-driver-firecracker` beside itself and runs
it; in the commands below, `warden` and `"$(command -v warden)"` are then
`dist/warden`.
The driver is one file, about 65 MB, of which the guest kernel is 45: to
install it elsewhere, copy it beside another `warden` or into a directory on
`PATH`. Under `sudo` the same lookup holds, so `sudo dist/warden setup` runs the
same driver. It says that its version is `dev`; `make build VERSION=<version>`
gives it another.

## First-time setup

```sh
sudo "$(command -v warden)" setup --driver firecracker    # network slots (each boot)
sudo "$(command -v warden)" doctor --driver firecracker   # every part of the build link
warden doctor --driver firecracker
```

`sudo` gets `warden`'s path because it looks for a command on a `PATH` of its
own, which on Debian and Ubuntu has no `~/.local/bin`, where `warden`'s
`install.sh` puts it. Where the driver's guide or a message says `sudo warden`,
give the path the same way.

The slots do not survive a reboot; the [driver's guide](driver.md#setup)
shows a systemd unit that re-creates them at boot. Setup refuses, with the
fix, when the host's `FORWARD` policy is `ACCEPT`, when firewalld is running
and does not put the slots' upstream TAPs in its trusted zone, and while any
slot is in use by a build or by VMs a `--keep-vms` build left running. Run
`doctor` with `sudo` too, as above: only root checks every part of the
[build link](driver.md#the-build-link).

A build that runs in a disk image names its file with `--image`
([Images](driver.md#images)). This downloads and converts Ubuntu 24.04 once, and
prints the file to name:

```sh
warden image prepare --driver firecracker   # ubuntu:24.04
```

The first build downloads the driver's relay release into `~/.cache/warden`. For
a host with no way to it, see `relay_source` in
[The relay](driver.md#the-relay).

The relay needs a DNS server that is not on the host itself. A host whose only
resolver is local (a resolver-less systemd-resolved stub, a local dnsmasq, or
WSL's `10.255.255.254`) gets an error that says how to fix it: give the host
an off-host resolver, or name one in `[vm] dns`; see
[Upstream DNS](driver.md#upstream-dns).

WSL2 is experimental: it needs nested virtualization and a custom WSL kernel
built with `NF_TABLES_BRIDGE`, which the stock kernel leaves out, and WSL
loses the slots and its iptables state whenever its VM shuts down, so re-run
setup after each restart.

## Upgrading

A build refuses a direct-boot launcher initramfs whose link-channel stamp is
missing or stale, and `warden doctor --driver firecracker` reports it, naming
the rebuild: `make build` in this repository. A release's driver always has the
right one.

A driver from before it was one file read `firecracker-vmlinux`,
`firecracker-build-initramfs.cpio.gz`, its `.link-channel` and
`warden-io-linux-amd64` beside itself in `dist/`. Nothing reads them now, and
they can be removed; `warden image verify` then names each of the kernel and
initramfs it had recorded `missing` once.

A driver from before it ran a relay release left
`firecracker-relay-initramfs.cpio.gz` and `warden-relay-linux-amd64` in
`dist/`: nothing reads them, and they can be removed.
