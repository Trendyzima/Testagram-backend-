> **HISTORICAL / SUPERSEDED — NOT THE CURRENT PRODUCTION CONTRACT.** This document describes the retired Go/PostgreSQL Backend architecture. Current production identity, authorization, product state, APIs and releases belong to Main Worker/Pages/D1 in `Trendyzima/blogger-and-GitHub-`. The platform has nine integrated repositories, not six runtime repositories. Do not use this document to deploy services, route client traffic, or infer that legacy PostgreSQL capabilities are live. The only VPS exception is the bounded metadata-only Blogger video-ingestion worker (maximum four-hour scratch TTL); it is not a general backend or data authority. See the root README and `Trendyzima/testagram-api` nine-repository registry for current contracts.

# Testagram unified backend architecture

## Architecture authority

Testagram is one product with one canonical backend authority, not a set of competing product backends. The supported public API entrypoint is the Testagram-owned Go application assembled by `cmd/api/main.go`. PostgreSQL is the canonical transactional product database for identity, sessions, authorization, profiles, social content, interactions, notifications, moderation, mail state and durable work.

The backend may use separately deployed infrastructure and specialist services, but those services are bounded collaborators. They must not create a second user identity authority, independently authorize product access, or become alternate sources of truth for canonical Testagram product records.

The current supported runtime and service ownership contract is documented in:
- [Native replacement ownership](architecture/native-replacement-ownership.md)
- [Service catalogue](platform/service-catalog.md)
- [Unified notification engine](architecture/unified-notification-engine.md)
- [Native identity service](architecture/native-identity-service.md)
- [Native media lifecycle](architecture/native-media-lifecycle.md)
- [Seven-repository runtime integration contract](six-repository-runtime-integration-contract.md)

## Canonical request and data flow

1. Flutter, web and approved clients call the public Backend API over HTTPS. Clients never connect directly to PostgreSQL, internal service APIs, or object-store credentials.
2. The edge layer provides TLS, WAF/abuse controls, bounded request sizes, routing and rate protection. It is not a product-data or identity authority.
3. The Go API validates request schemas, native Testagram credentials, live account/session state, permissions, privacy, moderation state and ownership before reading or mutating product data.
4. PostgreSQL commits canonical product state and any corresponding transactional outbox event atomically.
5. Domain-owned workers claim durable outbox work with leases, idempotency keys, bounded retries and reconciliation. A queued event is not proof of delivery or completion.
6. Approved internal services perform bounded specialist work: physical media storage/processing, CDN byte delivery, feed ranking over Backend-authorized candidates, and federation protocol delivery. Backend remains the final authority for local users, local content and visibility.
7. Clients receive only public response fields and short-lived, scoped access material. Private media and staff operations require explicit authorization at the appropriate boundary.

## Runtime ownership

| Concern | Canonical owner | Required invariant |
|---|---|---|
| Public API and product authorization | Go API in this repository | One public API contract; fail closed on unknown or denied access |
| Identity and sessions | Testagram-native auth + PostgreSQL | Native credential issuance, live session/account checks, opaque rotating refresh tokens and revocation |
| Product records | PostgreSQL | One canonical transactional write authority |
| Social graph and content | Backend social APIs + PostgreSQL | Privacy, blocks, audience and moderation are checked on every relevant read/write |
| Feed ranking | The Algorithm | Receives only bounded authorized candidates; cannot expand visibility or write canonical content |
| Media metadata and access | Backend + PostgreSQL | Backend owns upload intents, ownership, visibility, quotas, checksums, readiness and deletion state |
| Physical media bytes and transforms | Data Centre and approved S3-compatible storage | Private-by-default storage; verified object placement; bounded processing |
| Media delivery | Testagram CDN | Byte transport and caching only; never substitutes for Backend authorization |
| Notifications | Backend PostgreSQL event ledger and inbox | Event publication is transactionally coupled to business writes; read state remains Backend-owned |
| Mail | Backend native mail outbox and direct-MX transport | Durable delivery state and feedback; no retired hosted-mail runtime or SMTP relay fallback |
| Federation | Federated Content | Protocol signatures, consent, replay protection and remote delivery; local authority stays with Backend |
| Staff and moderation | Backend native staff principals, permissions and WebAuthn/MFA | Least privilege, fresh elevation for sensitive actions, dual control where required |
| Deployment and infrastructure | InstaBox deployment authority and Data Centre operations | One supported production hosting path; controlled rollout, health checks and recovery |
| API contracts | Testagram API control plane | Build-time contracts and compatibility checks only; not a runtime gateway or product database |

