# NetState

Describe network configuration in YAML and preview the commands for each device. NetState currently validates local workspaces and renders selected IPv4 settings for Linux/FRRouting and Nokia SR Linux. The CLI works offline. Discovery and deployment commands are still in development.

## Try it

Clone this repository and install the Go version in [go.mod](go.mod). Run these commands from the repository root.

```sh
go build -o bin/netstate ./cmd/netstate
bin/netstate validate -f labs/mixed/intent/netstate.yaml
bin/netstate compile -f labs/mixed/intent/netstate.yaml
```

Validation prints `Workspace is valid.` Compilation prints a preview for each of the two lab routers. You can run both commands without a lab or device credentials.

[Create your own workspace](docs/getting-started.md) · [Command reference](docs/cli.md) · [Documentation](docs/README.md)

## Contribute

See [CONTRIBUTING.md](CONTRIBUTING.md) to work on NetState and [SECURITY.md](SECURITY.md) to report a vulnerability.

NetState is licensed under [Apache 2.0](LICENSE).
