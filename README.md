# Blueski/Testagram — bounded video-staging organ

> **Architecture status (2026-12-26):** This is one of the ten integrated platform repositories. Its only approved product role is an optional, bounded Blogger video-feed metadata ingestion and temporary staging worker. It is not the platform backend, public API, identity authority, durable database, media origin, playback proxy, or federation host.

## Platform ownership

- **Main runtime:** Trendyzima/blogger-and-GitHub- owns the product webapp, Cloudflare Worker/Pages, D1 state, identity, authorization, connected-blog ownership, publishing, feeds, verification, moderation and production deployment.
- **Member publishing and media:** each member publishes through their own connected Blogger blog. Blogger remains the durable origin for member-owned media bytes.
- **API contracts:** Trendyzima/testagram-api defines versioned APIs, schemas, SDKs and cross-organ contracts.
- **Flutter:** Trendyzima/testagram-flutter-client- consumes reviewed Main APIs.
- **Actions Rank, Federation, CDN, Algorithm, Community Notes and Data Centre:** retain their separate contract, protocol, compatibility, evaluation and conformance responsibilities.
- **This repository:** supplies only the bounded optional video-staging worker described below.

The platform is being built as a new system. Historical Go/PostgreSQL services, old schemas and archived deployment experiments in this repository are not product dependencies or data sources for the new platform. Do not import their data, transplant their services, or start their old stacks.

## Approved worker boundary

The worker reads public Blogger Atom feed metadata for a specific member-connected blog and returns candidate post IDs and metadata to Main for independent verification.

It must never:
- download, store, transcode, proxy, re-host or serve video bytes;
- accept arbitrary feed URLs or enumerate unrelated Blogger blogs;
- hold member Google/Blogger OAuth credentials or cookies;
- connect to PostgreSQL or become a product database;
- own identity, authorization, public feeds, federation, notifications or API routes;
- become necessary for login, publishing, ordinary feeds, federation or playback.

Main owns durable queue state in Cloudflare D1 and independently verifies each candidate against the member's connected blog and exact Blogger post. If this worker sleeps, fails or reaches quota, Main continues serving already verified content and defers only new discovery.

## Implementation

The worker lives in cmd/video-feed-ingest/:
- main.go implements a fixed-origin HTTPS Blogger feed reader, bounded candidate parser, HMAC-authenticated job API and metadata-only spool.
- main_test.go covers spool expiry and quotas, HMAC tampering/replay/timestamp checks, ID validation, feed parsing, metadata-only manifests and idempotent deletion.
- Dockerfile builds a minimal non-root container.
- The repository-root docker-compose.yml contains only this worker.

Main's integration lives in worker/video-ingest-vps.ts and worker/index.ts. Main signs job requests, validates bounded manifests, checks member/blog ownership before queueing, independently re-fetches the exact Blogger post with that member's OAuth grant, and acknowledges the worker manifest only after durable metadata admission.

## Resource and retention limits

- Maximum manifest size: 256 KiB.
- Maximum candidates per job: 20.
- Maximum scratch TTL: four hours; delete immediately after Main acknowledges durable D1 acceptance.
- Default spool ceiling: 10 MiB and 100 files, configurable downward.
- One concurrent worker job; bounded request/feed sizes and timeouts.
- Main's durable candidate queue is capped at 500 pending rows with four-hour expiry.
- Main applies its own global dispatch budget, per-blog cooldown, leases, retry/backoff and independent verification batch limits.
- The worker is optional. No keep-alive traffic or behavior that defeats provider idle/free-tier rules is permitted. A free tier is never guaranteed to remain free.

## Security

- Fixed HTTPS Blogger feed origin; caller-supplied URLs are rejected.
- HMAC-SHA256 binds method, path, timestamp, nonce and body digest.
- Stale timestamps, replayed nonces, invalid signatures, unknown fields, oversized requests and malformed identifiers fail closed.
- Private origin access is protected by Cloudflare Access in addition to HMAC.
- Spool directories/files use restrictive permissions, atomic writes and hard byte/file quotas.
- No secrets or raw request bodies are written to logs or manifests.

## Build and test

    go test ./...
    go test -race ./cmd/video-feed-ingest/...

A passing repository CI run proves source-level tests and build checks only. It does not prove that a VPS instance, private hostname, Cloudflare Access policy, HMAC secret or production ingestion schedule is deployed and healthy. Production enablement requires those items to be configured and independently checked; no production resources are changed by ordinary code work.
