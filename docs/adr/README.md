# Architecture decision records

Add a record when maintainers review an architectural decision. Include the context, options considered, chosen approach, consequences, and conditions for revisiting the decision.

| ADR | Status |
| --- | --- |
| [001 — Go and driver distribution](001-go-and-driver-distribution.md) | Go accepted, driver distribution proposed |
| [002 — Versioned intent and typed model](002-versioned-intent-and-typed-model.md) | Proposed |
| [003 — Ownership and management scope](003-ownership-and-management-scope.md) | Proposed |
| [004 — State and workspace writers](004-state-and-workspace-writers.md) | Proposed |
| [005 — Immutable plans and operation journals](005-immutable-plans-and-operation-journals.md) | Proposed |
| [006 — Discovery and write authorization](006-discovery-and-write-authorization.md) | Proposed |
| [007 — Reference lab platforms](007-reference-lab-platforms.md) | Lab and transport evidence available, feature qualification pending |
| [008 — Cloud resources and ownership](008-cloud-resources-and-ownership.md) | Live adapter selection blocked |
| [009 — Core license and project identity](009-core-license-and-project-identity.md) | Core license accepted, final branding open |
| [010 — REST and local-first serving](010-rest-and-local-first-serving.md) | Proposed |
| [011 — Initial management transports](011-management-transports.md) | Proposed |

Accepted entries record decisions already confirmed. Proposed entries guide review and milestone work. Blocked entries record the evidence or authorization needed before proceeding.

## Component boundaries

- The CLI and REST handlers share application services. Those services own authorization, workflow policy, and coordination.
- The domain model, compiler, and semantic planner work on explicit inputs, including capability data and observations when available. They perform their computation without device I/O.
- Drivers own platform translation and transport access. Execution coordinates approved operations, and persistence owns durable state and the operation journal.
- Keep implementation packages internal until a reviewed public contract justifies exporting them.

## Error and compatibility policy

- Use stable diagnostic codes and redacted context at component boundaries. Preserve the difference between invalid input, unsupported capability, incomplete observation, authorization failure, and an uncertain write outcome. An operation that cannot determine its result must surface that uncertainty.
- Keep CLI data on standard output and diagnostics on standard error. Document exit statuses as commands are introduced. The bootstrap CLI uses status 2 for unsupported arguments.
- Version intent, API, plan, state, and driver contracts independently. Reject unsupported versions explicitly and document breaking changes and migrations. Early public interfaces and SDKs remain experimental until reviewed for stability.
- Publish compatibility claims per tested feature, platform release, transport, and operation. Require evidence for each claimed level of support, including recovery where applicable.