## Technology boundaries

- **Go** is the production public API and core backend implementation language.
- **PostgreSQL 17+** is the canonical transactional database. Use migrations, least-privilege roles, bounded connection pools, explicit transaction boundaries and query-plan-driven indexes.
- **Python** is used for operational automation, deployment preflights, migration/acceptance tooling, diagnostics and test harnesses. Python scripts do not create a second product API or identity authority.
- **TypeScript/JavaScript** is used for bounded edge workers and infrastructure integrations where already owned by the platform.
- **S3-compatible object storage** holds media bytes. PostgreSQL stores metadata, authorization state, checksums, replica evidence and durable deletion state—not media payloads.
- **PostgreSQL transactional outboxes** provide durable asynchronous handoff. Do not add Redis/Valkey, Upstash, or generic queue/cache clients as runtime dependencies.
- Internal HTTP clients use explicit service identities, strict schemas, request deadlines, bounded response bodies and bounded retries.

Do not introduce a new language, database, broker, identity provider, cache, hosting provider or third-party service merely to increase the technology count. Add infrastructure only when an identified workload and an operational acceptance test justify it.

## Product capability surface

The unified Backend must expose coherent, versioned contracts for these product domains:

1. **Identity and account lifecycle:** signup, email verification, login, refresh rotation, logout, logout-all, password recovery, account status, sessions, device/session management and privacy controls.
2. **Profiles and social graph:** profiles, rich profile fields, follow requests, followers/following, blocks, mutes, lists, suggestions, verified profile state and account discovery.
3. **Publishing and interactions:** text/image/video posts, threads, replies, quotes/reposts, likes/reactions, bookmarks, polls, hashtags, mentions, views, pinning, drafts where supported, edit/delete lifecycle and idempotent writes.
4. **Feeds and discovery:** home/following feeds, public feeds, ranking, trending topics/words, hashtag discovery, advanced search and safe chronological fallback.
5. **Media lifecycle:** upload intents, multipart/resumable support where implemented, content validation, streaming size enforcement, SHA-256 verification, quotas, private/public visibility, replica readiness, CDN authorization, cleanup and durable deletion.
6. **Communication:** in-app inbox, preferences, authenticated live stream, push-device registration and delivery state, native transactional email, bounce/complaint processing and delivery reconciliation.
7. **Safety and trust:** reports, moderation queues, appeals, rate limits, spam/abuse detection, account restrictions, audit trails, staff permissions and sensitive-action controls.
8. **Realtime and community:** authenticated signaling, presence/typing or live interaction features only where implemented and accepted, TURN configuration and bounded connection lifetimes.
9. **Federation:** local actor authorization, signed inbound/outbound activity, consent, remote follows, replay protection, deduplication and delivery retries.
10. **Administration and operations:** staff console, WebAuthn/MFA, audit events, feature gates, service health, capacity telemetry, backup/restore, incident response and controlled deployments.
11. **Commerce or wallet capabilities:** payment callbacks and wallet state must be idempotent, ledger-backed, reconciled and independently security-reviewed; never infer payment success from a client redirect or webhook receipt alone.

A capability is complete only when its API contract, authorization, persistence, migrations, tests, client integration, operational behavior and failure recovery agree. A route, UI screen, schema or mock response alone is not completion evidence.

## Security invariants

- Native Testagram credentials are the only accepted user authentication mechanism on the supported public API path.
- Access tokens are short-lived; refresh tokens are opaque, hashed at rest, single-use and rotated. Replay revokes the affected token family.
- Protected requests validate token claims and live PostgreSQL account/session state. Internal service credentials are distinct, scoped and never exposed to clients.
- Staff authorization is based on enabled native staff principals and server-side permission grants. Sensitive operations require fresh WebAuthn-backed elevation and dual control where specified.
- Enforce per-account, per-session, per-IP and per-operation abuse limits without allowing shared-IP heuristics to automatically ban innocent accounts.
- Validate request bodies, content types, identifiers, pagination cursors, media bytes and callback signatures. Bound CPU, memory, disk spooling, concurrency and request duration.
- Protect against IDOR, cross-account disclosure, tenant/resource confusion, replay, CSRF where applicable, SSRF, path traversal, SQL injection and mass assignment.
- Never log passwords, raw tokens, private evidence, full authorization headers, signed media URLs or sensitive user content.
- Keep audit records append-only where required. Deletion and retention must respect legal holds and auditable state transitions.

