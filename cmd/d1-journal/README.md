# Blueski D1 command journal

A purpose-built, bounded durable journal for two allowlisted operations: `reaction.set.v1` (Like/Unlike) and `blogger.blogs.reconcile.v1` (verified member-owned Blogger blog metadata reconciliation). It is not a product API, general SQL mirror, identity service, or alternate application backend.

## Protocol

- The Cloudflare Worker authenticates the member and checks post visibility while D1 reads remain available.
- It attempts the canonical D1 mutation first.
- Only a specifically classified temporary D1 write-quota/capacity error may submit the validated desired reaction state to this journal.
- The journal validates an HMAC-SHA256 request signature over method, path, timestamp, nonce and exact body digest; rejects stale timestamps and replayed nonces.
- It fsyncs the bounded state file before returning HTTP 202.
- The Worker later leases commands, revalidates actor/post/block/private-account state, applies the idempotent desired state to D1, and acknowledges only after the D1 transaction succeeds.
- The journal never connects to D1 and never executes SQL. For Blogger reconciliation it stores only the verified Google subject and a bounded list of blog IDs, display names, URLs and writable roles; it never stores OAuth tokens, post bodies or media.

## Limits

- State JSON: 1 MiB maximum.
- Pending + retained command records: 1,000 maximum.
- Request body: 64 KiB maximum; Main independently caps a command at 60 KiB.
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

Commands are schema-validated by operation, command ID and payload digest are immutable, and duplicate submissions return the original durable record. The service binds only to loopback (default `127.0.0.1:8791`). It must be exposed only through a separately reviewed authenticated private ingress route. No DNS, tunnel or production route is configured by this source change.

## Environment

- `D1_JOURNAL_STATE_PATH`: absolute path on a dedicated persistent volume.
- `D1_JOURNAL_HMAC_KEY`: independent random secret, minimum 32 bytes.
- `D1_JOURNAL_LISTEN_ADDR`: literal loopback host:port only.

## Build and test

    go test -race ./cmd/d1-journal
    docker build -f cmd/d1-journal/Dockerfile -t blueski-d1-journal:local .

The root production Compose remains unchanged until the VPS disk, memory, CPU and private ingress route are reviewed. This service is source-only until deployment is separately approved.
