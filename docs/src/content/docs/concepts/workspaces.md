---
title: Workspaces and previews
description: How NetState turns a workspace into configuration previews.
---

A workspace starts with a manifest named `netstate.yaml`. It lists local YAML or JSON files that describe your devices and the settings you want.

| Term | Meaning |
|---|---|
| Intent | The settings you want, such as a port address or a static route. |
| Inventory | Your devices, their drivers, and their interface names. |
| Interface alias | A name you use in intent, such as `transit`. Each device maps it to a native name, such as `eth1`. |
| Driver | The platform-specific renderer. It checks which settings it can render and produces a preview. |

## From files to a preview

1. **Validate** the files and references. Validation can succeed even when a driver cannot render some settings.
2. **Compile** the workspace. NetState checks driver coverage and prints a preview for each device.
3. **Discover** read-only state on an [enrolled Linux lab target](/tasks/discover-linux-lab/).
4. **Plan** changes and check drift from [saved snapshots](/tasks/plan-and-drift/).

Controlled deployment, verification, and recovery on qualified devices are in development.

See the [workspace fields](/reference/workspace/) and [available drivers](/reference/platforms/).
