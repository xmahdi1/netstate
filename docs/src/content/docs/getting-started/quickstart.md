---
title: Get started with NetState
description: Build the CLI and produce an offline configuration preview.
---

Install Git and the Go version in [go.mod](https://github.com/xmahdi1/netstate/blob/main/go.mod).

```sh
git clone https://github.com/xmahdi1/netstate.git
cd netstate
go build -o bin/netstate ./cmd/netstate
bin/netstate version
```

The first build may download Go dependencies. The CLI examples run offline and require no devices, credentials, or cloud account.

## Create and check a workspace

```sh
bin/netstate init example
bin/netstate validate -f example/netstate.yaml
```

The first command creates `example/netstate.yaml` and `example/device.yaml`. Validation prints `Workspace is valid.`

## Preview configuration

```sh
bin/netstate compile -f example/netstate.yaml --out example/artifacts
```

The output starts with `Provisional offline previews`. The starter uses `example.mock`, which prints a device-name preview. Open `example/artifacts/compile.json` for the full report.

Continue with [Manage your first network](/getting-started/network-workflow/) to see where NetState runs and how discovery and plans fit together. Pick [Linux and FRRouting](/platforms/linux-frr/) or [Nokia SR Linux](/platforms/nokia-srlinux/) for a device example.
