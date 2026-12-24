> **ARCHITECTURE STATUS — SUPPORTING / LEGACY SOURCE ONLY (2026-12-21).** This repository is not an independent Testagram production API, identity authority, database or runtime. The authoritative product runtime is `Trendyzima/blogger-and-GitHub-` (Main Worker/Pages/D1). Preserve this repository's Go/PostgreSQL source and migration history for controlled review and migration reuse only. Do not deploy its InstaBox/self-hosted stack, expose its API, connect its database to production, or introduce a competing authentication/session authority. An optional Instabox VPS is permitted only for a bounded Blogger video-feed metadata ingestion/injection worker with a four-hour maximum scratch TTL, hard byte/inode quotas and graceful offline fallback. It is not a general backend, identity authority, durable database, media origin, playback proxy or federation service. GitHub Actions performs CI and orchestration; Google AI capabilities, where approved, are integrated through Main's secured server-side adapter.

# Testagram Backend — legacy source archive

This repository preserves Go/PostgreSQL service code, schema and migration history for forensic review and carefully approved component extraction. **Operational-state reconciliation is required:** the project owner reports that a deployment from this repository is currently running on the Instabox VPS, while this repository's archived workflows and prior documentation describe the deployment as retired. GitHub source alone cannot establish the live host state. An authorized read-only host/provider inspection must identify the deployed commit, processes, containers, database, jobs, routes and data before anyone claims it is inactive or shuts it down. This is repository nine and a temporary migration source, not an approved target production runtime.

## Current ownership

- **Main application and production API:** [Trendyzima/blogger-and-GitHub-](https://github.com/Trendyzima/blogger-and-GitHub-) owns the webapp, Worker/Pages/D1, member identity, sessions, authorization, Blogger integration, social features, notifications, commerce and production deployment.
- **Feature-parity status:** do not infer that every legacy Go endpoint has migrated. Main has Blogger-owned publishing, social/feed/notification features, and marketplace M-Pesa checkout plus creator-support settlement handlers (currently registered-only in the API route inventory, not yet public OpenAPI/SDK operations). Generic wallet balances/transfers/top-ups, Audio Spaces/call signaling and the legacy TV health monitor are not migrated; new-message sending remains disabled until verified device keys and client-side E2EE are implemented. See the Flutter client's [migration progress](https://github.com/Trendyzima/testagram-flutter-client-/blob/main/docs/migration-progress.md) for the verified feature matrix.
- **API contracts:** [Trendyzima/testagram-api](https://github.com/Trendyzima/testagram-api) owns OpenAPI, schemas, SDKs and compatibility gates. It is not a gateway.
- **Android client:** [Trendyzima/testagram-flutter-client-](https://github.com/Trendyzima/testagram-flutter-client-) consumes Main's documented APIs.
- **Automation and ranking evaluation:** [Trendyzima/actions-rank](https://github.com/Trendyzima/actions-rank) uses GitHub Actions; it does not host a product runtime.
- **Federation:** [Trendyzima/federation](https://github.com/Trendyzima/federation) supplies protocol primitives; Main owns routes, identity and persistence.
- **Media compatibility:** [Trendyzima/cdn-](https://github.com/Trendyzima/cdn-) supplies Blogger-origin compatibility tests; member-owned Blogger remains the public media host.

## Explicitly retired as product dependencies

- Go API server and PostgreSQL as a second production identity/data authority.
- Historical full-stack InstaBox/self-hosted Compose, Caddy and node-agent deployments. The root `docker-compose.yml` is now restricted to the minimal video-feed metadata worker; the old PostgreSQL/API compose file is preserved under `archive/retired-vps/` and must not be started on the VPS.
- Independent public API routes, media APIs, HLS processing and object-storage origins.
- Separate notification, federation, ranking or AI production services.
- Published legacy backend container images as a production deployment artifact.

The archived legacy deployment workflows are validation-only/disabled in source. Their state does not prove the provider host is stopped. The root Compose file starts only the metadata-only worker, binds it to host loopback, mounts a protected HMAC secret file, and applies container resource limits. It does not remove old containers or volumes; a read-only host inventory and separately reviewed migration are required before retiring any legacy process. The CI runners are ephemeral GitHub-hosted runners; they are not product servers.

## Approved narrow VPS worker boundary

The only permitted VPS workload is a small, stateless video-feed metadata ingestion/injection worker. Cloudflare Main/D1 remains the durable queue, ownership authority and feed database. The worker may process metadata for an explicitly connected member-owned Blogger blog and return candidates to Main for independent verification. It must not store video binaries, proxy playback, transcode, run HLS/DASH, host federation, hold OAuth tokens, become an API gateway, or use a local PostgreSQL database as a product authority. Temporary manifest/job scratch has a four-hour maximum TTL, is deleted immediately after Main acknowledgment, and is protected by hard byte/inode quotas, bounded concurrency, cleanup on startup/admission/completion, and backpressure. If the VPS sleeps or fails, Main serves already verified D1 feed data and defers discovery. See Main\'s [bounded VPS video-ingestion contract](https://github.com/Trendyzima/blogger-and-GitHub-/blob/main/docs/BLOGGER_CLOUDFLARE_VPS_VIDEO_INGESTION.md).

## Safe reuse rules

A component may be extracted only when its purpose, owner, data model, API contract, security boundary, managed-service dependency, migration plan and rollback path have been reviewed. The destination must be Main or another explicitly approved managed service/repository in the nine-repository integration plan; never a second production runtime. Production identity, Blogger ownership, D1 data, secrets and user content must not be copied or cut over as part of source reuse.

Do not start, stop, restart, deploy or prune the legacy stack to test ordinary product changes. Use Main's local Worker/test fixtures and the cross-repository CI gates. Do not delete this repository or its historical migrations as part of retirement.

## Historical architecture records

Older documents and source files may describe a Go/PostgreSQL production backend, InstaBox deployments, storage nodes, independent media services or external providers. Those descriptions are retained for audit and migration archaeology only; they are not current deployment instructions.
