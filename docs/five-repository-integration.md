# Historical five-repository integration note

This file is retained only as a historical pointer. Its earlier identity, repository-count and service-flow assumptions have been superseded. Do not use it to infer current deployment wiring or client authentication behavior.

## Current authoritative contracts

- The repository root README and `Trendyzima/testagram-api/contracts/registry/repository-fusion-mesh-v1.json` define the current nine-repository ownership and service boundaries.
- `Trendyzima/blogger-and-GitHub-` is the sole production Main Worker/Pages/D1 runtime.
- This five- and six-repository material is historical migration archaeology only.

## Current identity and service boundaries

The Flutter client uses the Testagram Backend's native authentication API. The Backend owns account creation, email verification, password login, refresh rotation, logout, canonical Testagram UUIDs, authorization and PostgreSQL identity state. Data Centre, Algorithm and Federated Content receive only scoped service-to-service contracts; they do not become alternate user identity authorities.

Use the production router and current OpenAPI contract for route decisions. Do not restore routes, credentials or migration behavior from the superseded five-repository design.
