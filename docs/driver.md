# The Firecracker driver

`--driver firecracker` (x86_64 Linux with KVM)

The Firecracker driver runs each build in a Firecracker microVM, for Linux
hosts running many builds at once. It uses the QEMU driver's two-VM
topology: an Alpine relay VM, booted from the same relay initramfs and init,
and a Linux build VM whose only network interface is on a per-slot host
bridge whose only other port is the relay. Each VM is one `firecracker`
process with no API socket, no vsock, no MMDS and stdin `/dev/null`. Its
isolation is *by configuration*: the slot a build takes is made by `sudo
warden setup` and reused, so every build checks its slot before its VMs boot,
and `sudo warden doctor` checks every part ([The build link](#the-build-link)).

The driver is the program `warden-driver-firecracker`, which `warden` runs
through the driver contract. `warden` finds it on `PATH`, else beside
itself, and then runs it in place of the copy linked into `warden`, which is
frozen; `warden driver list` shows which runs
([Where a driver comes from](https://github.com/buildwarden/buildwarden/blob/main/docs/book/src/guide/drivers.md#where-a-driver-comes-from)).
[Installation](installation.md) builds it with `warden` beside it.

## Requirements

- An x86_64 Linux host with `/dev/kvm`, and your user in the `kvm` group
- Firecracker v1.17.0 or later on `PATH`
- `nft`, `iptables` and `ip6tables` (legacy or nft), and `ip` (iproute2)
- For disk-image builds: `qemu-img` (`qemu-utils`) and `genisoimage` or
  `mkisofs`
- An upstream DNS server that is not on the host itself (see below)

arm64 hosts are not supported yet.

## Boot assets

Both VMs boot one pinned guest kernel (Linux 6.1 LTS with every feature
built in), and the driver needs two initramfs images. Build them once, in
this repository:

```sh
make assets
```

It builds the kernel (`tools/firecracker-vm/build-kernel.sh`), the relay's
x86_64 base initramfs from buildwarden's `tools/relay-vm` at the kit pin
(the version `go.mod` requires), and the direct-boot initramfs
(`tools/firecracker-vm/build-initramfs.sh`), and puts them in `dist/` beside
`warden-driver-firecracker`: `firecracker-vmlinux`,
`firecracker-relay-initramfs.cpio.gz` and
`firecracker-build-initramfs.cpio.gz`, with the launcher's link-channel
stamp as `firecracker-build-initramfs.cpio.gz.link-channel`. The driver
finds them beside its own executable; keep the four files with it when you
move it. The guest binaries it stages, `warden-relay-linux-amd64` and
`warden-io-linux-amd64`, are found the same way; `make build` writes them.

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
systemd unit (`builder` is the user builds run as, and
`warden-driver-firecracker` is installed beside `/usr/local/bin/warden`):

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
  disk, its seed and both initramfs images are made for each build and gone
  at its teardown; a build kept with `--keep-vms` holds its slot until
  `warden clean`.
- **The build's paths**: the one NIC; no vsock, MMDS, API socket or shared
  directory; the console is output the driver only reads.

The relay's upstream reaches what the host's uplink reaches, but not the host
or the other slots, and the relay records what it fetches for the build.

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

Inside the relay VM the same iptables rules as QEMU's apply. A drop in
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
`sudo warden doctor`, which must find the host sound. It prints one line per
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

A build boots one of two ways:

- **Disk image.** With a `FROM` the qemu catalog resolves (`ubuntu:24.04`,
  `debian:bookworm`, `alpine:3.21`) or `--image <path>` (qcow2 or raw), the
  image is converted to raw once into `~/.cache/warden/firecracker/images`
  and copied per build into `~/.cache/warden/firecracker/work/<id>` with
  `cp --reflink=auto` (instant on btrfs or XFS, a full copy elsewhere).
  warden delivers `warden-io` on a cloud-init `CIDATA` seed on a read-only
  drive; the image's own kernel is not used. An image with a backing file or
  an external data file is refused.
- **Direct boot.** With no resolvable image, the build VM boots a small
  initramfs that holds only a launcher, with `warden-io` appended per build.

Prepare an image ahead of the first build:

```sh
warden image prepare --driver firecracker              # ubuntu:24.04
warden image prepare --driver firecracker ./custom.qcow2
```

## Examples

```sh
warden build --driver firecracker .                        # Dockerfile FROM ubuntu:24.04
warden build --driver firecracker --script build.sh ./src  # direct boot
warden build --driver firecracker --cpus 8 --memory 8192 .
```

`--keep-vms` leaves both VMs running and the slot held, and prints their
pids; `warden clean --driver firecracker` stops them. It also kills any VMM
left by a warden that was killed, and removes stale work dirs; the next
build on a slot kills such leftovers too.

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
