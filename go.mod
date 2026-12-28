module github.com/buildwarden/buildwarden-driver-firecracker

go 1.26.3

require (
	github.com/buildwarden/buildwarden v0.7.0-dev.9.0.20261227214035-b75450546d52
	golang.org/x/sys v0.47.0
)

require (
	github.com/BurntSushi/toml v1.6.0 // indirect
	github.com/Microsoft/go-winio v0.6.2 // indirect
	github.com/fatih/color v1.19.0 // indirect
	github.com/fxamacker/cbor/v2 v2.9.3 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/klauspost/compress v1.20.2 // indirect
	github.com/mattn/go-colorable v0.1.15 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.2 // indirect
	github.com/spf13/cobra v1.10.2 // indirect
	github.com/spf13/pflag v1.0.10 // indirect
	github.com/x448/float16 v0.8.4 // indirect
	golang.org/x/crypto v0.56.0 // indirect
	golang.org/x/mod v0.38.0 // indirect
	golang.org/x/net v0.58.0 // indirect
	golang.org/x/text v0.41.0 // indirect
)

tool (
	github.com/buildwarden/buildwarden/cmd/driver-release
	github.com/buildwarden/buildwarden/cmd/warden
	github.com/buildwarden/buildwarden/cmd/warden-io
	github.com/buildwarden/buildwarden/conformance/driver/cmd/driver-conformance
)
