# Testagram service integration and internal replication

## Target

Testagram is one social platform with a canonical product API and bounded specialist services. API compatibility is defined by the Testagram-owned contract repository; service boundaries must not create alternate account, post, privacy or moderation authorities.

## Contract conformance

Every consumer/provider edge must be tested against the same versioned API contract. Validate authentication, authorization, response schemas, errors, pagination, idempotency, timeouts, retry semantics and data visibility. Route presence alone is not acceptance.

## Independent operation

- Backend remains the authoritative product data and authorization layer.
- Data Centre owns private storage/realtime/processing capabilities, not product visibility.
- CDN transports media bytes but never decides who may read them.
- Algorithm returns bounded candidate IDs and reason codes; Backend rehydrates and reauthorizes.
- Federation has a separate protocol boundary and remains private until staging interoperability passes.
- Testagram API is a build-time contract/governance repository, not a runtime dependency.
- Peer outages pause optional replication or delivery; they must not synchronously block canonical local writes.

## Internal replication protocol

Use a durable PostgreSQL transactional outbox written in the same transaction as the canonical entity change. Events include immutable event ID, Testagram-owned origin, entity ID, entity version, schema version and operation. Receivers persist an inbox/deduplication record and apply idempotently. Use at-least-once delivery, bounded retries, dead-letter handling, replay and reconciliation.

Default to one authoritative writer per entity/account. Multi-writer writes require explicit conflict rules; last-write-wins is not acceptable for privacy, blocks, moderation, ownership or deletions. Represent deletions as durable tombstones and replicate them. Rebuildable feeds, counters, search indexes and caches are projections. Media replication requires checksum verification, destination policy checks and metadata reconciliation before references are published.

## Required staging gates

1. Contract suite passes on all consumers/providers using pinned source commits.
2. Stop each specialist service in turn; Backend continues canonical local reads/writes and later drains durable optional work.
3. Replay and reorder events; prove idempotency, version checks, dead-letter recovery and no duplicate rows.
4. Test private-post visibility, block lists, account deletion, moderation tombstones and cross-account access.
5. Test media replication with SHA-256, private bucket isolation, viewer assertion expiry and CDN cache bypass.
6. Restore each stateful service from its own off-host backup and document observed RPO/RTO.
7. Alert on replication lag, dead-letter backlog, conflicts, queue age, disk pressure, provider errors and failed backups.

This document defines target boundaries and release gates only. It does not claim all integrations, replication or production failover are implemented.
