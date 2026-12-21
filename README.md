> **ARCHITECTURE STATUS — SUPPORTING / LEGACY SOURCE ONLY (2026-12-21).** This repository is not an independent Testagram production API, identity authority, database or runtime. The authoritative product runtime is `Trendyzima/blogger-and-GitHub-` (Main Worker/Pages/D1). Preserve this repository's Go/PostgreSQL source and migration history for controlled review and migration reuse only. Do not deploy its InstaBox/self-hosted stack, expose its API, connect its database to production, or introduce a competing authentication/session authority. No VPS is required or permitted as a Testagram production dependency. GitHub Actions performs CI and orchestration; Google AI capabilities, where approved, are integrated through Main's secured server-side adapter.

# Testagram Backend — legacy source archive

This repository preserves historical Go/PostgreSQL service code, schema and migration history for forensic review and carefully approved component extraction. **It is not an active Testagram runtime.**

## Current ownership

- **Main application and production API:** [Trendyzima/blogger-and-GitHub-](https://github.com/Trendyzima/blogger-and-GitHub-) owns the webapp, Worker/Pages/D1, member identity, sessions, authorization, Blogger integration, social features, notifications, commerce and production deployment.
- **API contracts:** [Trendyzima/testagram-api](https://github.com/Trendyzima/testagram-api) owns OpenAPI, schemas, SDKs and compatibility gates. It is not a gateway.
- **Android client:** [Trendyzima/testagram-flutter-client-](https://github.com/Trendyzima/testagram-flutter-client-) consumes Main's documented APIs.
- **Automation and ranking evaluation:** [Trendyzima/actions-rank](https://github.com/Trendyzima/actions-rank) uses GitHub Actions; it does not host a product runtime.
- **Federation:** [Trendyzima/federation](https://github.com/Trendyzima/federation) supplies protocol primitives; Main owns routes, identity and persistence.
- **Media compatibility:** [Trendyzima/cdn-](https://github.com/Trendyzima/cdn-) supplies Blogger-origin compatibility tests; member-owned Blogger remains the public media host.

## Explicitly retired as product dependencies

- Go API server and PostgreSQL as a second production identity/data authority.
- InstaBox, VPS, self-hosted Compose, Caddy and node-agent deployments.
- Independent public API routes, media APIs, HLS processing and object-storage origins.
- Separate notification, federation, ranking or AI production services.
- Published legacy backend container images as a production deployment artifact.

The legacy deployment workflows are being converted to validation-only or disabled states. The CI runners are ephemeral GitHub-hosted runners; they are not product servers.

## Safe reuse rules

A component may be extracted only when its purpose, owner, data model, API contract, security boundary, managed-service dependency, migration plan and rollback path have been reviewed. The destination must be one of the six core repositories. Production identity, Blogger ownership, D1 data, secrets and user content must not be copied or cut over as part of source reuse.

Do not start the legacy stack to test ordinary product changes. Use Main's local Worker/test fixtures and the cross-repository CI gates. Do not delete this repository or its historical migrations as part of retirement.

## Historical architecture records

Older documents and source files may describe a Go/PostgreSQL production backend, InstaBox deployments, storage nodes, independent media services or external providers. Those descriptions are retained for audit and migration archaeology only; they are not current deployment instructions.
