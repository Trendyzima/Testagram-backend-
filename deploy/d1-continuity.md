# D1 continuity VPS deployment

This is a bounded continuity sidecar, not a replacement database or a general API.

## Scope

- Only the registered `reaction.set.v1` operation is journaled.
- The VPS journal persists a command before returning HTTP 202.
- Journal requests use the existing Worker/VPS HMAC protocol, timestamp window and one-use nonce.
- D1 read and write exhaustion are tracked independently in a separate aggregate quota-state file.
- The existing video-ingest service remains the fallback target for all non-continuity paths.
- No authentication, ownership, payment or private-community decision is delegated to the VPS.

The journal currently has a 1,000-command bound, a 1 MiB state-file bound, a 24-hour command lifetime and seven-day terminal-record retention. Capacity exhaustion returns an error; it must never evict pending accepted commands.

## Required VPS preparation

1. Set `VIDEO_INGEST_IMAGE` to the already-approved immutable GHCR image reference.
2. Keep the existing `INGEST_UID`, `INGEST_GID`, spool paths, federation relay settings and tunnel token unchanged.
3. Prepare `D1_JOURNAL_STATE_HOST_DIR` (default `/data/blueski-d1-journal`) as a persistent directory owned by UID/GID 10002 with mode 0700. The container intentionally does not chown host storage.
4. Provide `D1_JOURNAL_HMAC_KEY_FILE` as a protected file containing the same random secret configured as Worker `D1_JOURNAL_HMAC_KEY`. Do not commit or print the secret. The service requires at least 32 bytes. Because this is a file-backed Compose secret, ensure the host file is readable by UID 10002 but not by other users (for example owner 10002, mode 0400); local file-backed secrets inherit host-file permissions.
5. Confirm the Worker already has its Access service-token values and the existing `D1_JOURNAL_URL=https://ingest.blueski.top/` configuration. Do not enable the Worker flag until ingress is verified.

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

Only after the ingress path, journal readiness, HMAC agreement and durable restart behavior are verified should the Worker be configured with `D1_JOURNAL_ENABLED=true`. Never use a production D1 write or migration as a deployment probe.

## Current limitations

- Public-read snapshots and D1 read fallback are not implemented.
- Only reaction writes use the journal; other write operations fail closed.
- The VPS accepts authenticated quota signals and persists resource-specific takeover state. A remotely callable recovery/failback workflow is not yet wired.
- Replay still runs from the Worker scheduled replay path; full failure-injection and end-to-end VPS restart/replay verification remain required.
- This document describes staged deployment instructions. It is not evidence that the VPS has been changed or that the new services are already running.
