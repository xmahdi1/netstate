# NetState

NetState is a Go project for managing networks as code. The goal is to describe desired network state once and use platform drivers to manage physical, virtual, and cloud environments.

NetState is in early development. The CLI can create, validate, and compile local YAML and JSON workspaces. The Linux/FRRouting and Nokia SR Linux drivers render selected IPv4 interface and static route settings for isolated reference labs. [Linux/FRRouting coverage](docs/compatibility/linux-frr-render.md) · [SR Linux coverage](docs/compatibility/srlinux-render.md)

Discovery, configuration planning, deployment, rollback, and the REST API are planned. The CLI and unit tests run without a device or cloud account.

## Build and run

Install the Go release listed in [`go.mod`](go.mod). Go may download pinned dependencies on the first build.

~~~sh
go build ./...
go run ./cmd/netstate --help
go run ./cmd/netstate --version
~~~

Try the offline commands with a starter workspace.

~~~sh
go run ./cmd/netstate init example
go run ./cmd/netstate validate -f example/netstate.yaml
go run ./cmd/netstate compile -f example/netstate.yaml --out example/artifacts
go run ./cmd/netstate schema
~~~

`netstate version` also prints the build version. Exit status 0 means success. Status 1 means an internal or file operation failed, or the command was canceled. Status 2 means invalid input, invalid arguments, or an unavailable command or rendering capability. Status 3 means the output path already exists.

See the [intent documentation](docs/intent.md) for workspace files and command output.

Run `make check` for formatting, vet, unit tests, the race detector, and a build. See [Contributing](CONTRIBUTING.md) for tool setup and additional checks.

## Intended architecture

The planned CLI and REST API will accept declarative network intent. Platform drivers will handle platform-specific configuration generation and discovery. A shared planning layer will compare desired and observed state, then present changes for controlled deployment, verification, and recovery. The design distinguishes changes to explicitly managed resources from authoritative management within a declared scope.

The project is intended to have an open-source core with room for optional enterprise extensions.

[Documentation](docs/README.md) provides the entry point for reviewed design records. Report vulnerabilities through the channel in the [security policy](SECURITY.md).

## License

The NetState community core is licensed under the [Apache License 2.0](LICENSE).
