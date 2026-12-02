# Testagram internal replication rollout

Testagram's canonical product authority is the Testagram Backend and its PostgreSQL data model. The internal replication mechanism described here is an optional projection/transport facility for explicitly approved Testagram-owned services. It is not a second product backend and is not a runtime dependency for normal account, feed, post, media or messaging operations.

## Implemented foundation

- Versioned, bounded event envelopes with strict JSON decoding and sensitive-field rejection.
- HMAC-authenticated peer transport with timestamp skew limits, body-size limits and exact-byte signatures.
- Durable outbox/inbox tables, per-entity source versions, destination version ledger, advisory-lock serialization, idempotency, leases, bounded retries and dead-letter handling.
- Tombstones prevent delayed create/update events from resurrecting deleted or private entities.
- A separate allowlisted public-data projection table; the projector never writes authoritative product tables.
- A public projection read route with no-store responses.
- Optional media-metadata outbox producers. These do not replicate media bytes or authorize CDN delivery.

## Non-negotiable boundaries

- Origin identifiers must use the Testagram-owned testagram-... namespace. Non-Testagram origins are rejected by the Go event validator and receiver.
- Testagram API remains a build-time contract/governance repository, not a runtime hop.
- Backend remains the authority for identity, account status, privacy, moderation, feed eligibility and post visibility.
- Data Centre owns private media/storage/realtime platform functions; CDN delivery remains separately authorized by Backend-issued viewer assertions.
- Algorithm ranks candidate IDs only; Backend rehydrates and reauthorizes canonical records.
- Federation remains a separate protocol boundary with its own credentials and acceptance gates.
- No private post bodies, credentials, bearer tokens, signed media URLs or private media metadata may enter public projection events.

## Still incomplete

- The generic projection mirror is not a replacement for canonical product query paths.
- The transport does not establish public media delivery or private media authorization.
- It does not prove coordinated backup/restore, peer failover, measured RPO/RTO, or production cutover.
- Every additional product domain requires a schema-specific producer, consumer, privacy policy, replay semantics and reconciliation test.

## Safe rollout sequence

1. Take off-host backups and verify an isolated restore.
2. Review and apply only the required additive Testagram replication migrations.
3. Configure a unique origin and independent peer key for an explicitly approved Testagram service.
4. Keep REPLICATION_APPLY_ENABLED disabled until endpoint, schema, network and authorization checks pass.
5. Run duplicate/reordered/stale/tombstone tests, invalid-signature and expired-timestamp tests, retry/dead-letter recovery, and source/destination reconciliation.
6. Enable the relay only after the provider and consumer commits are pinned and all privacy tests pass.
7. Wire each remaining domain through an atomic source outbox producer and schema-specific destination projector before claiming parity.

No production migration, service activation or runtime cutover is performed by source changes alone.
