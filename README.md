# TESTAGRAM-VIDEO-WORKER — isolated InstaBox ingestion component

## Purpose in the Testagram ecosystem

A narrowly isolated, optional InstaBox video-discovery worker. It scans a bounded set of public Blogger Atom feeds for video metadata and submits candidate hints to Main. Main re-fetches and validates every candidate using the member's existing grant, verifies blog ownership/visibility, and writes the durable catalogue.

**Boundary:** It is not Testagram's production backend, database, media origin, OAuth authority or public API. It downloads no video bytes, holds no persistent catalogue, and must never revive the retired all-in-one VPS/Postgres/MinIO stack.


## Testagram's current nine-repository architecture (owner-approved)

This current contract supersedes older README references to six, seven or eight repositories and any conflicting historical deployment topology.

| Repository | Responsibility | Runtime boundary |
|---|---|---|
| blogger-and-GitHub- | Main webapp, sole production API, identity, authorization, D1 video catalogue, feeds, Blogger integration and releases | Sole product runtime |
| testagram-flutter-client- | Android/mobile UX, device media selection, native playback and client state | Client only; consumes Main APIs |
| testagram-api | Versioned API contracts, event schemas, OpenAPI, SDKs and compatibility rules | Contract authority; no runtime |
| actions-rank | Cross-repository CI, bounded ingestion orchestration, resource-policy checks and offline ranking evaluation | GitHub Actions control plane |
| federation | ActivityPub/WebFinger protocol primitives and serialization | Library; Main owns execution and identity |
| cdn- | Media-origin compatibility, HTTP range, cache and playback conformance tests | Compatibility tooling; no canonical media store |
| the-algorithm | Deterministic ranking logic, research and offline evaluation | No independent public ranking runtime |
| communitynotes | Community context/notes methodology, scoring research and offline evaluation | Main owns notes and moderation state |
| Testagram-backend- | Isolated temporary InstaBox video-discovery/validation worker and reusable ingestion logic | Optional bounded worker; not a second product backend |

### Unified video ingestion and delivery

The temporary InstaBox worker scans only public `blogspot.com` Atom feeds; custom-domain Blogger blogs remain supported through Main's normal synchronization path.

1. Main is authoritative for member identity, Google/Blogger grants, connected blog IDs, ownership, public visibility, the durable D1 video catalogue, feed APIs and deployment.
2. Actions Rank schedules or dispatches bounded jobs. The dedicated InstaBox worker in Testagram-backend- fetches Blogger post metadata and validates eligible video references; it does not own users, sessions, social records or the permanent catalogue.
3. Worker results use a versioned Testagram API contract. Main independently revalidates the member/blog/post relationship, visibility, canonical source and idempotency before upserting metadata.
4. Blogger remains the canonical binary host for public Blogger videos. D1 stores durable metadata and stable pagination keys, not video bytes. No temporary worker URL may enter a public feed.
5. The webapp and Flutter consume Main's public video/feed APIs. CDN and Flutter tests verify byte-range playback, seeking, buffering and Blogger's native video.g player.
6. Federation carries eligible public activity references without copying media. Ranking can reorder only Main-authorized candidate IDs. Community Notes adds separately attributed context and never silently edits source posts.
7. When InstaBox is idle or unavailable, previously indexed feed entries remain available. New discovery waits for the next successful run. Playback still depends on the canonical Blogger source being reachable.

### InstaBox resource and lifecycle policy

- Run only a dedicated video-ingestion workload, not the retired general-purpose Go API/PostgreSQL/MinIO stack.
- Wake only for real bounded jobs; no artificial keepalive probes or endless resume loops.
- Enforce job deadlines, concurrency limits, download byte caps, CPU/memory limits, disk watermarks, per-job scratch directories, log rotation and cleanup on success, failure, timeout and restart.
- Persist checkpoints and accepted metadata outside the worker before deleting scratch data. Never delete persistent databases, volumes or user media during cleanup.
- Allow provider auto-pause after each bounded batch. The orchestration runs hourly so even the default 30-minute idle policy can suspend the machine between jobs; it never wakes an operator-stopped machine. Disposable-machine deletion is allowed only after proving no durable state is stored on that machine.
- Keep secrets in approved GitHub Actions/Worker secret stores. Never put InstaBox credentials, Google grants or service tokens in client code, logs or committed files.
- Existing authentication, member-owned Blogger ownership and canonical production domains remain unchanged.

### Integration acceptance

Prove duplicate-safe discovery; Main-side ownership and visibility enforcement; durable feed availability while InstaBox is stopped; stable pagination; transient-fetch recovery; cleanup after success and crash; resource-limit enforcement; Blogger-native playback and HTTP range behavior; and no authentication regression. A green repository build alone is not system acceptance.

