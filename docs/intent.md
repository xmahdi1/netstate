# Intent documents

NetState's intent model uses `netstate.io/v1alpha1`. A `Workspace` names a collection of intent documents. A `Device` names an inventory entry within a workspace and references its driver by name. `metadata.name` uses lowercase letters, digits and hyphens, with each hyphen between letters or digits. A driver reference may have several name segments separated by dots.

The [workspace](../internal/intent/testdata/workspace.json) and [device](../internal/intent/testdata/device.json) fixtures use a fictional driver. The Go types and validation in [`internal/intent`](../internal/intent/model.go) define this early document format. The format is experimental.

The internal loader accepts a single `Workspace` manifest in `.yaml`, `.yml`, or `.json` format. `spec.sources` lists files containing `Device`, `Site`, `Link`, `InterfaceProfile`, `Segment`, `RoutingInstance`, `StaticRoute`, or `VendorExtension` documents. Each YAML source can contain several documents separated by `---`. Each JSON source contains one document.

Source paths are relative to the manifest directory and use forward slashes. The loader rejects URLs, parent-directory traversal, and symlinks that escape that directory. Files are limited to 1 MiB each, with up to 128 source files and 16 MiB per workspace. Documents may nest up to 32 levels. Field names are case-sensitive. Duplicate fields, unknown fields, unsupported versions, YAML aliases and anchors, and custom YAML tags are errors.

The loader only reads local files. `netstate validate -f netstate.yaml` checks the whole workspace, including references and extension settings. It can validate a workspace whose device driver has no renderer. `netstate schema` prints a [JSON Schema](../internal/app/workspace.schema.json) for the structure of one document. Use `validate` to check constraints that depend on the complete workspace.

## CLI workspace commands

- `netstate init [path]` writes `netstate.yaml` and `device.yaml` for a fictional switch. It uses the current directory when no path is supplied.
- `netstate validate` and `netstate compile` read `netstate.yaml` by default. Use `-f` to select another manifest.
- `netstate generate` is an alias for `netstate compile`. Use `--out DIRECTORY` to save a successful report as `compile.json`. The report includes synthetic previews and source locations.
- Put flags before positional arguments. Use `--format json` for initialization results, validation diagnostics, or compile reports on standard output. The default `--format human` prints readable diagnostics to standard error. Argument and file-write errors go to standard error in either mode.
- Initialization and report export require a filesystem that supports hard links. Both commands refuse existing output files and symlinks, and create new files with owner-only permissions.

## Canonical workspace

The canonical representation identifies each resource by workspace name, kind, scope, and resource name. Inventory resources can specify `metadata.scope`, which follows the same naming rules as `metadata.name`. Omitting the scope places the resource in the workspace's default scope. Duplicate identities are errors, even if their other fields differ.

Optional `spec.management.address` accepts an IPv4 or IPv6 literal. IPv6 uses compressed notation in the canonical output, and IPv4-mapped IPv6 becomes IPv4. Address zones, prefixes, and hostnames are rejected. The loader keeps typed driver references and sorts canonical devices by scope and name, so reordering or renaming source files does not change the result.

An omitted management address leaves that address unmanaged. Observation state is separate. Unknown means the system has no evidence, while absent means an observation confirmed the resource was missing. The offline mock reports unknown.

## Inventory and links

- `Site.spec.parent` optionally references another site. `Device.spec.site` optionally references a site. Each reference provides a `name` and optionally a `scope`. A reference without a scope targets the default scope. Missing sites and cycles in the parent hierarchy are errors.
- `Device.spec.interfaces` maps logical names such as `uplink` to native interface names such as `Ethernet1`. Each native name starts with an ASCII letter or digit and may also contain `.`, `_`, `:`, `/`, `+`, and `-`. Each alias and native name must be unique on its device.
- `Link.spec.endpoints` lists exactly two endpoints on different devices. Each endpoint has a `device` reference and an `interface` alias defined on that device. A bound interface can be used by a single link. The topology can include redundant physical paths.
- `Device.spec.management.credentialRef` optionally names a secret, for example `secret://lab/edge-a`. The loader accepts lowercase name segments separated by `/` and stores only the reference. It rejects inline credentials and performs no secret lookup.

## Interface profiles

Profiles apply `adminState` (`up` or `down`), `description`, `mtu`, `switching`, and `ipv4` to explicitly listed device interfaces. Each target uses a device reference and an interface alias, just as a link endpoint does. `spec.extends` can list parent profiles by name and optional scope. It inherits settings but leaves each profile's target list independent.

```yaml
apiVersion: netstate.io/v1alpha1
kind: InterfaceProfile
metadata: {name: uplinks}
spec:
  adminState: up
  targets:
    - device: {name: edge-a}
      interface: uplink
      description: To the distribution switch
```

