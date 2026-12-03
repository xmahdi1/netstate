# ADR 009 — Core license and project identity

**Status** Core license accepted. Final branding remains open.

## Context

The public repository needs clear contribution and redistribution terms. Product naming and future enterprise distribution have separate decisions.

## Decision

The maintainer approved [Apache-2.0](../../LICENSE) for the community core. Use NetState as the working name and retain `github.com/xmahdi1/netstate` as the Go module and repository identity for the bootstrap. Keep optional commercial extensions separate from the community core.

## Alternatives

Use a source-available core with commercial-use restrictions or postpone publishing until the final brand is selected. Apache-2.0 permits broad reuse and contribution, while the working name lets bootstrap proceed before final branding.

## Consequences

Community users retain the freedoms of the published license. Enterprise packaging, final branding, and distribution review remain separate work.

## Revisit when

Review branding before adopting a permanent identity. Review dependency licensing before distributing new components or release artifacts.
