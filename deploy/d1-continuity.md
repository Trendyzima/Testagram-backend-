# D1 continuity VPS deployment

This is a bounded continuity sidecar, not a replacement database or a general API.

## Scope

- Only the registered `reaction.set.v1`, `blogger.blogs.reconcile.v1` and `blogger.blog.sync.v1` operations are journaled; each has a distinct validation and Main-owned replay path. Blogger reconciliation may carry verified blog metadata or a Main-encrypted refresh-token ciphertext for first-time linking. Blogger sync commands contain only the actor ID, verified Google subject and numeric blog ID; Main re-fetches canonical content from the member-owned Blogger blog.
- The VPS journal persists a command before returning HTTP 202.
- D1 journal and video-ingest requests require separate Cloudflare Access service-token pairs (`CF-Access-Client-Id` and `CF-Access-Client-Secret`), a fresh timestamp, a one-use nonce and a required HMAC-SHA256 signature bound to method, exact path, timestamp, nonce and exact request-body SHA-256. D1 journal and video-ingest use separate keys (`D1_JOURNAL_HMAC_KEY` and `VIDEO_INGEST_HMAC_KEY`); neither key is shared with the other service or the optional Federation relay.
- The optional Federation relay retains its own distinct HMAC-SHA256 key and its own separate Cloudflare Access service-token pair; it must never reuse either service's Access credentials.
- D1 read and write exhaustion are tracked independently in a separate aggregate quota-state file.
- The existing video-ingest service remains the fallback target for all non-continuity paths.
- No authentication, ownership, payment or private-community decision is delegated to the VPS.

The journal currently has a 1,000-command bound, a 16 MiB state-file bound, a 24-hour command lifetime and seven-day terminal-record retention. Capacity exhaustion returns an error; it must never evict pending accepted commands.

## Required credentials and secret ownership

Provision these through each provider's secret manager; never paste secret values into a PR, issue, workflow log or chat.

| Owner | Secret / setting | Purpose |
|---|---|---|
| Main repository Actions secret, staged to Main Worker | `BLUESKI_ACTIONS_WEBHOOK_TOKEN` | GitHub repository-dispatch authentication to this Backend repository. Use a narrowly scoped token with repository Contents: write permission, and an expiry/rotation policy. The Worker deploy workflow preserves the existing value and only stages a missing binding during explicitly approved secret sync. |
| Main Worker + Backend Actions | `D1_JOURNAL_ACCESS_CLIENT_ID`, `D1_JOURNAL_ACCESS_CLIENT_SECRET` | Dedicated Cloudflare Access service-token pair for the private journal endpoint. |
| Main Worker + Backend Actions | `D1_JOURNAL_HMAC_KEY`, `D1_JOURNAL_HMAC_KEY_FILE` | Distinct HMAC-SHA256 signing key for D1 journal requests; Worker secret and VPS protected file must match. |
| Main Worker + Backend Actions | `VIDEO_INGEST_HMAC_KEY`, `VIDEO_INGEST_HMAC_KEY_FILE` | Separate HMAC-SHA256 signing key for video-ingest requests; never reuse the D1 journal or Federation relay key. |
| Main Worker + Backend Actions | `VIDEO_INGEST_ACCESS_CLIENT_ID`, `VIDEO_INGEST_ACCESS_CLIENT_SECRET` | Separate Cloudflare Access service-token pair for private video-ingest requests. |
| Backend Actions + VPS | `CLOUDFLARE_TUNNEL_ID` | Non-secret UUID of the existing named outbound tunnel. |
| Backend Actions + VPS | `CLOUDFLARE_TUNNEL_CONFIG_FILE`, `CLOUDFLARE_TUNNEL_CREDENTIALS_FILE` | Protected cloudflared YAML configuration and matching named-tunnel credentials JSON file; these replace the retired tunnel-token environment variable. |
| Backend Actions | `INSTABOX_API_KEY` | Provider machine wake and lifecycle API authentication. |
| Main Worker + Backend Actions | `VIDEO_INGEST_ACCESS_CLIENT_ID`, `VIDEO_INGEST_ACCESS_CLIENT_SECRET` | Existing Access service-token pair for private ingress. |
| Main Worker | `D1_JOURNAL_ACCESS_CLIENT_ID`, `D1_JOURNAL_ACCESS_CLIENT_SECRET` | Access service-token pair for the journal endpoint. |
| Backend Actions (only when relay is explicitly enabled) | `FEDERATION_RELAY_HMAC_KEY`, `FEDERATION_RELAY_ACCESS_CLIENT_ID`, `FEDERATION_RELAY_ACCESS_CLIENT_SECRET` | Separate relay credentials; never reuse video-ingest or journal keys. |

