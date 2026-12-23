# Historical cross-repository architecture note

This document is retained only as a historical pointer. Its earlier repository count, identity ownership and service-flow assumptions have been superseded. Do not use it to infer current deployment wiring, authentication behavior, migration sources or runtime dependencies.

## Current authoritative contracts

- The repository root README and `Trendyzima/testagram-api/contracts/registry/repository-fusion-mesh-v1.json` define the current nine-repository ownership and integration contract.
- `Trendyzima/blogger-and-GitHub-` is the sole production Main Worker/Pages/D1 runtime.
- The optional VPS worker is limited to bounded Blogger video-feed metadata ingestion; it is not a general backend.
- This document and the six-repository contract linked below are historical migration references only.

## Current identity and authorization boundary

Flutter obtains native Testagram access and refresh credentials from Backend. Backend owns canonical user UUIDs, password verification, email verification, session issuance/revocation, product authorization and PostgreSQL state. Algorithm, Data Centre, CDN and Federated Content receive only scoped service contracts; none may issue user sessions or override Backend authorization.

## Migration safety

Preserve applied migration history. Use additive, ordered migrations, explicit ownership mappings, idempotent reconciliation, tombstones, least-privilege roles and tested backup/restore. Never infer account ownership from email equality, mirror health or a successful transport acknowledgement. Do not restore superseded routes, credentials or data-source fallbacks from this document.
