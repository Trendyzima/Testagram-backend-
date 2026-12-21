# VPS video-feed metadata ingestion worker

This directory is the only VPS workload permitted for Testagram. It is a small, stateless Go worker that reads public Blogger Atom feed metadata for a specific member-connected blog and returns candidate post IDs/metadata to Main for independent verification.

## Hard boundaries

- Cloudflare Main Worker/D1 owns identity, blog ownership, authorization, durable jobs, verification, public video inventory, feed pagination and playback policy.
- Blogger remains the member-owned durable publishing and binary media origin.
- This worker never downloads or stores video bytes, never proxies playback, never transcodes, never runs HLS/DASH, never stores OAuth credentials and never connects to PostgreSQL.
- The VPS is not a federation runtime. Federation endpoints, actor keys, inbox/outbox, remote fetch and delivery remain on Main/Cloudflare.
- The worker is metadata-only and uses a fixed Blogger feed origin. Callers cannot submit arbitrary URLs.

## API contract

- `GET /healthz` returns only a minimal liveness response.
- `POST /v1/jobs` accepts a signed JSON body containing a stable job ID and numeric Blogger blog ID.
- `DELETE /v1/jobs/{job_id}` requires the same HMAC authentication and immediately deletes a manifest after Main confirms durable acknowledgment.
- Authentication uses HMAC-SHA256 over method, escaped path, timestamp, nonce and SHA-256 body digest in the `X-Testagram-*` headers.
- Timestamps outside five minutes, invalid MACs, reused nonces, unknown fields, arbitrary URLs and malformed IDs are rejected.
- The feed fetch is HTTPS-only to `www.blogger.com`, redirects are rejected, timeouts and response bytes are bounded, and only metadata is returned. Main may pass persisted ETag/Last-Modified validators; the worker uses conditional requests and returns updated validators so unchanged feeds avoid repeated transfer.
- Repeating a job ID returns the cached manifest; Main must still revalidate every candidate against its own connected-blog ownership and exact Blogger post.
- The worker returns at most 20 candidates and does not write to Main's database.

## Temporary spool

- Default spool ceiling: 10 MiB and 100 files (configurable downward; configure only after measuring the provider's disk/inode budget).
- Maximum manifest size: 256 KiB.
- Maximum retention: four hours; Main must call the authenticated DELETE endpoint immediately after durable D1 acknowledgment. Expiry remains the crash-safe upper bound.
- Cleanup runs at startup, before admission, and every 15 minutes.
- Spool directory mode is 0700, files are 0600, writes are atomic and quota admission fails closed.
- No video binary, private post, token, cookie or raw request body is persisted.

## Configuration

- `TESTAGRAM_INGEST_HMAC_KEY`: required, at least 32 random bytes.
- `INGEST_LISTEN_ADDR`: default `127.0.0.1:8788`; expose only through an authenticated Cloudflare Tunnel/Access service path or another HTTPS-only private origin.
- `INGEST_SPOOL_DIR`: default `/var/lib/testagram-video-ingest/spool`.
- `INGEST_SPOOL_MAX_BYTES`: default `10485760`.
- `INGEST_SPOOL_MAX_FILES`: default `100`.

## Isolated VPS container

The repository-root `docker-compose.yml` now contains only this worker. The previous PostgreSQL/API development stack is preserved at `archive/retired-vps/docker-compose.legacy.yml` for forensic review and must not be started on the VPS.

- Build the minimal image with `docker build -f cmd/video-feed-ingest/Dockerfile -t testagram-video-feed-ingest:local .`; production builds should be performed on GitHub-hosted runners, not on the free-tier VPS.
- The image runs as UID/GID 10001, has no shell or database client, and contains only the statically linked Go worker.
- Set `VIDEO_INGEST_IMAGE` to the immutable GHCR digest produced by the manual image-release workflow.
- Set `TESTAGRAM_INGEST_HMAC_KEY_FILE` to a host path containing at least 32 raw random bytes. The file must be readable by UID/GID 10001 and mode 0400; do not put the key in Compose YAML or source control.
- Before starting Compose, create `INGEST_SPOOL_HOST_DIR` as a dedicated directory owned by UID/GID 10001 with mode 0700 (for example, provision `/var/lib/testagram-video-ingest/spool` through the provider's authorized host-management method). Do not let Docker create it as root. Place it on a quota-controlled filesystem. The application enforces a 10 MiB default byte ceiling and 100-file ceiling; also apply a host filesystem/project quota and reserve at least 25% OS headroom.
- The service binds only to host loopback `127.0.0.1:8788`. Put an authenticated Cloudflare Tunnel/Access service in front of it; do not publish the port publicly.
- Container limits are 256 MiB RAM, 0.50 CPU, 32 PIDs, read-only root filesystem, no Linux capabilities, bounded JSON logs and a 16 MiB temporary filesystem.

The Compose file does not stop or remove any previously running legacy containers or volumes. Perform a separately reviewed read-only VPS inventory and data/role reconciliation before retiring any old process. Never run `docker compose down -v`, `docker volume prune` or broad Docker cleanup as part of this migration.

Run locally with `go run ./cmd/video-feed-ingest`. Do not add this binary to the legacy full-stack Docker image or deploy the old Go/PostgreSQL API alongside it.

## Rollout status

This worker is not production-enabled by this source addition alone. Main must first implement the signed dispatch contract and independently verify candidate ownership/post/media data; then run integration tests and a controlled one-blog canary. If the VPS is unavailable, Main must continue serving its last verified D1 feed data and defer new ingestion.