**Current approved role:** preserve historical Go/PostgreSQL source for audit and controlled reuse, and develop a separately scoped, temporary InstaBox video-discovery/validation worker. This is an explicit narrow exception to the former blanket VPS-retirement language: InstaBox may be used for bounded video ingestion only. It is not reinstated as Testagram's general-purpose production backend.

**Allowed:** discover due member-owned Blogger blogs from a server-side job payload; fetch bounded Blogger post metadata; identify and validate eligible public video references; normalize metadata; submit results to Main through the versioned API contract; checkpoint resumable jobs outside ephemeral scratch storage; report cleanup and resource metrics.

**Forbidden:** user identity or sessions; Google OAuth token authority; canonical social/feed database; permanent video storage; public video delivery; public API gateway; independent PostgreSQL/MinIO authority; HLS/DASH transcoding service; commerce, notifications or federation runtime. Do not deploy the retired all-in-one Compose stack.

**Resource safety:** per-run scratch directories; maximum job duration; bounded fetch size, batch size, concurrency and retries; CPU/memory limits; disk watermarks; cleanup on all exit paths; log rotation; no broad volume pruning; no public exposure of internal ports; no worker-only URL in catalogue records. Main must durably accept metadata before worker scratch is removed. Machine pause/stop is expected between batches.

---

> **ARCHITECTURE STATUS — SUPPORTING SOURCE WITH ONE ISOLATED VIDEO-WORKER EXCEPTION (2026-12-21).** This repository is not an independent Testagram production API, identity authority, database or general-purpose runtime. `Trendyzima/blogger-and-GitHub-` (Main Worker/Pages/D1) remains the only production application. The historical Go/PostgreSQL/MinIO/Caddy/Compose service stack remains retired and must not be deployed. The only approved machine workload here is the isolated `video-ingestion/` metadata scanner: temporary InstaBox compute, public blogspot.com Atom feeds only, zero video-byte downloads, no Google OAuth grants, no persistent catalogue, no public API/port and no database. This is not an always-on VPS or production dependency. GitHub Actions performs orchestration; Google AI capabilities, where approved, are integrated through Main's secured server-side adapter.

# Testagram Backend — legacy source archive

This repository preserves historical Go/PostgreSQL service code, schema and migration history for forensic review and carefully approved component extraction. **It is not an active Testagram runtime.**

## Current ownership

- **Main application and production API:** [Trendyzima/blogger-and-GitHub-](https://github.com/Trendyzima/blogger-and-GitHub-) owns the webapp, Worker/Pages/D1, member identity, sessions, authorization, Blogger integration, social features, notifications, commerce and production deployment.
- **API contracts:** [Trendyzima/testagram-api](https://github.com/Trendyzima/testagram-api) owns OpenAPI, schemas, SDKs and compatibility gates. It is not a gateway.
- **Android client:** [Trendyzima/testagram-flutter-client-](https://github.com/Trendyzima/testagram-flutter-client-) consumes Main's documented APIs.
- **Automation and ranking evaluation:** [Trendyzima/actions-rank](https://github.com/Trendyzima/actions-rank) uses GitHub Actions; it does not host a product runtime.
- **Federation:** [Trendyzima/federation](https://github.com/Trendyzima/federation) supplies protocol primitives; Main owns routes, identity and persistence.
- **Media compatibility:** [Trendyzima/cdn-](https://github.com/Trendyzima/cdn-) supplies Blogger-origin compatibility tests; member-owned Blogger remains the public media host.

## Explicitly retired as product dependencies

- Go API server and PostgreSQL as a second production identity/data authority.
- The retired all-in-one InstaBox/VPS/self-hosted Compose/Caddy/node-agent deployment; only the isolated metadata-only `video-ingestion/` worker is approved.
- Independent public API routes, media APIs, HLS processing and object-storage origins.
- Separate notification, federation, ranking or AI production services.
- Published legacy backend container images as a production deployment artifact.

The legacy deployment workflows are being converted to validation-only or disabled states. The CI runners are ephemeral GitHub-hosted runners; they are not product servers.

## Safe reuse rules

A component may be extracted only when its purpose, owner, data model, API contract, security boundary, managed-service dependency, migration plan and rollback path have been reviewed. The destination must be one of the six core repositories. Production identity, Blogger ownership, D1 data, secrets and user content must not be copied or cut over as part of source reuse.

Do not start the legacy stack to test ordinary product changes. Use Main's local Worker/test fixtures and the cross-repository CI gates. Do not delete this repository or its historical migrations as part of retirement.

## Historical architecture records

Older documents and source files may describe a Go/PostgreSQL production backend, all-in-one InstaBox deployments, storage nodes, independent media services or external providers. Those descriptions are retained for audit and migration archaeology only; they are not current deployment instructions. The isolated metadata-only `video-ingestion/` worker documented above is the sole approved InstaBox exception.
