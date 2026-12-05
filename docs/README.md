# Documentation

The [architecture decision record index](adr/README.md) is the entry point for reviewed technical decisions. See [Contributing](../CONTRIBUTING.md) for build and verification commands.

See [Intent documents](intent.md) for the experimental workspace and device format.

See [Drivers](drivers.md) for the built-in renderer profiles and registry.

See [Local workspace state](state.md) for SQLite storage, migrations and backup procedures.

See [Scoped diff](scoped-diff.md) for ownership scope, authoritative boundaries, and change previews.

The [compatibility matrix](compatibility/README.md) records tested features by platform release and operation.

Run the [Linux and FRRouting lab](../labs/open/README.md) to check routing, VLAN isolation and recovery in disposable namespaces.

The [mixed IPv4 routing lab](../labs/mixed/README.md) compiles one workspace for both Linux/FRRouting and Nokia SR Linux.

See the [SR Linux transport evaluation](compatibility/srlinux-transports.md) for tested management interfaces and the [SR Linux renderer evidence](compatibility/srlinux-render.md) for the routed IPv4 lab.
