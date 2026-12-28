# Bounded Blogger video-feed metadata worker

This is the only workload this repository may provide to the Blueski/Testagram platform: a small, optional Go worker that reads public Blogger Atom feed metadata for one explicitly connected member-owned blog and returns candidate post IDs and metadata to Main.

## Ownership and data flow

- Main (Trendyzima/blogger-and-GitHub-) owns identity, OAuth grants, blog ownership, authorization, durable D1 state, candidate verification, public video inventory, feeds and playback policy.
- Each member owns their Blogger blog. Blogger remains the durable publishing and media-binary origin.
- This worker reads feed metadata only. It never downloads, stores, proxies, transcodes or re-hosts video bytes.
- Main independently re-fetches the exact Blogger blog and post using that member's OAuth grant. A worker response is untrusted candidate metadata, never proof of ownership or publication.
- If the worker is unavailable, Main continues to serve verified D1 feed records and direct Blogger playback; only new discovery is deferred.

## Worker API

- GET /healthz: minimal liveness response.
- GET /readyz: verifies that the dedicated spool can be inspected safely and reports bounded usage only.
- POST /v1/jobs: HMAC-authenticated JSON with a stable job ID, numeric Blogger blog ID and optional ETag/Last-Modified validators.
- DELETE /v1/jobs/{job_id}: same HMAC authentication; deletes the manifest after Main has durably accepted candidate metadata.
- HMAC-SHA256 covers method, escaped path, timestamp, nonce and SHA-256 body digest in X-Testagram-* headers.
- Requests with stale timestamps, invalid MACs, reused nonces, unknown fields, arbitrary URLs or malformed IDs are rejected.
- Feed fetches are HTTPS-only to www.blogger.com; redirects, unbounded responses and arbitrary destinations are rejected.
- Repeated job IDs return the same cached manifest. Main revalidates every candidate.

## Bounded temporary spool

- Default ceiling: 10 MiB and 100 files; configure downward to match the actual provider quota.
- When a new manifest would exceed either ceiling, the worker evicts the oldest unexpired metadata manifest first (FIFO) until the new item fits. It never deletes Blogger posts or media. An evicted candidate can be rediscovered from the authoritative Blogger feed.
- `/readyz` stays ready while the spool is readable, even at its ceiling, because the next admitted job can trigger FIFO eviction. It becomes unavailable only when the spool cannot be inspected safely; this prevents Main from deadlocking dispatch merely because the temporary buffer is full.
- Maximum manifest: 256 KiB.
- Maximum retention: four hours; successful Main acknowledgment triggers immediate deletion. Expired entries are removed before admission and at startup / periodic cleanup.
- Cleanup runs at startup, before admission and every 15 minutes while awake.
- Spool directory mode 0700; files mode 0600; atomic writes and fail-closed quota admission.
- No media bytes, private post content, OAuth tokens, cookies or raw request bodies are persisted.
- The Cloudflare Tunnel container has a pinned multi-architecture image digest, read-only root, no Linux capabilities, 96 MiB memory cap, 0.25 CPU cap and no published host ports. It reads its token through a Compose secret file.

## Configuration

- TESTAGRAM_INGEST_HMAC_KEY: required, at least 32 random bytes.
- INGEST_LISTEN_ADDR: default 127.0.0.1:8788; never expose the worker directly to the public internet.
- INGEST_SPOOL_DIR: default /data/blueski-video-ingest/spool.
- INGEST_SPOOL_MAX_BYTES: default 10485760.
- INGEST_SPOOL_MAX_FILES: default 100.

The private origin must use HTTPS and Cloudflare Access; Main also signs every request with HMAC. The Cloudflare Tunnel connector reads its remotely-managed tunnel token from `/run/secrets/cloudflare_tunnel_token` and routes only `ingest.blueski.top` to `http://video-feed-ingest:8788` on the private Compose network. Configure a Cloudflare Access service-token policy for that hostname and give Main the matching Access client ID/secret. Keep the HMAC key in the Main Worker secret store and the worker's protected secret file, and keep the tunnel token in its protected secret file; never place either value in source, Compose YAML, Actions logs or client code.

## Persistent VPS spool preflight