The Backend wake workflow also uses `vars.INSTABOX_MACHINE_NAME` (defaults to `lucky-tiger-0935`) and `vars.FEDERATION_RELAY_ENABLED` (defaults to false). GHCR image pulls use the workflow's read-only `GITHUB_TOKEN`.

The journal and video-ingest Access credentials and HMAC keys must be distinct from one another. The optional Federation relay must have its own HMAC key and its own Access pair, distinct from both services. The named tunnel's credentials JSON is separate from all Access credentials. Do not overwrite existing credentials or rotate an existing encryption root as part of this deployment. The GitHub integration used for repository code and CI cannot create or inspect Actions secret values; provisioning must happen through the repository's approved secret-management path. Only secret names and configuration status should be reported.

## Required VPS preparation

1. Set `VIDEO_INGEST_IMAGE` to the already-approved immutable GHCR image reference.
2. Keep the existing `INGEST_UID`, `INGEST_GID`, spool paths and federation relay settings unchanged. Preserve the existing named tunnel ID, hostname and ingress destination; do not create a second tunnel.
3. Prepare `D1_JOURNAL_STATE_HOST_DIR` (default `/data/blueski-d1-journal`) as a persistent directory owned by the exact `D1_JOURNAL_UID:D1_JOURNAL_GID` configured for the journal container, with mode 0700. The wake workflow derives both values from the unprivileged InstaBox execution identity and uses the same identity when preparing the directory; CI uses 10002:10002 as its isolated fixture. The container intentionally does not chown host storage.
   The public snapshot file is stored separately at `D1_PUBLIC_SNAPSHOT_STATE_PATH=/var/lib/blueski-d1-journal/public-snapshots.json`; it shares the dedicated persistent directory but never shares or rewrites the journal command-state file.
4. Provide `D1_JOURNAL_ACCESS_CLIENT_ID_FILE` and `D1_JOURNAL_ACCESS_CLIENT_SECRET_FILE` as protected files for the journal service-token pair, plus `D1_JOURNAL_HMAC_KEY_FILE` for its separate HMAC key. Provide `VIDEO_INGEST_ACCESS_CLIENT_ID_FILE`, `VIDEO_INGEST_ACCESS_CLIENT_SECRET_FILE` and `VIDEO_INGEST_HMAC_KEY_FILE` as a separate protected pair and signing key for video ingestion. Ensure the host files are readable only by the intended container identities (for example owner-specific mode 0400); local file-backed Compose secrets inherit host-file permissions.
5. Provide `CLOUDFLARE_TUNNEL_ID`, `CLOUDFLARE_TUNNEL_CONFIG_FILE` and `CLOUDFLARE_TUNNEL_CREDENTIALS_FILE`. The YAML config and credentials JSON must describe the same existing named tunnel and route only to the approved gateway. The tunnel ID is an identifier, not a secret; the credentials JSON is sensitive.
6. Confirm the Worker has the matching Access service-token values and distinct `D1_JOURNAL_HMAC_KEY` / `VIDEO_INGEST_HMAC_KEY` secrets, and the existing `D1_JOURNAL_URL=https://ingest.blueski.top/` configuration. Do not enable the Worker flag until ingress is verified.

## Gateway and tunnel compatibility

Compose retains the `video-feed-ingest` service name, the `testagram-video-feed-ingest` container name and port 8788 for the existing tunnel target. The gateway forwards only `/v1/journal/*` and `/v1/continuity/*` to the private journal container. Other paths go to the existing video-ingest image, now listening privately on port 8789.

Before applying this Compose change, independently verify that the remotely configured tunnel origin points to either `video-feed-ingest:8788` or `testagram-video-feed-ingest:8788`. This repository change cannot inspect or change remote tunnel routing. If the current origin uses a different service name or port, stop and reconcile that route first; do not change DNS or public hostnames.

## Staged deployment checks

Run from the repository root on the VPS after preparing the protected files and persistent directory:

```sh
docker compose config
docker compose build d1-journal video-feed-ingest
docker compose up -d d1-journal video-feed-ingest-app video-feed-ingest
```

Check the journal and gateway locally before enabling Worker fallback. The journal listens only on the Compose network; no host port is published for port 8791. The gateway's host binding remains loopback-only at 127.0.0.1:8788. Keep the existing tunnel service-token policy and verify the public hostname route separately.

Only after the ingress path, Access service-token authentication, nonce replay protection and durable restart behavior are verified should the Worker be configured with `D1_JOURNAL_ENABLED=true`. Never use a production D1 write or migration as a deployment probe.

## Current limitations

