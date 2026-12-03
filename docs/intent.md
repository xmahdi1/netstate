# Intent documents

NetState's bootstrap model uses `netstate.io/v1alpha1`. A `Workspace` names a collection of intent documents. A `Device` names an inventory entry within a workspace and references its driver by name. `metadata.name` uses lowercase letters, digits and hyphens, with each hyphen between letters or digits. A driver reference may have several name segments separated by dots.

The [workspace](../internal/intent/testdata/workspace.json) and [device](../internal/intent/testdata/device.json) fixtures use a fictional driver. The Go types and validation in [`internal/intent`](../internal/intent/model.go) define this early document format. The format is experimental.

The internal loader accepts a single `Workspace` manifest in `.yaml`, `.yml`, or `.json` format. `spec.sources` lists `Device` files in load order. Each YAML source can contain several documents separated by `---`. Each JSON source contains one document.

Source paths are relative to the manifest directory and use forward slashes. The loader rejects URLs, parent-directory traversal, and symlinks that escape that directory. Files are limited to 1 MiB each, with up to 128 source files and 16 MiB per workspace. Documents may nest up to 32 levels. Field names are case-sensitive. Duplicate fields, unknown fields, unsupported versions, YAML aliases and anchors, and custom YAML tags are errors.

The loader only reads local files. It leaves driver references unresolved. CLI workspace commands are planned.

## Canonical workspace

The canonical representation identifies each resource by workspace name, kind, scope, and resource name. Devices can specify `metadata.scope`, which follows the same naming rules as `metadata.name`. Omitting the scope places the device in the workspace's default scope. Duplicate device identities are errors, even if their other fields differ.

Optional `spec.management.address` accepts an IPv4 or IPv6 literal. IPv6 uses compressed notation in the canonical output, and IPv4-mapped IPv6 becomes IPv4. Address zones, prefixes, and hostnames are rejected. The loader keeps typed driver references and sorts canonical devices by scope and name, so reordering or renaming source files does not change the result.

An omitted management address leaves that address unmanaged. Observation state is separate. Unknown means the system has no evidence, while absent means an observation confirmed the resource was missing. The offline mock reports unknown.