The Compose bind mount defaults to `/data/blueski-video-ingest/spool` on the persistent `/data` volume. The HMAC key and Cloudflare Tunnel token files live under the same private worker root with restrictive permissions; they are mounted as read-only Compose secrets. This is only a temporary, bounded metadata staging buffer: Blogger remains the permanent store for posts and video bytes, and Main's D1 remains the durable index. The VPS must never become the canonical media archive or a mirror of Blogger. On pressure, oldest metadata is evicted first (FIFO); expired metadata is purged, and successful Main acknowledgments delete staged manifests immediately. No Blogger content is deleted by this cleanup.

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

These source tests do not prove that a VPS process, private DNS name, Cloudflare Access policy or production secrets are configured. Enablement remains optional and must be checked against actual provider quotas and current service health. Do not assume a free-tier provider will remain free or available indefinitely.


## Optional outbound ActivityPub relay (disabled by default)

The existing video-feed-ingest process can host a separate, bounded federation-relay code path on the same private ingest.blueski.top origin. This does not add a second general-purpose backend, public listener, database or permanent media store. The relay is disabled unless FEDERATION_RELAY_ENABLED=true.

The relay uses its own spool directory, /data/blueski-federation-relay/spool, separate from the Blogger video metadata spool. It accepts only the strict metadata-only relay job contract and enforces a maximum 15-minute TTL, 256 records and 64 MiB. FIFO eviction removes only the oldest job that has not crossed the durable delivery-start marker. A job with a remote POST started or a result waiting for Main's durable D1 acknowledgment is protected; if every retained entry is protected, new offers are rejected and Main's direct dispatcher remains authoritative. No ActivityPub body, remote inbox URL, actor key, member data, credentials or media bytes are written to this spool.

For each accepted job the relay retrieves a one-use execution envelope from Main, validates the exact job ID, delivery ID, attempt and 256-bit D1 fencing token, validates the HTTPS inbox destination against private/reserved addresses at connection time, and posts the Main-signed ActivityPub request without following redirects. The envelope and request body remain memory-only. A minimal result is written to the bounded spool before the acknowledgment is sent back to Main. The spool item is deleted only after Main confirms durable D1 acknowledgment; if that acknowledgment fails, the relay retries the acknowledgment without repeating the remote POST. Main includes the exact 90-second D1 lease deadline in the execution envelope. The relay refuses to begin a POST unless at least 25 seconds remain and bounds the outbound request context by that deadline; an expiring lease is acknowledged as a retry without sending. The VPS metadata TTL remains 15 minutes and is not an extension of Main's delivery authority. Main's D1 fencing lease is 90 seconds while the VPS metadata record has a 15-minute hard TTL, so a sleeping or stalled VPS cannot hold federation delivery indefinitely. The worker processes at most eight remote deliveries concurrently, tries the Main-signed legacy HTTP Signature first, and retries once with Main-signed RFC9421 headers only after HTTP 400/401. A process restart after the durable delivery-start marker reports an ambiguous retry to Main rather than repeating the remote POST.

Configuration when the Main routes and D1 migration are ready:

- FEDERATION_RELAY_ENABLED=true
- FEDERATION_RELAY_HMAC_KEY_FILE: mounted secret file containing a dedicated key of at least 32 bytes, different from TESTAGRAM_INGEST_HMAC_KEY_FILE
- FEDERATION_RELAY_ACCESS_CLIENT_ID_FILE and FEDERATION_RELAY_ACCESS_CLIENT_SECRET_FILE: mounted secret files containing dedicated Cloudflare Access service-token credentials authorized for the existing private ingress and Main API hosts
- The repository Compose deployment mounts these as file-backed Docker secrets; raw environment-variable fallback is reserved for controlled local testing.
- FEDERATION_RELAY_MAIN_URL=https://api.blueski.top
- FEDERATION_RELAY_SPOOL_HOST_DIR=/data/blueski-federation-relay/spool

Keep the relay disabled until the Main execution/ack routes and isolated D1 lease migration are applied and verified. When the VPS is suspended, unavailable, rejects an offer or loses its relay lease, Main remains responsible for direct ActivityPub delivery. The relay never becomes a Mastodon node or the source of truth.
