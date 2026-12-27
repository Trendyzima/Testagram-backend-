# Blueski quota observer

A small, standalone, read-only observer for Cloudflare Workers quota telemetry. It does not depend on PostgreSQL, D1, the product Worker, or the VPS workload scheduler.

## Scope

- Polls the configured Cloudflare Worker Analytics aggregate for the current UTC day.
- Preserves Analytics sampling metadata; sampled/estimated values are advisory only.
- Never treats Analytics as authoritative billing evidence and never initiates traffic takeover.
- Persists aggregate counters and state transitions to one bounded, private local state file.
- Exposes health/readiness and an authenticated aggregate status endpoint on loopback only.
- Does not store Cloudflare credentials, user records, account data, posts, media or D1 commands.

This service is not a general Blueski API origin. It must not be combined with or substituted for the metadata-only Blogger video-feed ingestion worker.

## Required environment

- CLOUDFLARE_ACCOUNT_ID: Cloudflare account ID.
- CLOUDFLARE_API_TOKEN: read-only token with Workers Analytics Read only. The standalone observer does not call the Billable Usage API.
- BLUESKI_WORKER_SCRIPT_NAME: exact production Worker script name (currently blueski-api).
- BLUESKI_QUOTA_STATE_PATH: persistent file path, normally /var/lib/blueski-quota/state.json.
- BLUESKI_QUOTA_STATUS_TOKEN: random bearer token of at least 32 characters for the status endpoint.
- BLUESKI_WORKER_DAILY_REQUEST_LIMIT: optional verified account allowance. If omitted, assessment remains UNKNOWN rather than guessing a limit.
- BLUESKI_QUOTA_OBSERVER_ADDR: optional loopback address; defaults to 127.0.0.1:8790 and rejects non-loopback binds.

The running observer requires only Workers Analytics Read. The separate Billable Usage client adapter is available for a future reconciliation task but is not called by this service and does not justify granting Billing Read to the observer token. Do not place token material in files, logs, or status output.

## HTTP endpoints

- GET /healthz: process liveness.
- GET /readyz: ready only when a quota observation was persisted within 15 minutes.
- GET /v1/quota/status: requires Authorization: Bearer <BLUESKI_QUOTA_STATUS_TOKEN>; returns aggregate evidence only.

The service binds to loopback by default. Expose it only through an explicitly configured private access path; do not add a public DNS record or change existing webhook/tunnel routes as part of this change.

## State and resource bounds

- State file is capped at 1 MiB.
- At most 1,000 transitions are retained.
- State file is atomically replaced, fsynced and mode 0600; symlinks and broadly readable files are rejected.
- Run as UID 10001 with a dedicated persistent volume.
- Suggested initial container budget: 64 MiB RAM and 0.10 CPU; adjust only from observed VPS capacity.
- Poll interval is five minutes; failed polls retain the last-known state, and readiness becomes false once it ages out.

## Build and test

    go test -race ./internal/quota ./cmd/quota-observer
    docker build -f cmd/quota-observer/Dockerfile -t blueski-quota-observer:local .

The root production docker-compose.yml is intentionally unchanged. This image is source-only until a separate deployment review confirms VPS capacity, persistent-volume permissions, Cloudflare token scopes and the private ingress path.
