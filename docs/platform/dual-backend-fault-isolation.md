# Testagram service fault isolation

## Goal

Testagram is one product with one canonical Backend authority and separately operated specialist services. Each service has a bounded responsibility, private credentials and explicit versioned contracts. A failure or compromise of one specialist must not silently grant authority over another service's data.

This is a design and rollout contract, not proof of a live failover test.

## Service boundaries

- Backend: canonical identity/session validation, accounts, profiles, posts, authorization, privacy, moderation, feed eligibility and product transactions.
- Data Centre: private storage, media processing, realtime and platform operations.
- CDN: media byte delivery only; it does not authorize access. Private media requires a Backend-issued viewer assertion and a separate origin credential.
- Algorithm: stateless candidate ranking only. Backend rehydrates and reauthorizes every returned ID.
- Federation: isolated protocol boundary with its own signing and service credentials. Public activation remains gated by interoperability acceptance.
- Testagram API: build-time contracts, SDKs, source pins and cross-repository governance; not a runtime hop.
- Flutter: client only. It never owns privileged service credentials or product authorization.

## Failure behavior

1. Backend unavailable: user-facing product writes and authorization fail clearly. No specialist service may invent a successful product transaction.
2. Data Centre unavailable: affected upload, processing or private-media operations fail/retry according to their durable state; public product records remain canonical.
3. CDN unavailable: media delivery degrades, but the API must not expose storage credentials or bypass media authorization.
4. Algorithm unavailable: Backend uses its explicit safe fallback and rechecks visibility, blocks and moderation before returning content.
5. Federation unavailable: durable outbox work remains retryable; public federation does not become an implicit requirement for local product writes.
6. A shared dependency failure can affect several services. Independent processes alone do not guarantee fault isolation.

## Data and identity boundaries

- Each service verifies only its intended short-lived service credential and audience.
- User tokens are not forwarded to unrelated origins.
- Service credentials are distinct for Backend-to-Data-Centre, Backend-to-Algorithm, Backend-to-Federation and Backend-to-CDN-origin paths.
- PostgreSQL transactions remain authoritative for ownership, quota, moderation, privacy and lifecycle.
- Caches are acceleration only. They are not the durable source for jobs, permissions, ownership or deletion.
- Cross-service transfer is opt-in, authenticated, bounded and auditable.

## Health and routing

Expose separate readiness/liveness checks for each service and its critical dependencies. Internal readiness and metrics listeners remain private. Health checks decide whether a service can receive its own traffic; they do not prove data replication or authorize cross-service failover.

Do not automatically change an authoritative write path based only on health. A route change must be configured, idempotent and tested against the canonical owner.

## Security and compromise containment

- Keep databases, internal APIs, object-store administration, metrics and orchestration control ports private.
- Use distinct credentials and rotate them independently. No universal service token.
- Keep private objects private and bypass shared CDN caches for authenticated media.
- Rate-limit and bound uploads, validate actual content and checksums, enforce ownership server-side, and use durable deletion jobs.
- Keep encrypted off-host backups with separate credentials and test restore into an isolated environment.
- Monitor each service separately; alerts must still be delivered if one service is down.

## Acceptance tests

1. Stop each specialist service independently; Backend authorization and canonical product data remain intact.
2. Stop Backend; specialist services do not fabricate product success or accept user-authorized writes without Backend.
3. Stop the cache/rate-limit store; protected writes fail closed and durable ownership/quota correctness remains intact.
4. Stop one object store; requests fail clearly for affected objects and no unverified fallback occurs.
5. Revoke one service credential; only the corresponding integration fails, with no cross-service credential reuse.
6. Attempt cross-account media access, wrong-audience tokens, replayed upload, oversized upload and private-cache access; all are denied.
7. Restore each stateful service from its own off-host backup and verify data independently.
8. Demonstrate alerts for API down, DB unavailable, object-store errors, queue age, disk pressure and backup failure.

No automatic disaster recovery claim is valid until replication, RPO/RTO, reconciliation and restore drills are demonstrated.
