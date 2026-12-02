# Testagram platform documentation

This repository owns the canonical Testagram product API, PostgreSQL schemas and migrations, media authorization, and hosting control-plane API.

The Testagram Data Centre repository owns the private platform API, storage nodes, video/notification services and platform operations. Its internal platform contract is documented in the Data Centre OpenAPI at https://github.com/Trendyzima/Testagram-data-centre-/blob/main/docs/platform/openapi/internal-platform.yaml.

The coordinated architecture spans six backend/governance repositories plus the Flutter client. See the six-repository runtime integration contract, hosting control-plane API, and virtual storage foundation.

Testagram remains a unified product with explicit, versioned service boundaries. Contract and governance repositories do not become runtime services; specialist services do not become alternate product authorities.
