# Testagram unified backend release gates

This is a release-gate document, not a claim that every capability is complete. Keep production traffic unchanged until each gate has executable evidence.

## Architecture boundaries

- Backend is the canonical product authority for identity, accounts, profiles, posts, privacy, moderation, feed eligibility and product transactions.
- Data Centre owns private platform/storage/realtime functions.
- CDN transports bytes only and cannot authorize access.
- Algorithm ranks candidates only; Backend rehydrates and reauthorizes.
- Federation is a separate protocol boundary and stays private until interoperability acceptance.
- Testagram API is build-time contract/governance only, not a runtime service.
- Flutter holds no privileged service credentials.
- Keep PostgreSQL, internal APIs, storage administration, metrics and orchestration control ports private.
- Never expose internal platform tokens or database credentials to browser/mobile clients.
- Use backward-compatible migrations and verified backups before changing existing volumes.
- Do not enable public traffic, DNS changes or production deployment as part of routine feature implementation.

## Gate 0 — Repository and CI truth

- Record exact source commits and required checks for all six backend/governance repositories and the Flutter client.
- Run Go formatting, unit/race tests, vet/build, Flutter analyzer/tests, Compose validation, migration integration and contract validation.
- Record final test output and failures; never infer green from a closed pull request.

## Gate 1 — Durable work

- State at-least-once delivery explicitly; never promise exactly-once side effects.
- Use stable application idempotency keys independent of queue delivery IDs.
- Acknowledge only after durable side effects commit.
- Reclaim idle pending messages with bounded leases.
- Use bounded retries with jitter and classify permanent, transient, cancellation and infrastructure errors separately.
- Append dead-letter records before acknowledging the source; make replay idempotent.
- Do not trim unprocessed streams.
- Expose queue depth, oldest pending age, retries, dead letters, processing latency and settlement failures without user IDs or secrets.

## Gate 2 — Media lifecycle

- Authenticate upload initiation and enforce ownership, quota, size, content type and allowed media policies server-side.
- Generate opaque object keys server-side; never trust client storage paths.
- Support resumable uploads with expiry, checksum validation, completion verification and orphan cleanup.
- Store media metadata and processing state durably before associating media with a post.
- Keep private objects private; issue short-lived viewer-bound authorization only after Backend checks.
- Make thumbnail/transcode jobs idempotent with explicit pending/ready/failed states.
- Test authorization bypass, oversized uploads, MIME spoofing, interrupted uploads, expired assertions, object deletion and processing retries.

## Gate 3 — Social and moderation

- Registration, email verification, login, refresh rotation, logout and password recovery must be tested end to end.
- Posts, replies, reactions, reposts, bookmarks, follows, blocks and feeds must enforce canonical account status and visibility.
- Moderation must be durable, auditable and fail-closed when unavailable.
- Human review requires native staff authorization and fresh MFA.
- Rejected or pending content must not leak into feeds, search, notifications, CDN delivery or federation.
- Test account suspension/deletion, private profiles, block relationships and moderation tombstones.

## Gate 4 — Search and federation

- Define index source of truth, upsert/delete semantics, deduplication, bounded pagination, query timeouts and reconciliation.
- Ensure ingestion failure cannot silently drop posts; track lag and retry terminal failures.
- Preserve federation signature verification, replay protection, authorization and instance/account blocks.
- Test duplicate delivery, out-of-order events, deletes, edits and cold-start re-indexing.
- Keep public federation disabled until staging interoperability passes.

## Gate 5 — Notifications and email

- Persist delivery intents before acknowledging jobs.
- Use the Testagram-owned native mail outbox and feedback pipeline; no external mail API or authenticated relay is a runtime fallback.
- Record attempt history, next retry, provider message ID, delivery/bounce/complaint status and suppression state.
- Verify webhook authenticity, replay protection and idempotent event processing.
- Do not retry permanent bounces indefinitely; protect against notification storms and duplicate sends.

## Gate 6 — Edge, cache and rate limits

- Specify public/private cache policy by route and content class.
- Never cache authenticated responses in shared cache unless an explicitly reviewed design proves safety.
- Bound request bodies, concurrency, timeouts and per-identity/IP quotas.
- Define safe purge authorization, audit records and failure behavior.
- Test cache poisoning, origin bypass, stale deleted media, rate-limit backend outage and private-network access.

## Gate 7 — Developer and operator platform

- Keep control-plane routes private and require strong operator authentication.
- Publish versioned OpenAPI contracts and validate generated API docs.
- Audit privileged actions; show deploy state, worker health, queue lag, media failures, capacity and backup age.
- Require health/readiness gates and rollback instructions for deployments.
- Do not enable DNS writes, automatic secret resolution or public administration until separately reviewed and tested.

## Gate 8 — Recovery and release

- Produce encrypted off-host PostgreSQL backups and object-store backups/replication.
- Demonstrate restore into an isolated environment and validate row/object counts and application behavior.
- Treat durable queue recovery as a separate test; do not assume cache backup semantics apply to jobs.
- Test power-loss/disk-full/network-partition scenarios and alert on backup age, disk pressure, queue lag and service saturation.
- Run representative load tests and report measured workload and bottleneck. Do not claim capacity from account count or a smoke test.
- Promote only when required CI, security, migration, integration, recovery and rollback gates have recorded evidence.

## Definition of done

A capability is complete only when its implementation is used by the application, tests cover success and failure paths, metrics and operator procedures exist, secrets and network boundaries are verified, migrations are safe for existing data, and CI passes on the exact proposed commit. This document alone satisfies none of those implementation gates.
