# NetState

Describe network configuration in YAML and preview the commands for each device. NetState validates local workspaces and renders selected IPv4 settings for Linux/FRRouting and Nokia SR Linux. It can read enrolled Linux lab targets and compare saved observations with intent. Controlled deployment to qualified devices is in development.

## Try it

Clone this repository and install the Go version in [go.mod](go.mod). Run these commands from the repository root.

```sh
go build -o bin/netstate ./cmd/netstate
bin/netstate validate -f labs/mixed/intent/netstate.yaml
bin/netstate compile -f labs/mixed/intent/netstate.yaml
```

Validation prints `Workspace is valid.` Compilation prints a preview for each of the two lab routers. You can run both commands without a lab or device credentials.

[Quickstart](docs/src/content/docs/getting-started/quickstart.md) · [First network workflow](docs/src/content/docs/getting-started/network-workflow.md) · [Command reference](docs/src/content/docs/reference/cli.md)

Choose the guide for your device to see supported commands, connection requirements, and an example. [Linux and FRRouting](docs/src/content/docs/platforms/linux-frr.md) · [Nokia SR Linux](docs/src/content/docs/platforms/nokia-srlinux.md)

[Browse the docs locally](docs/README.md)

## Contribute

See [CONTRIBUTING.md](CONTRIBUTING.md) to work on NetState and [SECURITY.md](SECURITY.md) to report a vulnerability.

NetState is licensed under [Apache 2.0](LICENSE).
