# Getting started

Install Git and the Go version in [go.mod](../go.mod). Clone NetState and build the CLI.

```sh
git clone https://github.com/xmahdi1/netstate.git
cd netstate
go build -o bin/netstate ./cmd/netstate
bin/netstate version
```

The first build may download Go dependencies. The CLI commands below use local files and run without a network device or cloud account.

## Create and check a workspace

```sh
bin/netstate init example
bin/netstate validate -f example/netstate.yaml
```

`init` creates `example/netstate.yaml` and `example/device.yaml`. The workspace lists its source files. The device file supplies the device name and driver. Validation should print `Workspace is valid.`

## Preview configuration

```sh
bin/netstate compile -f example/netstate.yaml --out example/artifacts
```

You should see `Provisional offline previews` and a preview for the example device. The starter uses `example.mock`, which prints a device-name preview. The full report is in `example/artifacts/compile.json`.

Try the bundled IPv4 workspace for platform-specific output.

```sh
bin/netstate compile -f labs/mixed/intent/netstate.yaml
```

Look for `linux-edge` and `srl-edge` in the output. Each preview uses its platform's syntax for interface addresses and static routes. Read the [example workspace](../labs/mixed/intent/network.yaml) to see how one file describes both routers.

[Workspace syntax](intent.md) · [CLI options](cli.md) · [Mixed routing lab](../labs/mixed/README.md)
