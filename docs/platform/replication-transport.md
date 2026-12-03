# Testagram internal replication transport

This transport is an optional, authenticated event channel between explicitly approved Testagram-owned services. It is not a product API hop, a second product backend, or a substitute for canonical Backend authorization.

## Peer identity and configuration

Every peer origin must use the Testagram-owned namespace: testagram-.... The API rejects non-Testagram origin identifiers before accepting or relaying events.

Configure only an approved Testagram peer with a unique origin and a shared secret of at least 32 random bytes. Keep secrets in the deployment secret manager; never commit them.

- REPLICATION_ORIGIN=testagram-vps
- REPLICATION_PEER_ORIGIN=<approved-testagram-peer-origin>
- REPLICATION_PEER_KEY=<shared-random-secret>
- REPLICATION_PEER_URL=https://<approved-testagram-peer-host>/internal/replication/events

The receiver is exposed only when the peer origin and key are configured. It validates HMAC-SHA256 over timestamp + "." + exact request bytes, requires a timestamp within five minutes, caps the body at 1 MiB, rejects unknown envelope fields, and stores accepted events in the durable inbox. The relay requires HTTPS and remains disabled when REPLICATION_PEER_URL is absent.

## Delivery semantics

A 2xx response from a receiver means durably accepted into the inbox, not applied to canonical product data. Do not claim content parity until a domain projector consumes pending inbox events, checks entity versions and privacy rules, and commits each projection atomically.

The public projection worker writes only to a separate allowlisted public-data mirror. It does not mutate authoritative account, post, or media tables. Private posts and media must never enter this generic projection path.

## Safe rollout

1. Back up the relevant Testagram databases and verify an isolated restore.
2. Apply the reviewed additive replication migrations through the normal migration pipeline.
3. Configure peer secrets independently for each approved Testagram service.
4. Test HMAC rejection, timestamp expiry, duplicate delivery, conflicting event IDs, unavailable peers, retry after recovery, and payload-size limits.
5. Start with non-sensitive test entities only. Keep real product event producers disabled until projection handlers and reconciliation are implemented.
6. Enable a scheduled relay only after provider/consumer conformance, recovery and privacy tests pass.

Never put private post bodies, credentials, signed media URLs, or bearer tokens in events. Never use a cache as the durable outbox.

## Inbox projection worker

Set REPLICATION_APPLY_ENABLED=true only after applying the additive replication migration and reviewing the projection policy. The worker polls the durable inbox every five seconds and processes at most 25 events per pass. It writes to platform_replication_projection, a separate public-data mirror table; it does not mutate authoritative account, post, or media tables.

The built-in projector supports only account, post, and media entity types. It uses per-type field allowlists, rejects email/phone/session/credential fields, requires explicitly public posts and media, and requires media checksum metadata. Unsupported or invalid projection payloads are marked rejected instead of retrying forever. Transient database errors remain retryable with backoff.

This is intentionally a safe mirror rather than automatic product-table parity. Do not enable production event producers until each product write is connected to an atomic outbox event, each destination projector is mapped to its actual domain schema, and cross-account/privacy tests pass.

The /metrics endpoint exposes replication outbox pending count, oldest pending age, terminal outbox failures, inbox pending count, rejected projections, and stale-event count when the replication migration is installed. Alert on growing oldest-pending age, sustained inbox backlog, and any increase in terminal failures. Replay dead-lettered events only after correcting the cause and checking the destination's inbox receipt.