## Reliability and asynchronous work

- Every database operation and outbound call has a deadline and bounded resource budget.
- Retry only safe or idempotent operations. Use exponential backoff with jitter and explicit terminal/uncertain states where the external outcome cannot be known.
- Outbox workers use leases, idempotency keys, bounded concurrency, poison-message handling, oldest-pending-age metrics and reconciliation tools.
- Do not claim exactly-once delivery across independent systems. Design for at-least-once attempts plus idempotent effects and explicit uncertainty.
- Liveness checks process health. Readiness checks critical dependencies and must not be conflated with liveness.
- Graceful shutdown stops accepting new work, drains bounded in-flight requests and releases worker leases safely.
- Apply expand/contract database migrations. Never rewrite an applied migration; inspect live data, grants, dependencies and restore behavior before forward-only cleanup.
- Backups must be encrypted, off-host and periodically restored into an isolated environment. A successful backup command is not proof of recoverability.

## Observability and operations

Instrument request rate, error rate, latency, saturation, DB pool wait, slow queries, lock contention, outbox age, worker throughput, media upload/replication/deletion state, object-store failures, CDN delivery, mail outcomes, push outcomes and host capacity.

Use structured logs and trace/request IDs across service boundaries. Metrics and dashboards must not expose private user content or credentials. Define service-level objectives from measured user journeys, alert on user-visible symptoms and leading indicators, and maintain actionable runbooks.

InstaBox is the supported production deployment authority. Deploy immutable images, verify digests, run preflight checks, use health-aware rollout, preserve persistent state and exercise automatic recovery from host auto-suspension. Auto-wake must be bounded, observable and safe; it must not create competing machines or repeatedly restart a failing deployment without a circuit breaker.

## Scaling and capacity truth

Scale by measured workload, not by registered-account claims.

Measure active users, peak concurrency, requests/second by route, read/write mix, p50/p95/p99 latency, database transaction cost, pool wait, hot-key concentration, media ingest/egress, concurrent uploads, transformation throughput, CDN hit ratio, notification/federation outbox age and cost per active user.

The scaling path is:
1. Establish correctness and performance baselines for the single supported deployment.
2. Remove hot queries and unbounded work using query plans, keyset pagination, bounded workers and connection budgets.
3. Scale stateless API instances and domain worker pools independently while preserving one canonical write authority.
4. Introduce read replicas, partitioning or specialized search only with measured need and documented consistency rules.
5. Add regional cells only after data ownership, residency, replication, failover and recovery are tested.
6. Consider a separate durable broker only if measured outbox throughput requires it and the broker is self-hostable, durable and operationally accepted.

A billion registered accounts is a design target, not a present capacity claim. A single VPS, green CI run, in-process benchmark or successful health endpoint does not prove global-scale capacity.

## Release acceptance

Before a production release, validate the exact commit and environment:

- Go formatting, unit tests, race tests where practical, vet and reproducible builds.
- Python and edge-worker tests, workflow syntax, dependency/security scans and container checks.
- Ordered migration tests against clean and representative upgraded PostgreSQL databases.
- Signup, verification, login, refresh rotation, replay revocation, logout, recovery and staff MFA flows.
- Cross-account privacy, block/mute, moderation, authorization and abuse-limit integration tests.
- Post creation, feed visibility, search, reactions, replies, polls, notifications and client contract tests.
- Media upload interruption/replay, byte limits, checksum mismatch, replica verification, private delivery and deletion recovery.
- Native email inbox delivery, bounce/complaint feedback and outbox reconciliation; do not infer acceptance from an SMTP handoff.
- Federation signature/consent/replay tests and authorized ranking candidate-subset tests.
- Backup integrity, isolated restore, deployment rollback, auto-suspension wake recovery and host-capacity checks.
- Android end-to-end tests against the actual staging API and media delivery path.

Record what was actually exercised and what remains environment-dependent. Never label a provider, feature, release or platform production-ready without its corresponding live acceptance evidence.
