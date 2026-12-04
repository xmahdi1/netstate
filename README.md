# NetState

NetState is a Go project for managing networks as code. The goal is to describe desired network state once and use platform drivers to manage physical, virtual, and cloud environments.

NetState is in early development. The CLI provides help and version output. The code also includes an offline YAML and JSON workspace loader and a compiler that produces synthetic device previews through the mock driver.

CLI workspace commands, real-device rendering, discovery, configuration planning, deployment, rollback, and the REST API are still planned. Running the CLI or tests requires no device or cloud account.

## Build and run

Install the Go release listed in [`go.mod`](go.mod). Go may download the pinned YAML dependency on the first build.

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
