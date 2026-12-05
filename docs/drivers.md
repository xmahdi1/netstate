# Platform drivers

Set `spec.driver` in each `Device` document. The driver determines which settings can be turned into a platform-specific preview.

| Driver | Offline output |
|---|---|
| `example.mock` | A device-name preview for trying the CLI. |
| `linux.frr` | Linux interface commands and FRRouting IPv4 static route configuration for the default routing context. |
| `nokia.srlinux` | Nokia SR Linux CLI syntax for selected routed IPv4 interfaces and static routes on the reference 7220 IXR-D3 profile. |

`validate` checks workspace syntax and references. `compile` also checks the renderer's supported settings. A workspace can pass validation and still use an unsupported feature on its chosen driver.

Use the release profiles to check exact settings and versions. [Linux/FRRouting](compatibility/linux-frr-render.md) · [Nokia SR Linux](compatibility/srlinux-render.md)

Try both renderers with the bundled example.

```sh
bin/netstate compile -f labs/mixed/intent/netstate.yaml
```

The output includes one preview per router. Both are local previews. See the [mixed routing lab](../labs/mixed/README.md) to load reviewed previews in an isolated lab.
