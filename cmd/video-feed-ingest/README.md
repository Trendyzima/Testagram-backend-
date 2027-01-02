# Bounded Blogger publishing relay and video-feed metadata worker

This repository provides two narrowly scoped workloads to the Blueski/Testagram platform: (1) optional discovery of public Blogger video-feed metadata for Main to verify, and (2) the signed Route 1 hybrid Blogger publishing relay, which is required for Route 1 but remains opt-in until private configuration and acceptance are complete. It is not a general-purpose backend, public product API, identity authority, canonical database, or permanent media origin.

## Ownership and data flow

- Main (Trendyzima/blogger-and-GitHub-) owns identity, OAuth grants, blog ownership, authorization, durable D1 state, candidate verification, public video inventory, feeds and playback policy.
- Each member owns their Blogger blog. Blogger remains the durable publishing and media-binary origin.
- The video-ingestion lane reads public feed metadata only. It never downloads, stores, proxies, transcodes or re-hosts video bytes; Main re-fetches and verifies every candidate.
- The publishing lane accepts only a signed Main-originated request for an exact numeric blog ID already selected and ownership-verified by Main. The VPS cannot authenticate a member, choose a blog, change ownership, or write D1.
- Each member publishes to their own connected Blogger blog. Blogger remains the durable post and media origin; Main remains the canonical identity, authorization, publication ledger, feed and moderation authority.
- Route 1 is Blueski Web/Flutter -> Main/Cloudflare -> signed Instabox VPS relay -> the member's Blogger blog. Route 2 is the independent client -> Google identity/Blogger OAuth -> that same member-owned Blogger API. Route 2 does not depend on this VPS.
- Both routes use the same operation key in Blogger `customMetaData.blueskiPublishKey` and the Main-owned publication ledger. A relay-capacity failure before provider contact may hand off to Route 2; a Blogger-provider quota response is shared by both routes; an ambiguous provider result must be reconciled and never blindly inserted again.
- Publish access tokens and post bodies are transient request data. They are never written to the spool, durable publish-state files, logs or telemetry. The persistent publish state contains only bounded hashes and the minimal terminal Blogger receipt needed to recover the same operation after restart.
- If this worker is unavailable, Route 2 remains independently usable, Main continues to serve verified feed records, and only Route 1/new video discovery is deferred.

## Worker API

- GET /healthz: minimal liveness response.
- GET /readyz: verifies that the dedicated spool can be inspected safely and reports bounded usage only.
- POST /v1/jobs: Cloudflare Access service-token-authenticated JSON with a stable job ID, numeric Blogger blog ID and optional ETag/Last-Modified validators.
- DELETE /v1/jobs/{job_id}: same Access service-token authentication; deletes the manifest after Main has durably accepted candidate metadata.
- POST /v1/publish: Route 1 publishing endpoint. It is absent unless `BLOGGER_PUBLISH_RELAY_ENABLED=true` and the dedicated publishing credentials/state directory pass startup validation. Route 1 requires this relay; Route 2 is the separate direct client-to-Blogger path. It accepts the exact Main-verified blog ID, short-lived access token, stable operation key, bounded post payload and optional Main-verified source draft ID.
- The publish endpoint requires its own Cloudflare Access service-token pair and `BLOGGER_PUBLISH_HMAC_KEY`; these must be distinct from video ingestion, D1 journal and Federation credentials. Main signs the exact method, path, timestamp, one-use nonce and request-body digest.
- Before an insert, the relay completes a paginated Blogger duplicate scan using the shared operation key and its marker label/custom metadata. One match is reconciled; multiple matches or an incomplete scan fail closed. A durable operation claim prevents a restart or lost response from issuing a second insert when Blogger's outcome is uncertain.
- Responses distinguish relay-capacity rejection (`failureStage=relay`) from Blogger-provider rejection (`failureStage=provider`). Only the former, when confirmed pre-provider, is eligible for Route 2 handoff. Blogger 429/quota is shared and cannot be bypassed by changing transport.
- Main sends the dedicated Cloudflare Access client ID/secret headers plus a fresh timestamp, one-use nonce and HMAC-SHA256 signature. The signature binds the uppercase method, exact URL path, timestamp, nonce and SHA-256 digest of the exact request body using the separately scoped VIDEO_INGEST_HMAC_KEY. The worker validates the Access pair and signature, rejects stale timestamps, altered bodies and reused nonces, and rejects unknown fields, arbitrary URLs and malformed IDs.
- Feed fetches are HTTPS-only to www.blogger.com; redirects, unbounded responses and arbitrary destinations are rejected.
- Repeated job IDs return the same cached manifest. Main revalidates every candidate.

