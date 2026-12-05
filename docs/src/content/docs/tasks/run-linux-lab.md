---
title: Try the Linux and FRRouting lab
description: Check generated configuration in disposable Linux network namespaces.
---

Use a disposable Linux host or VM with network namespaces, FRRouting, iproute2, and the other [lab prerequisites](https://github.com/xmahdi1/netstate/tree/main/labs/open#prerequisites). Build the CLI using the [quickstart](/getting-started/quickstart/). This task also requires `jq`.

## Compile the workspace

From the repository root, run the following.

```sh
bin/netstate compile --format json -f labs/open/intent/netstate.yaml > bin/open-lab.json
```

The output contains the interface and static route previews for two routers.

## Run the lab

Run this on the disposable Linux host or VM.

```sh
sudo ./labs/open/run.sh render bin/open-lab.json
```

The lab script checks the previews, loads them into its isolated namespaces, and probes forwarding between the clients. The script cleans up the namespaces when it exits. See the [lab topology and shell commands](https://github.com/xmahdi1/netstate/tree/main/labs/open).
