# NetState

NetState is a Go project for managing networks as code. The goal is to describe desired network state once and use platform drivers to manage physical, virtual, and cloud environments.

The current checkout is a repository bootstrap with a CLI that prints help and version information. It does not configure or connect to network devices.

## Build and run

Install Go 1.27.4. The bootstrap CLI builds with the Go standard library.

~~~sh
go build ./...
go run ./cmd/netstate --help
go run ./cmd/netstate --version
~~~

`netstate version` also prints the build version. Exit status 0 means success, 1 means an operation failed or was canceled, and 2 means invalid arguments or an unavailable command.

Run `make check` for formatting, vet, unit tests, the race detector, and a build. See [Contributing](CONTRIBUTING.md) for tool setup and additional checks.

## Intended architecture

The planned CLI and REST API will accept declarative network intent. Platform drivers will handle platform-specific configuration generation and discovery. A shared planning layer will compare desired and observed state, then present changes for controlled deployment, verification, and recovery. The design distinguishes changes to explicitly managed resources from authoritative management within a declared scope.

The project is intended to have an open-source core with room for optional enterprise extensions.

[Documentation](docs/README.md) provides the entry point for reviewed design records. Report vulnerabilities through the channel in the [security policy](SECURITY.md).

## License

The NetState community core is licensed under the [Apache License 2.0](LICENSE).