## Route 1 — hybrid publishing configuration

The relay is deliberately disabled by default. To prepare it, provision a dedicated persistent state directory and three dedicated secret files on the VPS, then configure the matching Main Worker bindings. Do not copy values from the video-ingestion, D1-journal or Federation services.

- `BLOGGER_PUBLISH_RELAY_ENABLED=false` by default; set exactly `true` only after the complete private path is ready.
- `BLOGGER_PUBLISH_STATE_DIR`: persistent bounded operation-receipt directory; Compose mounts it separately from the video metadata spool.
- `BLOGGER_PUBLISH_ACCESS_CLIENT_ID_FILE` and `BLOGGER_PUBLISH_ACCESS_CLIENT_SECRET_FILE`: dedicated Cloudflare Access service-token files.
- `BLOGGER_PUBLISH_HMAC_KEY_FILE`: dedicated random HMAC-SHA256 key of at least 32 bytes.
- Compose host-path variables: `BLOGGER_PUBLISH_ACCESS_CLIENT_ID_HOST_FILE`, `BLOGGER_PUBLISH_ACCESS_CLIENT_SECRET_HOST_FILE`, `BLOGGER_PUBLISH_HMAC_KEY_HOST_FILE` and `BLOGGER_PUBLISH_STATE_HOST_DIR`.
- Main must use the matching `BLOGGER_PUBLISH_VPS_URL`, Access client ID/secret and HMAC key. Its publish credentials must be separate from `VIDEO_INGEST_*`, `D1_JOURNAL_*` and Federation credentials.
- The existing private `ingest.blueski.top` Access application/tunnel must route `POST /v1/publish` to the existing video-feed-ingest service and authorize the dedicated publish service token. Do not create a second public listener or a second tunnel origin.

The VPS persists no access token, cookie, post body or media bytes. Its operation state is for restart-safe deduplication only; Main's D1 ledger remains canonical. Route 2 is independently implemented in the browser and Flutter clients and calls Blogger directly after Google identity verification plus the Blogger OAuth scope. Both routes retain the same operation key. Production activation still requires matching secret/configuration evidence and a controlled Blogger-account acceptance test; source code and green CI do not prove that the relay is live.

## Bounded temporary spool

- Default ceiling: 10 MiB and 100 files; configure downward to match the actual provider quota.
- The worker never evicts an unexpired accepted manifest. At elevated spool pressure it pauses new admission and returns a bounded retry response; accepted manifests remain retrievable and drainable by Main until acknowledgment or expiry. A rejected candidate can be rediscovered from the authoritative Blogger feed.
- `/readyz` reports `ready`, `drain_ready`, `accepting_new_jobs` and the highest byte/file pressure tier independently. It stays drain-ready while accepted manifests can be read, even when new admission is paused; it becomes unavailable only when the spool cannot be inspected safely.
- Maximum manifest: 256 KiB.
- Maximum retention: four hours; successful Main acknowledgment triggers immediate deletion. Expired entries are removed before admission and at startup / periodic cleanup.
- Cleanup runs at startup, before admission and every 15 minutes while awake.
- Spool directory mode 0700; files mode 0600; atomic writes and fail-closed quota admission.
- No media bytes, private post content, OAuth tokens, cookies or raw request bodies are persisted.
- The Cloudflare Tunnel container has a pinned multi-architecture image digest, read-only root, no Linux capabilities, 96 MiB memory cap, 0.25 CPU cap and no published host ports. It reads its token through a Compose secret file.

## Configuration

- VIDEO_INGEST_ACCESS_CLIENT_ID and VIDEO_INGEST_ACCESS_CLIENT_SECRET: required, dedicated Cloudflare Access service-token credentials; file-backed variants are supported.
- VIDEO_INGEST_HMAC_KEY / VIDEO_INGEST_HMAC_KEY_FILE: required, distinct video-ingest HMAC-SHA256 signing key (minimum 32 bytes); the Worker secret and VPS protected file must contain the same key. It must not be reused by the D1 journal or optional Federation relay.
- INGEST_LISTEN_ADDR: default 127.0.0.1:8788; never expose the worker directly to the public internet.
- INGEST_SPOOL_DIR: default /data/blueski-video-ingest/spool.
- INGEST_SPOOL_MAX_BYTES: default 10485760.
- INGEST_SPOOL_MAX_FILES: default 100.

