# buildwarden-driver-firecracker

The BuildWarden firecracker driver: one driver, as its own binary that speaks the driver contract (seam 9), built on the kit.

This repository is one component of BuildWarden's componentization program,
which splits the project into components that meet only at written seams. The
umbrella design says where the program ends, which component holds what, and
the order of the phases:

- [Componentization](https://github.com/buildwarden/buildwarden/blob/main/docs/design/componentization.md)
- [Program north star](https://github.com/buildwarden/buildwarden/blob/main/docs/design/program-north-star.md)
- The seam specifications and their conformance suites:
  [`buildwarden/buildwarden-specs`](https://github.com/buildwarden/buildwarden-specs)

## What it holds

- `cmd/warden-driver-firecracker`: the driver, a binary `warden` runs
  through the driver contract, built on the kit;
- `internal/firecracker`: its code, with its tests, and in `guestfiles` the
  files it embeds for its build VMs;
- `tools/firecracker-vm`: the scripts that build its guest kernel and its
  direct-boot initramfs, and the source of what they hold, which each release
  offers;
- `docs/`: the [driver's guide](docs/driver.md), its
  [installation](docs/installation.md) and [how it is released](docs/releasing.md).

`go.mod` requires `github.com/buildwarden/buildwarden` at a release, the kit
pin. `warden`, `warden-io` and the contract's conformance suite are built
from that pin too, never from a checkout. The relay is a release of
[`buildwarden/buildwarden-relay`](https://github.com/buildwarden/buildwarden-relay),
which the driver downloads ([The relay](docs/driver.md#the-relay)).

## Installing

`warden driver install firecracker`, then the slots' setup; `warden` v0.7.0-dev.10
must also be told the registry:
[Installation](docs/installation.md#install-the-driver). Each
[release](https://github.com/buildwarden/buildwarden-driver-firecracker/releases)
has the driver as one file.

## Building

On an x86_64 Linux host with KVM and Go:

```sh
make build    # dist/: warden-driver-firecracker, one file with its guest files, and warden
make test
make lint
make driver-conformance DRIVER_CONFORMANCE_FLAGS="--tier static"
```

`dist/warden` then runs `dist/warden-driver-firecracker` for `--driver
firecracker`; see [Installation](docs/installation.md).

Work lands on the program trunk, `program/componentization`, by merged pull
requests only, and reaches `main` in the program's landing merge.

## License

Apache License 2.0; see [LICENSE](LICENSE). A built driver also holds a Linux
kernel and Alpine's BusyBox, under the GNU General Public License, version 2:
[their source](tools/firecracker-vm/source-offer.txt).
