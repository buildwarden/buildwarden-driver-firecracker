# The Firecracker driver

`--driver firecracker` (x86_64 Linux with KVM)

The Firecracker driver runs each build in a Firecracker microVM, for Linux
hosts running many builds at once. It uses the QEMU driver's two-VM
topology: a relay VM, the minimal Linux VM of a [relay release](#the-relay),
and a Linux build VM whose only network interface is on a per-slot host
bridge whose only other port is the relay. Each VM is one `firecracker`
process with no API socket, no vsock, no MMDS and stdin `/dev/null`. Its
isolation is *by configuration*: the slot a build takes is made by `sudo
warden setup` and reused, so every build checks its slot before its VMs boot,
and `sudo warden doctor` checks every part ([The build link](#the-build-link)).

The driver is the program `warden-driver-firecracker`, which `warden` runs
through the driver contract. `warden` finds it on `PATH`, else in the folder
where `warden driver install` puts drivers, else beside itself; `warden driver
list` shows which file runs
([Where a driver comes from](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/drivers.md#where-a-driver-comes-from)).
[Installation](installation.md) has how `warden` installs it, and how to take it
from a release or build it yourself. It is one file: what it puts into a build VM is embedded in
it when it is built ([Guest files](#guest-files)), so it can be copied anywhere
by itself.

## Requirements

- An x86_64 Linux host with `/dev/kvm`, and your user in the `kvm` group
- Firecracker v1.17.0 or later on `PATH`
- `nft`, `iptables` and `ip6tables` (legacy or nft), and `ip` (iproute2)
- For disk-image builds: `qemu-img` (`qemu-utils`) and `genisoimage` or
  `mkisofs`
- An upstream DNS server that is not on the host itself (see below)
- `warden` v0.7.0-dev.10 or later: an older one refuses the driver, whose
  `describe` leaves out a capability it requires. `make build` builds one at the
  kit pin
- Memory for both VMs of each build that runs at once: by default 4096 MiB
  for the build VM and 512 MiB for [the relay's](#the-relay), which was 256
  before the driver ran a relay release. With 16 slots busy the relays alone
  can use up to 8 GiB

arm64 hosts are not supported yet.

## Guest files

Every build VM boots a pinned guest kernel (Linux 6.1 LTS with every feature
built in), a direct-boot build a small initramfs too, and each runs
`warden-io`. Let `warden` [install the driver](installation.md#install-the-driver),
or build it, on an x86_64 Linux host, in this repository:

```sh
make build
```

`make build` makes the driver's four guest files and embeds them in
`dist/warden-driver-firecracker`:

- the kernel (`tools/firecracker-vm/build-kernel.sh`), compiled from kernel.org's
  source. The first build takes minutes; a later one in the same tree only
  links it again;
- the direct-boot initramfs, which holds only the launcher, and its
  link-channel stamp (`tools/firecracker-vm/build-initramfs.sh`);
- `warden-io`, from the kit pin.

`make assets` makes the four files alone. The driver takes them from itself and
looks nowhere else: not beside itself, in a cache or in a source tree. One
built without them, by a plain `go build`, refuses every build, and `doctor`
fails on it:

```
[warden] ERROR: this warden-driver-firecracker was built without its guest files
  To fix: build it with 'make build' in buildwarden-driver-firecracker, which embeds them
```

There is nothing to build for the relay: the driver takes
[a release of it](#the-relay).

A build boots copies of these files that the driver writes into the build's
work directory, which go with it. So `warden inspect --verify-disks` shows the
kernel, and a direct-boot build's initramfs, as `[missing]` after the build,
unless it ran with `--keep-vms`. That is no failure: the ledger holds their
digests, and `warden image verify` does not list them.

## The relay

The relay VM is the `linux-vm/v1` entry of a
[buildwarden-relay](https://github.com/buildwarden/buildwarden-relay) release,
for x86_64: a kernel and an initramfs whose one service is the relay, which
Firecracker boots unchanged. The driver runs one release unless you name
another, `v1.0.0-dev.2`, which it downloads once into `~/.cache/warden` and
says so:

```
[warden] Downloading relay 1.0.0-dev.2 from https://github.com/buildwarden/buildwarden-relay/releases/download/v1.0.0-dev.2/
```

These keys, in `[driver.firecracker]` for this driver alone or in `[driver]`
for every driver that reads them, choose the relay and the size of its VM
([Configuration](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/configuration.md)
has what each accepts):

| Key | Default | Accepts |
|---|---|---|
| `relay_source` | The release above | An `https` URL or a path of a release |
| `relay_shapes` | `["linux-vm/v1"]` | `linux-vm/v1`, the one entry this driver runs |
| `relay_verify` | `none` | `none`, `manifest`, or `sha256:<hex>` of the release's manifest |
| `relay_memory_mb` | What the release states: 512 in the one above | From that figure to the host's memory |
| `relay_cpus` | 4, or half the host's CPUs, rounded up, whichever is lower | 1 to 32, Firecracker's own most |

```toml
[driver.firecracker]
relay_source = "/srv/relay/v1.0.0-dev.2"
relay_verify = "manifest"
relay_memory_mb = 1024
relay_cpus = 2
```

A source that cannot be read, a check that fails and a size out of its range
are each an error before any VM starts: no other source is tried, and no size
is raised or lowered to fit. `relay_cpus` may be more than the host has.
`warden doctor --driver firecracker` checks the keys without downloading, so
what depends on the release, `relay_memory_mb`'s least value among it, is
checked by the build. To use a release with no network, download its files
into a directory and name it as `relay_source`.

A release of BuildWarden's relay older than `v1.0.0-dev.1` is refused before any
VM starts: its manifest names a mode, `host`, that a relay's release no longer
has. Name a later release.

The files are copied into the build's work directory before they are checked,
and Firecracker boots the copies.

**`relay.log`**, in the build's output directory, is the relay VM's console:
its kernel's lines, the relay's own, and what its Firecracker wrote. `-v` shows
it as it comes. The build's claim token, which the kernel prints with its
command line, is written as `<claim token>`. Firecracker itself writes the
console to `relay.console` in the build's work directory, a file only your
user can read, with the token in it, and removed with that directory.

A relay VM that stops before it is claimed ends the build at once, with the
last lines of its console:

```
[warden] ERROR: the relay exited before it was claimed: the relay VM stopped (it ended by itself): <the console's last lines>; its console is in <output>/relay.log
```

`(firecracker exit status 1)` in place of `(it ended by itself)` is a
Firecracker that refused to start or failed; its own message is among the
lines. A relay image that stops before it knows how to end its machine halts
instead: its Firecracker stays up, and the build ends when the wait for the
claim does.

## Setup

Builds run unprivileged. A root setup step, once per boot, creates the
network slots they take:

```sh
sudo warden setup --driver firecracker            # 16 slots
sudo warden setup --driver firecracker --slots 64 # up to 256
```

`--slots N` leaves exactly N slots: setup deletes the interfaces of any slot
numbered N or up that it finds, so a smaller count shrinks the host's slots,
and prints how many it removed. A slot it left would keep its interfaces
without its rules, and builds would still take it.

Each slot `i` is a bridge `wfc<i>b` with no address joining two TAPs (the
relay's build NIC `wfc<i>r` and the build VM's `wfc<i>g`), plus the relay's
upstream TAP `wfc<i>u` on a /30 in `100.64.88.0/22`. The TAPs belong to the
user who ran sudo. Setup also loads the `warden_fc` bridge table and the
`WARDEN-FC` iptables chains that isolate the slots ([Slot
rules](#slot-rules)), and sets `net.ipv4.ip_forward=1` last.

Setup makes each slot exactly as [the build link's parts](#the-parts) state,
whatever it finds: it makes what is missing, takes a port that is not the
slot's off the bridge, takes the upstream TAP off any bridge, flushes the
addresses of the bridge and its two TAPs, gives the upstream TAP its address
alone, and makes again a bridge that is not one and a TAP another user owns.
An upstream TAP that already has exactly its address keeps it, and warden's
own table and chains are reloaded; no other rule is touched, and every slot
interface is set up. So `sudo warden setup --driver firecracker` is the fix
for every refusal of a build's slot but firewalld's and a held TAP's.

Because the reload briefly removes the slots' rules, setup refuses while any
slot is in use: a VM has one of its TAPs open (a running build, VMs left by
`--keep-vms`, or ones a killed warden left behind), or a build holds the
slot. Wait for the builds to finish, or stop leftover VMs with `warden clean
--driver firecracker` run as the build user, then re-run setup. While setup
runs it holds every slot's lock, so a build starting then finds them all in
use. It creates any lock file a build has not made yet, as the build user, in
`~/.cache/buildwarden/locks`. It uses `XDG_CACHE_HOME` instead only when sudo
keeps it along with your `HOME`; if your builds keep their cache elsewhere
and sudo drops it, setup holds the wrong locks, so start no build while it
runs.

Setup refuses, printing the fix, when the host's firewall would make it
unsafe or ineffective:

- the filter `FORWARD` policy is `ACCEPT` (enabling forwarding would route
  between your other interfaces): `iptables -P FORWARD DROP && ip6tables -P
  FORWARD DROP`, kept across reboots;
- firewalld is running and does not put a slot's upstream TAP in its
  `trusted` zone (setup asks firewalld the zone of each `wfc<i>u` it makes):
  put them there one by one, since no firewalld wildcard matches them, then
  re-run setup, since the reload can remove the slot rules:

  ```sh
  for i in $(seq 0 15); do
    firewall-cmd --permanent --zone=trusted --add-interface=wfc${i}u
  done && firewall-cmd --reload
  sudo warden setup --driver firecracker
  ```
- an nftables forward chain drops by default: setup prints the `nft insert
  rule` lines that let `wfc*u` traffic through.

The slots are runtime state and vanish at reboot. Run setup at boot with a
systemd unit (`builder` is the user builds run as, whose installed driver
`SUDO_USER` has `warden` find; one beside `/usr/local/bin/warden` does as well):

```ini
# /etc/systemd/system/warden-firecracker.service
[Unit]
Description=BuildWarden Firecracker network slots
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
Environment=SUDO_USER=builder
ExecStart=/usr/local/bin/warden setup --driver firecracker --slots 16

[Install]
WantedBy=multi-user.target
```

To remove some of the slots, re-run setup with the count to keep. To remove
them all, delete the interfaces (`ip link del wfc<i>b`, and the same for each
TAP), `nft delete table bridge warden_fc`, and remove the `WARDEN-FC-*` chains
and the jumps into them. warden has no command for it.

`warden doctor --driver firecracker` checks all of the above, with one line
for each part of the build link over every slot you own:

```
ok    build link: slot interfaces
ok    build link: slot sysctls
ok    build link: slot addresses
ok    build link: firewalld
ok    build link: slot rules
ok    host firewall posture
```

A `FAIL` line names the first unsound slot, what is wrong, how many more
slots are unsound, and the fix. Run it with sudo to check every part: without
root, `slot rules` and the host firewall posture are `skip` (only root reads
them), and so is `firewalld` when firewalld does not let your user read its
zones (any other failure of `firewall-cmd` is a `FAIL`). Under sudo the
other checks are of the user who ran sudo (their slots, kvm group and
leftover VMMs), and the reflink probe is skipped: run doctor without sudo for
it.

## The build link

Only the build's own relay answers the build, and nothing another build
wrote is visible in it (the driver contract's build-link guarantee). Both
ways a build boots, a disk image and direct boot, keep it **by
configuration**, one class for both: the build VM's only NIC is a TAP on a
slot that `sudo warden setup` makes, that outlives builds and is reused by
later ones, and whose upstream TAP holds an address of the host. No setting
(`[vm] build_link`, `[vm] dns`, `--slots`) changes that.

What the build could reach, and what keeps it from it:

- **The host**: every address of its interfaces, and the slots' host
  addresses on the upstream TAPs. The bridge table drops every frame from a
  build segment bound for the host, and `WARDEN-FC-IN` drops what reaches the
  host from a slot but the replies to the owner's claim of its relay.
- **Another build**: its slot's bridge, TAPs and relay. A frame crosses a
  bridge only between its own two ports, the relay's upstream TAP routes only
  out of the uplink, and a slot's conntrack zone is its own. The guest
  disk, its seed, the copies of the guest kernel and the direct-boot initramfs,
  and the relay's files are made for each build and gone at its teardown; a build kept with `--keep-vms` holds its slot until
  `warden clean`.
- **The build's paths**: the one NIC; no vsock, MMDS, API socket or shared
  directory; the console is output the driver only reads.

**What a build reaches through its relay** is what the host's uplink reaches,
less these, for each of which the relay answers `502`; every attempt is in the
ledger:

- **Private networks and the metadata address.** The relay refuses loopback,
  private and link-local addresses and the cloud metadata addresses, so a
  build does not reach the LAN or `169.254.169.254`.
  [`[vm] upstream_allow`](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/configuration.md#private-addresses-a-build-may-reach-vm-upstream_allow)
  lets builds reach the ones it lists.
- **The host and the other slots.** The slot rules drop what a relay sends to
  any address of the host, a public one included, and to another slot.
  `upstream_allow` does not change that: listing an address of the host opens
  nothing, since the slot rules are setup's and no build changes them. Run a
  service that builds need on another machine.
- **IPv6**, which the relay VM has none of.

### The parts

The guide, the errors and `doctor` name the parts alike. Slot `<i>` is
`wfc<i>b`, `wfc<i>r`, `wfc<i>g` and `wfc<i>u`:

| Part | Sound when | The per-build check |
|---|---|---|
| `slot interfaces` | `wfc<i>b` is a bridge whose ports are exactly `wfc<i>r` and `wfc<i>g`; `wfc<i>u` is no bridge's port; the three TAPs belong to the build's user, and when the build starts each is up and none is held by a process | checks it |
| `slot sysctls` | the slot's sysctls and `net.ipv4.ip_forward` are as setup sets them | checks it; a probe checks `ip_forward` |
| `slot addresses` | `wfc<i>b`, `wfc<i>r` and `wfc<i>g` have no address; `wfc<i>u` has exactly the slot's host address `/30`; none has an IPv6 address | checks it |
| `firewalld` | firewalld is not running, or it puts `wfc<i>u` in its `trusted` zone | checks it when firewalld lets the build's user read its zones; refuses the build when `firewall-cmd` fails otherwise, naming the failure |
| `slot rules` | the bridge table and the `WARDEN-FC` chains hold exactly the rules setup makes for the slots present, in setup's order, and each jump is the first rule of its hook | cannot see it: only root reads them |

Every build checks the slot it takes, after it has taken it and before
anything is staged or either VM boots. The first unsound part refuses the
build, which exits 1 with nothing started and the slot released:

```
[warden] ERROR: build link: slot addresses: slot 3: wfc3b has address 10.9.9.1/24
  To fix: sudo warden setup --driver firecracker (re-run it after a reboot)
```

A TAP held by another process gets the fix to stop it (`warden clean
--driver firecracker` stops VMMs a build left), an untrusted upstream TAP
the firewalld loop of [Setup](#setup), and a `firewall-cmd` that fails to
tell a TAP's zone the fix to make it answer. A TAP that is down refuses the
build too: the kernel then hides whether a process holds it.

What a build cannot see, `doctor` checks with root: run `sudo warden doctor
--driver firecracker` after setup, and after any change to the host's
firewall, since a firewall reload or flush (`firewall-cmd --reload`, `nft
flush ruleset`, `iptables -F`) can remove the slot rules without any build
noticing. Nothing records that it ran; keeping it run is the host owner's.

### Slot rules

| Interface | Role | Address |
|---|---|---|
| `wfc<i>b` | Bridge joining the two TAPs below; IPv6 off, `rp_filter=1`, `arp_ignore=8` | none |
| `wfc<i>r` | Relay VM's build NIC (eth0, the build link's relay address inside) | none |
| `wfc<i>g` | Build VM's only NIC (eth0, the build link's guest address inside) | none |
| `wfc<i>u` | Relay VM's upstream NIC (eth1); IPv6 off, `rp_filter=1` | host `100.64.88.0 + 4i + 1`/30, relay `+ 2` |

Every slot reuses the build link's two addresses (default `100.127.255.253`
and `100.127.255.254`): each bridge is its own segment with no host route.

- `nft` bridge table `warden_fc`: its input hook drops every frame arriving
  on a `wfc*` port, so nothing from a build segment reaches the host stack;
  its forward hook passes frames only between a slot's own `wfc<i>r` and
  `wfc<i>g`.
- `WARDEN-FC-IN` (first in INPUT): drop `wfc<i>b`; from `wfc<i>u` accept only
  ESTABLISHED from the slot's relay address; drop the rest of `wfc+`.
- `WARDEN-FC-FWD` (first in FORWARD): from `wfc<i>u` with the relay's
  address to the uplink accept, and its replies (ESTABLISHED, RELATED for
  ICMP errors) back; TCP MSS clamped both ways to the uplink's MTU; anything
  else from `wfc<i>u` dropped (anti-spoof: un-NATed build traffic never
  leaves even if the relay's own rules are missing); within one bridge
  accept; every other `wfc+` forward dropped.
- `WARDEN-FC-OUT` (first in OUTPUT): to the relays accept ESTABLISHED and
  ICMP RELATED, NEW `tcp/8301` only from the slot owner's uid, and drop the
  rest, so no other local user reaches a relay's `:80`, `:443`, `:53` or
  `:8300`, and the owner reaches only the claim port.
- `WARDEN-FC6`: ip6tables drops all INPUT, FORWARD and OUTPUT on `wfc+`.
- `WARDEN-FC-RAW` (raw PREROUTING): conntrack zone `i+1` per bridge, so
  identical flows in two slots never share conntrack entries when
  `br_netfilter` is loaded.
- `WARDEN-FC-NAT`: MASQUERADE from `100.64.88.0/22` out of the uplink.

Inside the relay VM the relay image's own firewall applies. A drop in
`WARDEN-FC` or `warden_fc` is final whatever another table accepts, which is
why a firewalld that trusts the upstream TAPs opens nothing; an accept there
cannot override another table's drop, which is why setup refuses an ACCEPT
FORWARD policy and an nftables forward chain that drops.

### Natively validated

Validated natively, with both ways a build boots: x86_64 Ubuntu 24.04 with
iptables over nftables; and on that host with firewalld running (its
nftables backend), setup's and the per-build check's firewalld refusal, its
fix, and a build after it. Not natively validated: iptables-legacy,
firewalld's iptables backend, other distributions, and WSL2.

The proof is this repository's own program: `make build-link`, then `sudo
dist/build-link` on a host with at least two slots and none in use. It runs
builds and `warden doctor` as the user who ran sudo, breaks each part for
real as root one at a time and restores it, and ends by re-running setup and
`sudo warden doctor`, which must find the host sound. One more build, with
`[vm] upstream_allow` listing the metadata address and the host's private
addresses, shows the relay carry the first and the host stay closed. It prints one line per
case and one for the end, with the evidence under
`dist/build-link-evidence/<UTC time>/` (`-out` sets it).

## Upstream DNS

The relay resolves names for the build through `[vm] dns` when it is set
(used exclusively; see
[Configuration](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/configuration.md#the-relays-resolvers-vm-dns)), and
otherwise through the host's resolvers: those in `/etc/resolv.conf`, or
systemd-resolved's upstream list when its `127.0.0.53` stub fronts them. They
reach the relay in its claim, not on its kernel command line. A loopback or
link-local resolver, or one on the host's own address (a local dnsmasq,
unbound or libvirt) is left out, since the slot
rules do not let the relay open connections to the host. So is one inside
the build link (`[vm] build_link`, default `100.127.255.252/30`), the relay's
link to the build VM: the relay would send its queries to the build VM. The
default is a range no VPC or LAN resolver uses, so an AWS VPC's own
resolver is used as is. With none left the build stops before booting and
says how to fix it: a resolver outside the link, `[vm] dns`, or another `[vm]
build_link`. Under WSL, whose only
resolver is its DNS-tunnelling address `10.255.255.254`, set
`generateResolvConf=false` under `[network]` in `/etc/wsl.conf` and list the
Windows host's DNS servers in `/etc/resolv.conf`.

## Images

A build runs a script, and boots one of two ways:

- **Disk image.** With `--image <file>` (qcow2 or raw), or `WARDEN_IMAGE` or
  `image` in `warden.toml` where the script is named the same way, the
  image is converted to raw once into `~/.cache/warden/firecracker/images`
  and copied per build into `~/.cache/warden/firecracker/work/<id>` with
  `cp --reflink=auto` (instant on btrfs or XFS, a full copy elsewhere).
  warden delivers `warden-io` on a cloud-init `CIDATA` seed on a read-only
  drive; the image's own kernel is not used. An image with a backing file or
  an external data file is refused.
- **Direct boot.** With no image named, the build VM boots a small
  initramfs that holds only a launcher, with `warden-io` appended per build.

A build never names an image by a catalog name. `warden image prepare` takes one
(`ubuntu:24.04`, `debian:bookworm`, `alpine:3.21`), or a file, downloads and
converts it, and prints the file to give as `--image`, which a build then copies
with no further conversion:

```sh
warden image prepare --driver firecracker              # ubuntu:24.04
warden image prepare --driver firecracker ./custom.qcow2
warden image list --driver firecracker                 # the files prepared
```

A Dockerfile builds only in a container (`--guest container:linux`), so its
`FROM` names no image here. A project that built one in this driver prepares the
image and puts its steps in a script.

## Examples

Run a script with no image, as a direct boot, its context `./src`:

```sh
warden build --driver firecracker --script build.sh ./src
warden build --driver firecracker --script build.sh --cpus 8 --memory 8192 ./src
```

Run it in Ubuntu:

```sh
warden image prepare --driver firecracker ubuntu:24.04   # prints the file
warden build --driver firecracker --script build.sh --image <that file> ./src
```

Name them once, in `warden.toml`, for `warden build --driver firecracker`:

```toml
[build.driver.firecracker]
script = "build.sh"
image = "/home/ana/.cache/warden/firecracker/images/ubuntu_24_04-1a2b3c4d5e6f.raw"
```

`--keep-vms` stops neither VM and leaves the slot held. The relay VM goes on
running. The build VM does not outlast its script: it resets when the script
ends, which ends the VM, so after a finished build only its files are left,
though the line `--keep-vms` prints still gives both pids. `warden clean
--driver firecracker` stops what still runs and removes the files. The driver
ends all the same, and `relay.log` with it: what the relay VM's console says
after that is in `relay.console` alone, in the work directory the line names.

`warden clean` also kills any VMM left by a warden that was killed, and
removes stale work dirs; the next build on a slot kills such leftovers too.

`warden clean --driver firecracker` first reaps each build whose warden is
gone, from the state file the driver saved for it: the build's driver
process, when the process of the recorded ID still has the recorded start
time and executable; the VMMs on the build's slot, when no build holds it;
and the build's work directories, once its lock is free. A process killed
counts as gone only once it has exited whole, its files closed: a VMM whose
executable can no longer be read while it frees its guest's memory still
holds its slot's TAPs, so clean, and the next build on the slot, kill it
and wait for it, 10 s at most. It prints a line for each and counts them in
its total. Something it cannot look at, kill or
remove fails the clean with the fix, and that build's files are kept.

It then kills what is recorded on every slot no build holds, by the same
rule. When it cannot look at a recorded VMM or at the record, or cannot kill a
VMM, it keeps that slot's record, does the rest of its cleaning, and exits 1
with an error that names the slot and how to free it. `--cache` then leaves
the cache in place: run the clean again once the slot is free.

Each slot has a file that records the VMMs a build started on it,
`~/.cache/buildwarden/locks/firecracker-slot-<n>.pids`. When the next build on
the slot or a clean removes an entry whose VMM it finds gone, it prints a line
with the pid, what was recorded and what it found: `dropping the record of pid
4242 (recorded: ...; found: ...)`. After `--keep-vms` that is usual for the
build VM, which ends by itself. For a VM that still runs it is a fault to
report, with that line, and you stop the VM yourself with `kill`.

A VMM, or a file, that the driver cannot look at is not taken as gone: the
file is kept, builds use the other slots, the build and `doctor` say so, and
`warden clean` fails. To free the slot, stop the firecracker it left, if one runs
(`pgrep -a firecracker` lists them), then remove the file.
