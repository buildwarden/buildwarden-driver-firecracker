# The firecracker driver's build, its guest files, its checks and the driver
# contract's suite. Every program that is not the driver (warden, warden-io
# and driver-conformance) is built from buildwarden at the kit pin, the
# version go.mod requires, and never from a checkout. test and lint honour
# GOOS.

KIT := github.com/buildwarden/buildwarden
GOLANGCI_LINT ?= golangci-lint
# EXE is ".exe" when the target OS is Windows; go env GOEXE follows GOOS.
EXE := $(shell go env GOEXE)

.PHONY: build build-link assets clean-assets test-assets test lint \
	driver-conformance clean

# The driver's guest files, where it embeds them from; none is tracked.
GUESTFILES := internal/firecracker/guestfiles

# dist/warden-driver-firecracker, one file with its guest files inside, and
# from the pin dist/warden, which finds the driver beside itself, both without
# cgo. The relay is not built: the driver takes a release of it
# (docs/driver.md, "The relay"). VERSION is the driver's version, which a
# release gives (docs/releasing.md); unset, the driver says dev. -trimpath
# leaves the builder's paths out of the driver.
VERSION ?=
VERSION_FLAGS := $(if $(VERSION),-ldflags "-X \
	github.com/buildwarden/buildwarden-driver-firecracker/internal/firecracker.Version=$(VERSION)")
build: assets
	@mkdir -p dist
	CGO_ENABLED=0 go build -tags guestfiles -trimpath $(VERSION_FLAGS) \
		-o dist/warden-driver-firecracker$(EXE) ./cmd/warden-driver-firecracker
	CGO_ENABLED=0 go build -o dist/warden$(EXE) $(KIT)/cmd/warden

# The native proof of the build link (DRV-83): dist/build-link, run as
# sudo dist/build-link on linux-kvm after make build, and the
# probe it puts in each build, dist/build-link-probe.
build-link:
	@mkdir -p dist
	CGO_ENABLED=0 go build -o dist/build-link ./tools/build-link
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o dist/build-link-probe \
		./tools/build-link/probe

# The four guest files, for the x86-64 Linux guest whatever this host is: the
# guest kernel and the direct-boot launcher initramfs from this repository's
# scripts, with the launcher's link-channel stamp, and warden-io from the pin.
# Each script keeps its download cache beside itself, and the kernel's its
# objects: the first make compiles it, a later one links it again. The old
# files go first, so that none outlives a make that failed and the driver's
# build then stops on it.
assets: clean-assets
	./tools/firecracker-vm/build-kernel.sh
	./tools/firecracker-vm/build-initramfs.sh
	cp $(addprefix tools/firecracker-vm/output/,vmlinux initramfs.cpio.gz link-channel) \
		$(GUESTFILES)/
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" \
		-o $(GUESTFILES)/warden-io $(KIT)/cmd/warden-io

clean-assets:
	rm -f $(addprefix $(GUESTFILES)/,warden-io vmlinux initramfs.cpio.gz link-channel)

# What the driver embeds, checked in a test build that embeds it, after make
# assets or make build. make test needs no guest file.
test-assets:
	go test -tags guestfiles ./$(GUESTFILES)

test:
	go test ./...

lint:
	@test -z "$$(gofmt -l cmd internal tools)" || \
		{ echo "gofmt: not formatted:"; gofmt -l cmd internal tools; exit 1; }
	go vet ./...
	$(GOLANGCI_LINT) run

# The driver contract's conformance suite at the pin, both tiers, against the
# driver binary DRIVER. The lifecycle tier runs real builds, so it needs a
# host the driver runs on (linux-kvm, after make build);
# DRIVER_CONFORMANCE_FLAGS are driver-conformance's flags for that host
# (--tier, --base-image, --skip, --case-deadline, ...). --tier static runs
# the static tier alone, which needs no such host.
DRIVER ?= dist/warden-driver-firecracker$(EXE)
driver-conformance:
	go tool driver-conformance --driver $(DRIVER) $(DRIVER_CONFORMANCE_FLAGS)

clean: clean-assets
	rm -rf dist
