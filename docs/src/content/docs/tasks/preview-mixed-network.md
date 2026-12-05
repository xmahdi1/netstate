---
title: Preview a mixed-platform network
description: Compile the bundled Linux/FRRouting and Nokia SR Linux workspace.
---

Build the CLI using the [quickstart](/getting-started/quickstart/). From the repository root, run these commands.

```sh
bin/netstate validate -f labs/mixed/intent/netstate.yaml
bin/netstate compile -f labs/mixed/intent/netstate.yaml
```

Look for two previews.

| Device | Preview |
|---|---|
| `linux-edge` | Linux interface commands and a FRRouting static route to `192.0.2.0/24`. |
| `srl-edge` | SR Linux interface commands and a static route to `198.51.100.0/24`. |

## Save the report

```sh
bin/netstate compile -f labs/mixed/intent/netstate.yaml --out bin/mixed
```

Open `bin/mixed/compile.json` to see the desired settings, native previews, and where each device was declared.

Read the [example workspace](https://github.com/xmahdi1/netstate/blob/main/labs/mixed/intent/network.yaml) to see how both routers use the same intent syntax. To load the previews manually on disposable lab routers, follow the [mixed routing lab](https://github.com/xmahdi1/netstate/tree/main/labs/mixed).