The private origin must use HTTPS and Cloudflare Access. Main sends the dedicated Access service-token pair plus the HMAC-SHA256 signature over the exact request; the worker validates both authentication layers and rejects stale, altered or replayed requests. The named Cloudflare Tunnel routes only `ingest.blueski.top` to `http://video-feed-ingest:8788` on the private Compose network. The connector uses a tunnel UUID plus a tunnel-scoped credentials JSON file mounted at `/run/secrets/cloudflare_tunnel_credentials`, with an explicit local ingress config mapping `ingest.blueski.top` to the private gateway. It does not use a tunnel-token environment variable. The JSON must belong to the existing tunnel UUID currently routed to `ingest.blueski.top`; do not deploy until that matching credential is available. Configure the `ingest.blueski.top` Access application to accept both separately scoped service tokens: the video-ingest pair for `/v1/jobs` and the D1-journal pair for `/v1/continuity/*`. Give Main the matching pair for each service. The video-ingest HMAC key is mandatory and distinct from the D1-journal and optional Federation relay HMAC keys.

## Persistent VPS spool preflight

The Compose bind mount defaults to `/data/blueski-video-ingest/spool` on the persistent `/data` volume. The Cloudflare Access service-token files and named-tunnel credentials JSON live under the private worker root with restrictive permissions; they are mounted as read-only Compose secrets. This is only a temporary, bounded metadata staging buffer: Blogger remains the permanent store for posts and video bytes, and Main's D1 remains the durable index. The VPS must never become the canonical media archive or a mirror of Blogger. On pressure, new admission is paused without evicting accepted unexpired manifests; expired metadata is purged, and successful Main acknowledgments delete staged manifests immediately. No Blogger content is deleted by this cleanup.

InstaBox's machine-exec API runs as an unprivileged account. The preflight therefore does not require root, does not call `chown`, and never changes ownership of an existing VPS path. It verifies that `/data` is mounted, checks free space and symlinks, and prepares only the dedicated spool under the existing execution user's ownership with mode 0700. Compose passes that same verified UID/GID to the isolated container, which remains non-root with all Linux capabilities dropped. If the existing worker directory is not owned by the execution user, the preflight fails closed instead of changing existing data.

## Container

The repository-root docker-compose.yml contains exactly two isolated services: this metadata-only worker and a pinned, outbound-only Cloudflare Tunnel connector. It contains no historical API, PostgreSQL, MinIO or permanent media service. Build locally with:

    go test ./...
    docker build -f cmd/video-feed-ingest/Dockerfile -t blueski-video-feed-ingest:local .

The image defaults to UID/GID 10001, has no shell or database client, and contains only the statically linked worker. On InstaBox, Compose overrides the image's default UID/GID with the verified owner of the dedicated 0700 spool; this is still an unprivileged identity and avoids changing persistent host ownership. Production builds should use GitHub-hosted runners. The service binds to host loopback only and requires a private HTTPS access path. Apply provider-level CPU, RAM, byte, inode and egress limits in addition to the application quotas.

## Cloudflare Tunnel routing

The remotely-managed Cloudflare Tunnel must have one published application route:

- Hostname: `ingest.blueski.top`
- Service: `http://video-feed-ingest:8788`
- Catch-all: HTTP 404
- Access: require the dedicated Cloudflare Access service token used by Main
- Public origin port: none; the only host binding is loopback for local diagnostics

The tunnel token is mounted as a Docker secret, not passed in command-line arguments or environment variables. Both the worker and tunnel run as the unprivileged owner of the dedicated spool so each can read its own mode-0400 secret file without broadening host permissions. The Compose image is pinned to the official Cloudflare `cloudflared` multi-architecture digest. Cloudflare documents token-file operation for remotely managed tunnels from version 2025.4.0 onward; the pinned image is newer than that minimum.

## Enablement evidence

