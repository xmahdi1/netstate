# Intent documents

NetState's bootstrap model uses `netstate.io/v1alpha1`. A `Workspace` names a collection of intent documents. A `Device` names an inventory entry within a workspace and references its driver by name. `metadata.name` uses lowercase letters, digits and hyphens, with each hyphen between letters or digits. A driver reference may have several name segments separated by dots.

The [workspace](../internal/intent/testdata/workspace.json) and [device](../internal/intent/testdata/device.json) fixtures use a fictional driver. The Go types and validation in [`internal/intent`](../internal/intent/model.go) define this early document format. The format is experimental.

The bootstrap parser reads one JSON document from memory. It leaves source paths and driver references unresolved. The document format has no fields for addresses, credentials or other secret values. Workspace loading and YAML support are future work.
