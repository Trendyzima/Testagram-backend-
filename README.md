# Blueski/Testagram — bounded video-staging organ

> **Architecture status (2026-12-26):** This is one of the ten integrated platform repositories. Its approved roles are a separately authenticated, bounded Blogger publishing relay, an optional Blogger video-feed metadata ingestion worker, and a separate, narrowly allowlisted D1 command-continuity journal for `reaction.set.v1`, `blogger.blogs.reconcile.v1` and `blogger.blog.sync.v1`. The journal stores bounded command metadata and, only for first-time Blogger linking, a Main-encrypted refresh-token ciphertext; it never executes SQL or stores post bodies, media bytes, plaintext OAuth tokens, sessions or payment/security decisions. For first-time Blogger linking, Main may submit its own encrypted refresh-token ciphertext; the VPS cannot decrypt it, the command expires within 24 hours, and the ciphertext is erased from the journal record immediately after terminal acknowledgement. This repository is not the platform backend, public API, identity authority, general database, media origin, playback proxy, or federation host.

## Platform ownership

- **Main runtime:** Trendyzima/blogger-and-GitHub- owns the product webapp, Cloudflare Worker/Pages, D1 state, identity, authorization, connected-blog ownership, publishing, feeds, verification, moderation and production deployment.
- **Member publishing and media:** each member publishes through their own connected Blogger blog. Blogger remains the durable origin for member-owned media bytes.
- **API contracts:** Trendyzima/testagram-api defines versioned APIs, schemas, SDKs and cross-organ contracts.
- **Flutter:** Trendyzima/testagram-flutter-client- consumes reviewed Main APIs.
- **Actions Rank, Federation, CDN, Algorithm, Community Notes and Data Centre:** retain their separate contract, protocol, compatibility, evaluation and conformance responsibilities.
- **This repository:** supplies only the constrained signed Blogger publish relay, optional bounded video-staging worker and restricted continuity journal described below.

The platform is being built as a new system. Historical Go/PostgreSQL services, old schemas and archived deployment experiments in this repository are not product dependencies or data sources for the new platform. Do not import their data, transplant their services, or start their old stacks.

## Approved bounded service boundaries

### Signed Blogger publishing relay\n\nThe dedicated `POST /v1/publish` route accepts only signed Main-originated requests. Main has already authenticated the member, checked the member-owned writable blog and acquired the short-lived Blogger access token. The relay cannot authenticate members, select or override blog ownership, write D1, or act as a general API.\n\n- Publisher Access credentials and HMAC key are separate from `VIDEO_INGEST_*`, `D1_JOURNAL_*` and Federation credentials.\n- The relay accepts a numeric blog ID, bounded title/content/labels/custom metadata and the canonical operation key. It rejects arbitrary destination URLs and unknown JSON fields.\n- The short-lived Blogger access token and post payload exist in request memory only. They are never written to logs, state files, manifests or the video spool.\n- Before a new insert, the relay completes a bounded, paginated Blogger scan for `customMetaData.blueskiPublishKey`. Incomplete scans and multiple matches fail closed. A single match is returned as a duplicate receipt; only a complete zero-match scan can proceed to one insert.\n- A durable, atomic operation claim stores only hashes, state and minimal post receipt metadata. The dedicated persistent state directory must be shared by all instances that may serve the same route; process-local mutexes are not a distributed lock.\n- If a provider insert may have been accepted but the response is lost, the operation remains unknown. A later request performs duplicate discovery and never blindly issues a second insert.\n- Relay capacity errors are classified as `failureStage=relay`; Blogger quota errors are `failureStage=provider`. Provider 429 responses must never trigger direct-route failover.\n- Publishing is disabled by default. Enabling it requires separately provisioned publisher secrets, the shared state volume, reviewed Cloudflare Access routing and controlled provider acceptance.\n\nThe VPS is not the publication authority: Main independently validates the returned receipt and commits the canonical D1 ledger, owner mapping, public post index and feed revision.\n\n### Blogger video-feed ingestion

