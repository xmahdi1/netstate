# Workspace files

A workspace is a manifest and one or more local YAML or JSON source files. Use `netstate.io/v1alpha1` for `apiVersion`. The format is experimental.

## Workspace manifest

Save this as `netstate.yaml`.

```yaml
apiVersion: netstate.io/v1alpha1
kind: Workspace
metadata: {name: demo}
spec:
  sources: [network.yaml]
```

Source paths are relative to the manifest. Use forward slashes and keep the sources inside the workspace directory. A YAML source can hold several documents separated by `---`. A JSON source holds one document.

## Devices and interfaces

Save this as `network.yaml` beside the manifest. `transit` is the alias used in intent. `eth1` is the native interface name used by the driver.

```yaml
apiVersion: netstate.io/v1alpha1
kind: Device
metadata: {name: edge-a}
spec:
  driver: linux.frr
  interfaces: {transit: eth1}
---
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: transit-ports}
spec:
  adminState: up
  targets:
    - device: {name: edge-a}
      interface: transit
      ipv4: {addresses: [203.0.113.2/30]}
---
apiVersion: netstate.io/v1alpha1
kind: StaticRoute
metadata: {name: remote-lan}
spec:
  device: {name: edge-a}
  destination: 192.0.2.0/24
  nextHop: 203.0.113.1
  interface: transit
```

From that directory, run `netstate validate` and `netstate compile`. The preview contains an address and an IPv4 static route on `eth1`.

## Names and references

- Names and scopes use lowercase letters, digits, and hyphens between letters or digits. Use `{name: edge-a}` for a reference in the default scope. Add `scope` to reference a resource with that `metadata.scope`.
- Device driver IDs may contain dots. Each interface alias and native name must be unique on its device. Native names start with an ASCII letter or digit and may also contain `.`, `_`, `:`, `/`, `+`, and `-`.
- `Device.spec.management.address` accepts a plain IPv4 or IPv6 address. Use `credentialRef: secret://lab/edge-a` for a secret reference. Validation performs no secret lookup.

## Resource reference

| Kind | Fields to start with |
|---|---|
| `Device` | `spec.driver` and `spec.interfaces`. Optionally set `spec.site`. |
| `Site` | Optional `spec.parent`. The parent hierarchy must be acyclic. |
| `Link` | Two `spec.endpoints` on different devices. Each endpoint selects a device and a bound interface alias. Each interface can appear in one link. |
| `InterfaceProfile` | `spec.targets` selects device interfaces. Set `adminState`, `description`, `mtu`, `switching`, or `ipv4`. Parents can be listed in `spec.extends`. |
| `Segment` | `spec.l2.vlanId` from 1 to 4094. Optional `spec.members` limits the segment to those devices. |
| `RoutingInstance` | `spec.device` owns the named routing context. Omitting `routingContext` on an interface or route uses the default routing table. |
| `StaticRoute` | `spec.device`, `destination`, and `nextHop`, `interface`, or both. |
| `VendorExtension` | `spec.device`, a versioned driver `namespace`, and `settings` defined by the driver. |

### Interface settings

`adminState` is `up` or `down`. `mtu` accepts 68 through 65535 before driver checks. An empty description is an explicit value.

Settings use the following order, from highest to lowest precedence.

1. Settings on the individual target.
2. Settings on the profile.
3. Settings inherited through `spec.extends`.
4. `Workspace.spec.defaults.interfaces`.

Defaults apply to interfaces listed as targets. Two different values at the same level fail validation. An `ipv4` or `switching` block replaces the entire lower-precedence block of the same kind.

### Switching and IPv4

- Access ports use `switching.mode: access` and `accessSegment`. Trunks use `switching.mode: trunk`, `allowedSegments`, and either `taggedOnly: true` or a `nativeSegment` included in the allowed list.
- VLAN IDs are unique within a scope. On a given device, each VLAN ID must refer to the same segment.
- Use either `switching` or `ipv4` on an interface. IPv4 addresses use host addresses with prefix lengths. Duplicate addresses on the same device in the same routing context fail validation.
- Static routes use a masked destination, such as `192.0.2.0/24`. A next hop must be a nonlocal host on a directly connected subnet. If you omit the interface, NetState selects the longest matching connected prefix. Name the interface when equally specific prefixes match.
- IPv6 interface addresses, IPv6 static routes, recursive next hops, and multipath routes are currently unsupported.

### Management fields

`Workspace.spec.management` defaults to `mode: scoped` and `deletion: preserve`. Scoped intent can name fields in `ownership` and request adoption through `adopt`. Authoritative intent requires explicit `boundaries`. Each entry names a device, resource, and individual fields. Use `deletion: explicit` for separately requested removals or `deletion: prune` to opt in to pruning eligible fields within an authoritative boundary.

| Resource kind | Field names |
|---|---|
| `Interface` | `adminState`, `description`, `mtu`, `ipv4`, `switching` |
| `Segment` | `vlanId` |
| `StaticRoute` | `destination`, `nextHop`, `egress`, `routingContext` |

These settings express intent. The current CLI validates and previews offline, with device operations still in development.

## Validate a workspace

```sh
netstate validate -f netstate.yaml
netstate schema > netstate.schema.json
```

The schema covers individual document structure. Use `validate` to check cross-file references and driver extension settings. Use `compile` to check [rendering support](drivers.md).

File limits are 1 MiB per file, 128 source files, 16 MiB per workspace, and 32 nesting levels. Unknown and duplicate fields, YAML anchors and aliases, and custom YAML tags are errors.
