# Historical five-repository integration note

This file is retained only as a historical pointer. Its earlier ownership and route assumptions have been superseded and must not be used for implementation, deployment or client integration.

## Current authoritative contracts

- The repository root README and `Trendyzima/testagram-api/contracts/registry/repository-fusion-mesh-v1.json` define the current nine-repository ownership and service boundaries.
- `Trendyzima/blogger-and-GitHub-` is the sole production Main Worker/Pages/D1 runtime.
- This five- and six-repository material is historical migration archaeology only.

## Current identity boundary

Flutter uses the Testagram Backend's native authentication API. The Backend owns account creation, password verification, email verification, session issuance and revocation, canonical Testagram UUIDs, authorization and PostgreSQL identity state. Internal services receive scoped service credentials; they do not validate user sessions or become alternate identity authorities.

Do not use the former five-repository route map or its retired identity-provider assumptions as a current API contract. Verify routes against the production router and the current OpenAPI contract before changing a client.
