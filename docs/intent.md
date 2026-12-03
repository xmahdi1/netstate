# Intent documents

NetState's bootstrap model uses `netstate.io/v1alpha1`. A `Workspace` names a collection of intent documents. A `Device` names an inventory entry within a workspace and references its driver by name. `metadata.name` uses lowercase letters, digits and hyphens, with each hyphen between letters or digits. A driver reference may have several name segments separated by dots.

The [workspace](../internal/intent/testdata/workspace.json) and [device](../internal/intent/testdata/device.json) fixtures use a fictional driver. The Go types and validation in [`internal/intent`](../internal/intent/model.go) define this early document format. The format is experimental.

The internal loader accepts a single `Workspace` manifest in `.yaml`, `.yml`, or `.json` format. `spec.sources` lists `Device` files in load order. Each YAML source can contain several documents separated by `---`. Each JSON source contains one document.

Source paths are relative to the manifest directory and use forward slashes. The loader rejects URLs, parent-directory traversal, and symlinks that escape that directory. Files are limited to 1 MiB each, with up to 128 source files and 16 MiB per workspace. Documents may nest up to 32 levels. Field names are case-sensitive. Duplicate fields, unknown fields, unsupported versions, YAML aliases and anchors, and custom YAML tags are errors.

The loader only reads local files. It leaves driver references unresolved, and the document format has no fields for addresses or credentials. CLI workspace commands are planned.