Main's signed dispatch, manifest validation, candidate queue, exact Blogger ownership/post verification and authenticated acknowledgment are implemented in worker/video-ingest-vps.ts and worker/index.ts, with tests in tool/test_vps_video_ingestion.mjs. The Go worker's protocol and cleanup are tested in main_test.go.

These source tests do not prove that a VPS process, private DNS name, Cloudflare Access policy or production secrets are configured. The VPS relay is required for Route 1, but production activation remains gated on private configuration, real member-owned Blogger acceptance and current service health. Route 2 remains independent of the VPS. Do not assume a free-tier provider will remain free or available indefinitely.


## Optional outbound ActivityPub relay (disabled by default)

The existing video-feed-ingest process can host a separate, bounded federation-relay code path on the same private ingest.blueski.top origin. This does not add a second general-purpose backend, public listener, database or permanent media store. The relay is disabled unless FEDERATION_RELAY_ENABLED=true.

The relay uses its own spool directory, /data/blueski-federation-relay/spool, separate from the Blogger video metadata spool. It accepts only the strict metadata-only relay job contract and enforces a maximum 15-minute TTL, 256 records and 64 MiB. Oldest records are evicted first under pressure. No ActivityPub body, remote inbox URL, actor key, member data, credentials or media bytes are written to this spool.

For each accepted job the relay retrieves a one-use execution envelope from Main, validates the exact job ID, delivery ID, attempt and 256-bit D1 fencing token, validates the HTTPS inbox destination against private/reserved addresses at connection time, and posts the Main-signed ActivityPub request without following redirects. The envelope and request body remain memory-only. A minimal result is written to the bounded spool before the acknowledgment is sent back to Main. The spool item is deleted only after Main confirms durable D1 acknowledgment; if that acknowledgment fails, the relay retries the acknowledgment without repeating the remote POST. Main includes the exact 90-second D1 lease deadline in the execution envelope. The relay refuses to begin a POST unless at least 25 seconds remain and bounds the outbound request context by that deadline; an expiring lease is acknowledged as a retry without sending. The VPS metadata TTL remains 15 minutes and is not an extension of Main's delivery authority.

Configuration when the Main routes and D1 migration are ready:

- FEDERATION_RELAY_ENABLED=true
- FEDERATION_RELAY_HMAC_KEY_FILE: mounted secret file containing a dedicated key of at least 32 bytes
- FEDERATION_RELAY_ACCESS_CLIENT_ID_FILE and FEDERATION_RELAY_ACCESS_CLIENT_SECRET_FILE: mounted secret files containing dedicated Cloudflare Access service-token credentials authorized for the existing private ingress and Main API hosts
- The repository Compose deployment mounts these as file-backed Docker secrets; raw environment-variable fallback is reserved for controlled local testing.
- FEDERATION_RELAY_MAIN_URL=https://api.blueski.top
- FEDERATION_RELAY_SPOOL_HOST_DIR=/data/blueski-federation-relay/spool

Keep the relay disabled until the Main execution/ack routes and isolated D1 lease migration are applied and verified. When the VPS is suspended, unavailable, rejects an offer or loses its relay lease, Main remains responsible for direct ActivityPub delivery. The relay never becomes a Mastodon node or the source of truth. Keep FEDERATION_RELAY_ENABLED=false until Main's production D1 migration, Worker route secrets and matching Access policy are independently applied and verified.

## Required Backend repository configuration

Configure these Actions secrets in the Backend repository, matching the dedicated pairs already used by the Main Worker:

- `VIDEO_INGEST_ACCESS_CLIENT_ID`
- `VIDEO_INGEST_ACCESS_CLIENT_SECRET`
- `D1_JOURNAL_ACCESS_CLIENT_ID`
- `D1_JOURNAL_ACCESS_CLIENT_SECRET`
- `CLOUDFLARE_TUNNEL_CREDENTIALS_JSON` (the tunnel-scoped credentials JSON for the existing `ingest.blueski.top` tunnel, not a broad tunnel token)

Configure the Actions variable `CLOUDFLARE_TUNNEL_ID` to the UUID inside that JSON. The wake workflow validates that the IDs match before transferring the credentials. The former `VIDEO_INGEST_HMAC_KEY`, `D1_JOURNAL_HMAC_KEY` and `CLOUDFLARE_TUNNEL_TOKEN` are no longer consumed by the active stack.
