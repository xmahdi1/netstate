# Intent documents

NetState's intent model uses `netstate.io/v1alpha1`. A `Workspace` names a collection of intent documents. A `Device` names an inventory entry within a workspace and references its driver by name. `metadata.name` uses lowercase letters, digits and hyphens, with each hyphen between letters or digits. A driver reference may have several name segments separated by dots.

The [workspace](../internal/intent/testdata/workspace.json) and [device](../internal/intent/testdata/device.json) fixtures use a fictional driver. The Go types and validation in [`internal/intent`](../internal/intent/model.go) define this early document format. The format is experimental.

The internal loader accepts a single `Workspace` manifest in `.yaml`, `.yml`, or `.json` format. `spec.sources` lists files containing `Device`, `Site`, `Link`, or `InterfaceProfile` documents. Each YAML source can contain several documents separated by `---`. Each JSON source contains one document.

Source paths are relative to the manifest directory and use forward slashes. The loader rejects URLs, parent-directory traversal, and symlinks that escape that directory. Files are limited to 1 MiB each, with up to 128 source files and 16 MiB per workspace. Documents may nest up to 32 levels. Field names are case-sensitive. Duplicate fields, unknown fields, unsupported versions, YAML aliases and anchors, and custom YAML tags are errors.

The loader only reads local files. It leaves driver references unresolved. CLI workspace commands are planned.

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

Profiles apply `adminState` (`up` or `down`) and `description` to explicitly listed device interfaces. Each target uses a device reference and an interface alias, just as a link endpoint does. `spec.extends` can list parent profiles by name and optional scope. It inherits settings but leaves each profile's target list independent.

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

Omitting a field lets a lower-precedence value apply. An empty description is an explicit value. `null` is rejected for both fields. Workspace defaults only apply to interfaces listed as profile targets.