The worker reads public Blogger Atom feed metadata for a specific member-connected blog and returns candidate post IDs and metadata to Main for independent verification.

It must never:
- download, store, transcode, proxy, re-host or serve video bytes;
- accept arbitrary feed URLs or enumerate unrelated Blogger blogs;
- persist member Google/Blogger OAuth credentials or cookies. The publishing relay may receive a short-lived access token only in memory for one signed publish request; the separate journal may retain only opaque Main-encrypted refresh-token ciphertext for a bounded first-link replay.
- connect to PostgreSQL or become a product database;
- own identity, authorization, public feeds, federation, notifications or API routes;
- become necessary for login, publishing, ordinary feeds, federation or playback.

Main owns durable queue state in Cloudflare D1 and independently verifies each candidate against the member's connected blog and exact Blogger post. If this worker sleeps, fails or reaches quota, Main continues serving already verified content and defers only new discovery.

### Bounded D1 command-continuity journal

The separate `cmd/d1-journal` service is a restricted durability aid for three explicitly allowlisted operations:

- `reaction.set.v1`: desired Like/Unlike state, after Main authenticates the member and checks post visibility.
- `blogger.blogs.reconcile.v1`: either verified writable Blogger blog metadata for an existing grant, or an opaque Main-encrypted refresh-token ciphertext for first-time linking; Main revalidates the Google subject and re-discovers blog ownership before D1 persistence.
- `blogger.blog.sync.v1`: a verified member/blog reference that asks Main to re-fetch the canonical post data from that member's Blogger account after D1 recovers.

The journal never connects to D1, executes SQL, authenticates members, makes authorization decisions, stores plaintext OAuth credentials or post bodies, or accepts arbitrary mutations. A first-time Blogger grant may carry only Main-encrypted refresh-token ciphertext, which is opaque to the VPS and redacted after the Worker acknowledges the command. Main revalidates the actor, current Google grant, blog ownership and privacy before replay. It acknowledges only after the relevant D1 commit or synchronization succeeds.

The journal remains disabled by default. It binds to loopback by default; the root Compose may explicitly set `D1_JOURNAL_ALLOW_PRIVATE_NETWORK_BIND=true` to bind on the dedicated internal-only `d1-journal-private` Docker network. It has no published host port, and only the continuity gateway joins that network; the existing tunnel reaches the loopback-bound gateway, never the journal directly. The journal retains bounded state/body/record/lease limits, fsync-backed acceptance, idempotency, expiry and fail-closed admission when full. A private Access ingress route, secrets, VPS deployment, DNS or production activation still require separate approval and verification.

## Implementation

The worker lives in cmd/video-feed-ingest/:
- main.go implements a fixed-origin HTTPS Blogger feed reader, bounded candidate parser, HMAC-authenticated job API and metadata-only spool.
- main_test.go covers spool expiry and quotas, HMAC tampering/replay/timestamp checks, ID validation, feed parsing, metadata-only manifests and idempotent deletion.
- Dockerfile builds a minimal non-root container.
- The root Compose declares the bounded Blogger video-ingestion worker and disabled-by-default publishing relay, the separate D1 journal, a path-restricted continuity gateway and the existing outbound tunnel. The publishing lane has dedicated secrets and a separate persistent operation-state volume; the existing gateway routes `/v1/publish` to the worker without adding a public listener. The journal is not a general API service; its private ingress and production activation still require separate verification.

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
    go test -race ./cmd/video-feed-ingest/...\n    go test -race ./cmd/d1-journal/...

A passing repository CI run proves source-level and deterministic provider-fixture tests only. It does not prove that a VPS instance, private hostname, Cloudflare Access policy, HMAC secret or production ingestion schedule is deployed and healthy. Production enablement requires those items to be configured and independently checked; no production resources are changed by ordinary code work.
