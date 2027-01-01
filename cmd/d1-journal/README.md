# Blueski D1 command journal

A purpose-built, bounded durable journal for three allowlisted operations: `reaction.set.v1` (Like/Unlike), `blogger.blogs.reconcile.v1` (verified member-owned Blogger blog discovery), and `blogger.blog.sync.v1` (a member/blog reference for Main to re-fetch canonical Blogger content after D1 recovers). It is not a product API, general SQL mirror, identity service, or alternate application backend.

## Protocol

- Main authenticates the member and performs the required ownership/privacy reads while D1 reads remain available.
- Main attempts the canonical D1 mutation or Blogger synchronization first.
- Only a specifically classified temporary D1 write-quota/capacity error may submit one of the three validated, operation-specific commands.
- Blogger reconciliation stores verified blog metadata or an opaque Main-encrypted refresh-token ciphertext for first-time linking; Blogger content sync stores only actor ID, verified Google subject and numeric blog ID. No post bodies or media enter the journal. First-time Blogger grant continuity may carry an AES-GCM refresh-token ciphertext created by Main; the VPS has no decryption key, and the ciphertext is erased from the journal record after applied/rejected acknowledgement.
- Journal requests require the distinct D1-journal HMAC-SHA256 key **and** the dedicated Cloudflare Access service-token pair in `CF-Access-Client-Id` and `CF-Access-Client-Secret`, plus a five-minute `X-Testagram-Timestamp` and a persisted one-use `X-Testagram-Nonce`. The signature binds method, exact path, timestamp, nonce and SHA-256 body digest. Stale timestamps, altered bodies, invalid signatures and replayed nonces are rejected.
- It fsyncs the bounded state file before returning HTTP 202.
- Main later leases commands, revalidates the actor, current Google grant, blog ownership and privacy, performs the canonical D1 mutation or re-fetches canonical content from the member-owned Blogger blog, and acknowledges only after the operation succeeds.
- The journal never connects to D1 and never executes SQL. Encrypted grant commands expire within 24 hours; terminal acknowledgements redact the ciphertext while retaining the non-secret command digest and status.
- Public snapshots are strictly public-only, integrity-checked and capped at 32 entries, 256 KiB per payload and five minutes TTL. They are not enabled until Main's privacy, deletion and moderation invalidation checks pass. The quota-signal endpoint accepts only classified daily D1 row-read or row-write exhaustion.

## Limits

- State JSON: 16 MiB maximum.
- Pending + retained command records: 1,000 maximum.
- Request body: 64 KiB maximum.
- Lease batch: 20 maximum; one active lease at a time; lease TTL two minutes.
- Commands expire within 24 hours; terminal records are retained for seven days.
- Nonces are persisted for ten minutes, capped at 2,000.
- State and lock files are private; the service refuses symlinks, broad permissions, corrupt state and concurrent process ownership.
- When full, it rejects new commands; it never silently drops accepted pending commands.

## Endpoints

- `GET /healthz`, `GET /readyz`
- `POST /v1/journal/commands`
- `POST /v1/journal/lease`
- `POST /v1/journal/ack`
- `POST /v1/continuity/public-snapshots/put`
- `POST /v1/continuity/public-snapshots/get`
- `POST /v1/continuity/quota-signal`

The service binds to loopback by default (`127.0.0.1:8791`). The root Compose may explicitly set `D1_JOURNAL_ALLOW_PRIVATE_NETWORK_BIND=true` to permit `0.0.0.0:8791` **only** inside the dedicated `d1-journal-private` internal Docker network. The journal has no published host port; only the continuity gateway joins that network. The existing tunnel reaches the gateway, never the journal directly. No new DNS hostname or public journal listener is introduced.

## Environment

- `D1_JOURNAL_STATE_PATH`: absolute path on a dedicated persistent volume.
- `D1_JOURNAL_HMAC_KEY_FILE`: protected file containing the distinct journal HMAC key (minimum 32 bytes).
- `D1_JOURNAL_ACCESS_CLIENT_ID_FILE` and `D1_JOURNAL_ACCESS_CLIENT_SECRET_FILE`: protected files containing the dedicated Cloudflare Access service-token pair. This pair must be different from the video-ingest and optional Federation relay credentials.
- `D1_JOURNAL_LISTEN_ADDR`: loopback host:port by default. Wildcard `0.0.0.0` is rejected unless `D1_JOURNAL_ALLOW_PRIVATE_NETWORK_BIND=true` is explicitly set for the isolated Compose network.

## Build and test

    go test -race ./cmd/d1-journal
    docker build -f cmd/d1-journal/Dockerfile -t blueski-d1-journal:local .

The root Compose declares this bounded service, but that declaration is not evidence of live deployment. The service remains inactive until the VPS disk, memory, CPU, persistent state directory, separate Access service-token pair, one-use nonce replay protection and private named-tunnel ingress route are reviewed and verified.