- The Worker now stores short-lived, public-only feed snapshots after successful public-feed reads and attempts an exact-page snapshot lookup after a classified D1 daily read-limit failure. The VPS snapshot store is separate from the journal file, capped at 32 entries and 7 MiB of payload, with a five-minute maximum TTL and LRU eviction among disposable snapshots only. A page is snapshot-eligible only when it has at most 100 entries and fits the 256 KiB payload bound. A cache miss or unavailable VPS still fails closed; this path requires production credential provisioning and end-to-end verification.
- Reaction state, verified Blogger blog reconciliation and bounded Blogger content-sync references use the journal. All other write operations remain fail-closed until separately allowlisted, authenticated, idempotent and tested.
- The VPS accepts authenticated quota signals and persists resource-specific takeover state. A remotely callable recovery/failback workflow is not yet wired.
- Replay still runs from the Worker scheduled replay path; full failure-injection and end-to-end VPS restart/replay verification remain required.
- This document describes staged deployment instructions. It is not evidence that the VPS has been changed or that the new services are already running.

## Free-tier capacity governor

The VPS is a bounded shock absorber, not extra free database capacity. Keep provider budgets and local container/storage limits separate:

- **D1:** the Worker classifies exact daily row-read and row-write exhaustion independently. Read and write lifecycle states remain isolated. The quota controller uses warning/critical policy thresholds (70%/90%) only when supplied with fresh usage evidence; estimated or stale counters are advisory/unknown and cannot authorize takeover or failback. A hard-limit error can activate only the exact named resource.
- **At warning (70%):** defer optional Blogger/YouTube discovery, metadata backfills and nonessential refreshes; coalesce duplicate jobs and avoid increasing concurrency.
- **At critical (90%):** pause nonessential background writes and scans, reduce scheduled batches, lengthen refresh cadence and preserve capacity for interactive, security and account-critical primary operations.
- **At hard exhaustion:** do not retry the exhausted D1 resource in a loop. Only the three explicitly allowlisted journal operations are accepted on VPS for row-write exhaustion; Blogger content-sync commands contain no post bodies or media. Read exhaustion is signalled and recorded. A bounded public-only snapshot fallback exists in code but remains disabled until production Access credentials, privacy/deletion invalidation and end-to-end verification are complete; private or owner-scoped reads never use it.
- **VPS storage:** the video spool is byte/file bounded and expires candidates after four hours. The journal is capped at 1,000 commands and a 16 MiB state file; nonces expire after ten minutes and terminal commands after seven days. Pending accepted commands are never evicted to free space. When full, the journal rejects new work instead of silently losing accepted commands.
- **Container resources:** video staging is capped at 256 MiB/32 PIDs/0.50 CPU; journal at 128 MiB/16 PIDs/0.25 CPU; gateway at 96 MiB/16 PIDs/0.25 CPU; tunnel at 96 MiB/32 PIDs/0.25 CPU. All remain non-root, read-only, capability-dropped and restart-bounded, with bounded container logs. These are hard ceilings, not quotas to consume routinely.
- **Blogger and Google:** keep scheduled due-work caps, per-account concurrency and retry backoff. Publishing continues through each member's own Blogger blog; the VPS does not take ownership of media or publishing.
- **GitHub Actions:** repository events and CI only. No per-member activity is sent to Actions.

Do not claim proactive provider quota monitoring is deployed until a trustworthy provider usage source is connected and its freshness/limits are verified. The Worker currently has no authoritative live account-wide D1 usage feed. Do not calculate fake percentage values from request counts. Free-tier limits and pricing can change; alert on measured usage and preserve an explicit operational headroom margin.


## Full-capacity disposal and Blogger ownership

Do not implement a generic "delete oldest file" routine across VPS storage. The journal is essential continuity state: pending and leased accepted commands are never eviction candidates. When its hard cap is reached, prune only expired nonces and terminal metadata within retention, then reject new commands safely. The video spool may reclaim expired temporary files and already acknowledged staging copies; it must retain any unacknowledged item until a successful destination commit is verified. If no safe candidate remains, reject new ingest rather than deleting creator data.

The public-feed snapshot store is separate from the journal state file and uses its own hard entry/byte caps, five-minute TTL, strict feed schema validation, SHA-256 integrity verification and atomic persistence. On pressure, expire first and evict only disposable snapshots by LRU/age. If still full, reject the new snapshot. Never delete journal commands, sequence/idempotency state, quota lifecycle state, or creator originals to make room.

Blogger offload applies only to a creator's own content after the creator has authorized publishing to their own connected Blogger blog. Upload/stream directly to that blog, verify the successful Blogger response and canonical reference, reconcile ambiguous outcomes, then reclaim only the temporary VPS staging copy. Do not use Blogger to store public feed snapshots, internal journals, quota telemetry, sessions, reactions or shared platform state. Never move one member's content to another member's blog or the platform Blogger account. This preserves decentralized per-member publishing.
