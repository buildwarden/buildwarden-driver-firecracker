# The firecracker driver's build, its boot assets, its checks and the driver
# contract's suite. Every program that is not the driver (warden, warden-io
# and driver-conformance) is built from buildwarden at the kit pin, the
# version go.mod requires, and never from a checkout. test and lint honour
# GOOS.

KIT := github.com/buildwarden/buildwarden
GOLANGCI_LINT ?= golangci-lint
# EXE is ".exe" when the target OS is Windows; go env GOEXE follows GOOS.
EXE := $(shell go env GOEXE)

.PHONY: build build-link assets test lint driver-conformance clean

# dist/warden-driver-firecracker and, from the pin, dist/warden and the
# warden-io a build stages, all without cgo. The relay is not built: the
# driver takes a release of it (docs/driver.md, "The relay"). dist/warden
# finds the driver beside itself, and the driver its guest binary beside
# itself. It sets no version: the driver says dev.
build:
	@mkdir -p dist
	CGO_ENABLED=0 go build -o dist/warden-driver-firecracker$(EXE) \
		./cmd/warden-driver-firecracker
	CGO_ENABLED=0 go build -o dist/warden$(EXE) $(KIT)/cmd/warden
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o dist/warden-io-linux-amd64 \
		$(KIT)/cmd/warden-io

# The native proof of the build link (DRV-83): dist/build-link, run as
# sudo dist/build-link on linux-kvm after make build and make assets, and the
# probe it puts in each build, dist/build-link-probe.
build-link:
	@mkdir -p dist
	CGO_ENABLED=0 go build -o dist/build-link ./tools/build-link
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o dist/build-link-probe \
		./tools/build-link/probe

# The build VM's boot assets, beside the driver in dist/ under the names it
# looks for: the guest kernel and the direct-boot launcher initramfs from this
# repository's scripts, with the launcher's link-channel stamp. Each script
# keeps its download cache beside itself.
assets:
	./tools/firecracker-vm/build-kernel.sh
	./tools/firecracker-vm/build-initramfs.sh
	@mkdir -p dist
	cp tools/firecracker-vm/output/vmlinux dist/firecracker-vmlinux
	cp tools/firecracker-vm/output/initramfs.cpio.gz dist/firecracker-build-initramfs.cpio.gz
	cp tools/firecracker-vm/output/link-channel \
		dist/firecracker-build-initramfs.cpio.gz.link-channel

test:
	go test ./...

lint:
	@test -z "$$(gofmt -l cmd internal tools)" || \
		{ echo "gofmt: not formatted:"; gofmt -l cmd internal tools; exit 1; }
	go vet ./...
	$(GOLANGCI_LINT) run

# The driver contract's conformance suite at the pin, both tiers, against the
# driver binary DRIVER. The lifecycle tier runs real builds, so it needs a
# host the driver runs on (linux-kvm, after make build and make assets);
# DRIVER_CONFORMANCE_FLAGS are driver-conformance's flags for that host
# (--tier, --base-image, --skip, --case-deadline, ...). --tier static runs
# the static tier alone, which needs no such host.
DRIVER ?= dist/warden-driver-firecracker$(EXE)
driver-conformance:
	go tool driver-conformance --driver $(DRIVER) $(DRIVER_CONFORMANCE_FLAGS)

clean:
	rm -rf dist