For each target, `Workspace.spec.defaults.interfaces` supplies the lowest-precedence values. Profile settings take precedence over workspace defaults, and explicit target fields take precedence over profile settings. A profile's own settings take precedence over its inherited settings. Equal assignments at the same level combine. Different values at the same level fail with both source locations, regardless of file order. Missing parents and inheritance cycles are errors.

Omitting a field lets a lower-precedence value apply. An empty description is an explicit value. `null` is rejected for interface settings. Workspace defaults only apply to interfaces listed as profile targets. A `switching` or `ipv4` block replaces the whole lower-precedence block of the same kind.

## Switching and routing

- `Segment.spec.l2.vlanId` is an integer from 1 through 4094. VLAN IDs must be unique within a scope. A device can use the same segment on multiple ports, and each VLAN ID on a device must refer to the same segment. If a segment lists device references in `spec.members`, only those devices can use it. [VLAN ID definition](https://www.rfc-editor.org/rfc/rfc4363.html)
- `switching.mode: access` requires `accessSegment`. `switching.mode: trunk` requires `allowedSegments` and either `taggedOnly: true` or a `nativeSegment` included in the allowed list. Use a scoped name reference for each segment. Effective interface settings cannot contain both `switching` and `ipv4`.
- `mtu` is an integer from 68 through 65535. Device-specific MTU limits require driver capability checks. [IPv4 specification](https://www.rfc-editor.org/info/rfc791/)
- `ipv4.addresses` lists host addresses with prefix lengths. The loader rejects duplicate addresses on a device within one routing context. Both addresses of a `/31` may be used for a point-to-point link. [IPv4 point-to-point prefixes](https://www.rfc-editor.org/info/rfc3021/)
- `RoutingInstance.spec.device` identifies the device that owns a named routing context. An interface or route can select it with `routingContext`. Omitting the context selects the device's default routing table.
- `StaticRoute.spec` requires `device`, a masked IPv4 `destination`, and `nextHop`, an `interface` alias, or both. The egress must have IPv4 intent in the same context. A next hop must be a nonlocal host on a directly connected subnet. Without an explicit interface, the longest matching connected prefix supplies egress. Equally specific matches on different interfaces require an explicit alias.

IPv6 interface and static route data use typed address fields but fail validation in this version. Recursive gateway lookup, multipath routes, and switching modes beyond access and trunk are unsupported. Validation is offline and provides no evidence that a specific device can apply the intent.

## Management boundaries

`Workspace.spec.management` defaults to `mode: scoped` and `deletion: preserve`. `ownership` declares fields to manage, and `adopt` records a request to adopt fields from existing configuration. A request requires verified ownership evidence and approval before any ownership changes.

```yaml
management:
  mode: scoped
  ownership:
    - device: {name: edge-a}
      resource: {kind: Interface, name: uplink}
      fields: [description, mtu]
```

`mode: authoritative` requires at least one entry in `boundaries`. Each entry names a device, resource kind, resource name, and individual fields. Use `resource.scope` for scoped segments and routes. For an interface, use the device's scope and its interface alias. A boundary can name an omitted segment or route. An omitted or unobserved resource by itself grants no removal permission.

The supported field names are `adminState`, `description`, `ipv4`, `mtu`, and `switching` for `Interface`, `vlanId` for `Segment`, and `destination`, `nextHop`, `egress`, and `routingContext` for `StaticRoute`. Unknown fields, wildcards, and overlapping declarations for the same device, resource, and field are errors.

`deletion: explicit` records a policy that permits separately requested removals. `deletion: prune` records opt-in to future pruning of eligible fields. These policies record intent only. Removal planning still requires complete observations, scope checks, and approval.

## Vendor extensions

A `VendorExtension` names one device and a schema namespace owned by that device's driver. The namespace combines the driver ID and an exact version, such as `example.mock/v1alpha1`. Each device can have one extension document per namespace.

```yaml
apiVersion: netstate.io/v1alpha1
kind: VendorExtension
metadata: {name: edge-preview}
spec:
  device: {name: edge-a}
  namespace: example.mock/v1alpha1
  settings: {note: "Example preview", enabled: false, weight: 0}
```

The driver schema declares each field's string, boolean, or integer type and whether it is required. Missing schemas, undeclared fields, invalid types, and `null` values are errors. Extension settings stay in their own canonical records, so matching field names cannot change core intent. The example schema is for fixtures.

## Offline compile reports

The compiler validates the workspace, resolves targets, checks driver capabilities, and generates local previews. It selects all inventory devices by default. Callers can select individual devices by scope and name and specify an exact platform and release when the driver has more than one offline profile.

Successful `netstate.io/compile/v1alpha1` reports contain canonical desired intent and previews in device order, with the source file and line for each preview. All previews are provisional and non-applicable. The mock renders device names. Configuration that requires an unavailable renderer produces an error.

Failure reports contain machine-readable diagnostic codes and paths. A target path takes the form `/resources/Device/<scope>/<name>`, with an empty scope component for the default scope. File diagnostics include a source file and a field path where available. Compile reports are available through the internal application service.
