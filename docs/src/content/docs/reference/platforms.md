---
title: Platform drivers
description: Find the NetState driver ID, reference release, and platform guide.
---

Set `spec.driver` in each `Device` document.

| Driver | Reference release | Offline settings |
|---|---|---|
| `example.mock` | Fixture | Device-name preview for trying the CLI. |
| [`linux.frr`](/platforms/linux-frr/) | FRRouting `10.5.1-1ubuntu4.1` | Interface admin-up, MTU, IPv4 addresses, and IPv4 static routes with an explicit egress and directly connected gateway. |
| [`nokia.srlinux`](/platforms/nokia-srlinux/) | 7220 IXR-D3, SR Linux `25.10.5-111` | Admin-up and IPv4 addresses on existing untagged Ethernet ports, plus IPv4 static routes with a directly connected gateway. |

These previews use the default routing context. The SR Linux driver uses subinterface 0 and native names such as `ethernet-1/1`. IPv6, non-default routing instances, and authoritative configuration are outside the current offline profiles.

See [the mixed-platform task](/tasks/preview-mixed-network/) to try both real renderers or use [the CLI reference](/reference/cli/) to check compile options.
