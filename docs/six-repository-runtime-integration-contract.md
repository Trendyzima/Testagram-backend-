> **HISTORICAL / SUPERSEDED — NOT THE CURRENT PRODUCTION CONTRACT.** This document describes the retired Go/PostgreSQL Backend architecture. Current production identity, authorization, product state, APIs and releases belong to Main Worker/Pages/D1 in `Trendyzima/blogger-and-GitHub-`. The platform has nine integrated repositories, not six runtime repositories. Do not use this document to deploy services, route client traffic, or infer that legacy PostgreSQL capabilities are live. The only VPS exception is the bounded metadata-only Blogger video-ingestion worker (maximum four-hour scratch TTL); it is not a general backend or data authority. See the root README and `Trendyzima/testagram-api` nine-repository registry for current contracts.

# Testagram seven-repository integration contract

Status: implementation and staging contract; not production cutover authorization.
Reviewed: 2026-12-02.

This is the shared communication contract for the six runtime repositories, governed by the seventh repository, `testagram-api`. The API repository is the separate contract control plane, not a runtime service. Each runtime repository owns its domain; no repository may bypass Backend product authorization or become a second source of truth.

## Service ownership

| Repository | Runtime responsibility | Allowed communication |
|---|---|---|
| `testagram-flutter-client-` | Native Flutter UI, navigation, local presentation state, Testagram-native session and refresh client | Public authenticated Backend API only |
| `Testagram-backend-` | Canonical product authorization, account identity bridge, social API, PostgreSQL product state, media lifecycle, orchestration and outboxes | Testagram-native identity/session authority; private Algorithm, Data Centre and Federation contracts; public CDN URLs |
| `Testagram-data-centre-` | Private infrastructure API, storage nodes, video processing, notifications, VPS/runtime deployment, backup and operations | Private Backend/platform network; storage providers and node agents |
| `cdn-` | Media/HLS/DASH delivery, cache, origin/shield routing, range handling and playback-token validation | Public media requests and configured private/public origins; no product authorization |
| `federated-content` | ActivityPub actors, keys, inbox/outbox, signature verification, remote delivery and federation state | Private Backend actor/outbox APIs; remote ActivityPub peers |
| `the-algorithm` | Stateless feed ordering over an already-authorized bounded candidate set | Private Backend ranking API only |
| `testagram-api` (control plane; not a runtime) | OpenAPI, private contracts, event schemas, SDKs, source pins and cross-repository compatibility CI | No runtime requests, product data or authorization decisions |

## Deployment authority (mandatory)

Instabox VPS, operated through the Data Centre control plane, is the sole supported deployment target for all Testagram runtime services. Render is retired and prohibited: no Render manifests, services, URLs, credentials, deployment workflows, previews, failover or fallback may be introduced. The Backend repository enforces this with `scripts/guard-no-render.py` in CI. The Backend public product API runtime is `cmd/api`; deploy its reviewed immutable image through the Instabox VPS Compose/control-plane path only. A future hosting change requires an explicit cross-repository architecture decision in this contract; no repository may independently add a hosting provider.

## API contract control plane (`testagram-api`)
- Owns OpenAPI, internal schemas, event contracts, SDKs, route inventory, immutable source pins and compatibility CI. It is build-time only and not a runtime hop, gateway or identity authority.

## Canonical request paths

### Flutter -> Backend
- Flutter obtains a short-lived Testagram-native access JWT from Backend login and sends it as `Authorization: Bearer <JWT>`. The opaque rotating refresh token is stored only in platform secure storage and sent only to Backend refresh.
- Backend validates the session and derives the canonical user identity server-side.
- Flutter must not call Algorithm, Federation, Data Centre platform APIs, PostgreSQL, or storage-provider credentials directly.
- The current client API base is configured through `TESTAGRAM_API_URL`; no private service URL or secret belongs in a Flutter build.

### Backend -> Algorithm
- Internal endpoint: `POST /v1/feed/rank`; readiness: `GET /readyz`.
- Backend sends `Authorization: Bearer <ALGORITHM_INTERNAL_TOKEN>`, `X-Testagram-API-Version: 1`, and `X-Request-ID`.
- Candidate request is bounded to 200 candidates; requested result limit is at most 50.
- Algorithm may return only IDs from the submitted candidate set. Backend validates the response and rechecks current visibility, blocks, follows and moderation before hydrating canonical posts. Ranking explanation values are a closed allowlist (`from-followed-account`, `recent`, `matches-interests`, `quality-signal`, `constructive-conversation`); unknown reason codes fail the ranking response and trigger the documented chronological fallback rather than reaching clients.
- Deployment contract for the current `cmd/api` runtime: `ALGORITHM_URL=http://algorithm:8092` and `ALGORITHM_INTERNAL_TOKEN` must match Algorithm's `INTERNAL_TOKEN`. The retired Fresh API is not a supported runtime caller and must not be reintroduced as a compatibility fallback.

### Backend <-> Federated Content
- Backend actor-resolution endpoints: `GET /internal/v1/federation/actors/{handle}`, `GET /internal/v1/federation/actors/by-id/{user_id}`, and readiness `GET /internal/v1/federation/readyz`.
- Backend publishes authorized activities to Federation at `POST /internal/v1/activities`.
- Publish request fields are `activity_id`, `actor_user_id`, and `activity`; duplicate activity IDs must be idempotent.
- Backend post transaction and outbox event must commit atomically. The dispatcher retries bounded batches and acknowledges only after durable Federation acceptance.
- Use separate credentials in each direction: Backend's `FEDERATION_INTERNAL_TOKEN` is mapped to Federation's `FEDERATION_INGRESS_TOKEN` for Backend -> Federation; Backend's `FEDERATION_BACKEND_INTERNAL_TOKEN` is mapped to Federation's `BACKEND_INTERNAL_TOKEN` for Federation -> Backend. Values must be independently generated; no legacy shared-token fallback is accepted. Never reuse end-user access JWTs as service credentials.
- Backend owns canonical remote follower relationships in `testagram_local.remote_follows`. Federation may cache accepted follower inboxes for delivery routing, but must call the private Backend Follow/Undo contract first. Undo must match the exact original Follow activity ID.
- An opted-in account's public post is inserted into the Backend transactional Federation outbox in the same database transaction as the post. ActivityPub object dereferencing is resolved from canonical Backend data and rechecks public visibility, account status and federation consent.
- Federation delivery, inbox and outbox polling remain disabled until signature, consent, replay, durability, idempotency and interoperability gates pass.

### Backend -> Data Centre
- Data Centre's platform listener is private (default port 8095). Current implemented routes include health/readiness/metrics, feature-flag configuration, event intake and audit intake.
- The Data Centre platform service is not a product API and does not own user identity, post visibility, media ownership, quota or retention decisions.
- After a pre-publication review decision commits, Backend emits the minimal `social.moderation.review.decided` operational event to Data Centre's versioned private `/v1/events` API. This is best-effort telemetry only; PostgreSQL's append-only Backend review event remains the authoritative audit record. The event intentionally excludes post text, author/reviewer IDs, decision reason and media references. A Data Centre outage must not roll back or misreport an already committed moderation decision. The event carries a stable `moderation-review-decision:<review_id>` idempotency key; Data Centre acknowledges exact retries without duplicate rows and rejects key reuse with a different payload. `X-Request-ID` remains a transport trace identifier, not the logical event identity.
- Backend PR #206 (merge commit `30a56d0224f835f050b9bfc29842d8c56862220f`) is merged. The typed `internal/datacentreclient` for the five dedicated media lifecycle routes (`upload-url`, `verify`, `status`, `download-url`, `delete`) is now on Backend main. It uses `DATA_CENTRE_MEDIA_API_URL` plus `FRESH_DATA_CENTRE_INTERNAL_TOKEN`, sends API version 1, validates provider URLs and accepts the asynchronous `delete_pending` state. This proves the code and CI contract only: the active InstaBox deployment still sets `FRESH_MEDIA_ENABLED=false`, leaves `DATA_CENTRE_MEDIA_API_URL` and `FRESH_DATA_CENTRE_INTERNAL_TOKEN` unset, and does not start the Data Centre media profile. Do not claim the Data Centre media adapter is live until its runtime is deployed and authenticated B2/R2 write/read/hash/delete tests pass.
- Backend mainline contains `internal/platformclient`, configured through `PLATFORM_API_URL` and `PLATFORM_INTERNAL_TOKEN`. It implements bounded, redirect-rejecting clients for feature-flag writes/reads, event intake and audit intake; every request carries `X-Testagram-API-Version: 1`, a bounded request ID and the private bearer credential. Data Centre exposes the matching `/v1/config/set`, `/v1/config/{key}`, `/v1/events` and `/v1/audit` routes in its private OpenAPI contract. Current Backend production call-site evidence is narrower: `recordPlatformMailAccepted` emits a non-sensitive mail-accepted telemetry event; feature-flag and audit producers are not yet wired into their respective product/administrative flows. Do not describe cache/queue/rate-limit/media-placement control APIs as part of this platform contract.
- In the self-hosted Backend Compose profile, the Backend stack creates the private Docker network `testagram-platform`; the Data Centre media service must join that external network, and port 8096 must not be published. Configure `DATA_CENTRE_MEDIA_API_URL=http://media:8096` and the same high-entropy `FRESH_DATA_CENTRE_INTERNAL_TOKEN` in Backend and Data Centre media. Keep `FRESH_MEDIA_ENABLED=false` until live B2/R2 and CDN acceptance passes.
- Data Centre media placement/replica evidence is not durable until byte count and SHA-256 are independently read back and verified.

### Backend -> CDN -> object origin
- Backend owns upload intent, authorization, visibility, quota, retention and deletion. It emits public URLs using `MEDIA_PUBLIC_BASE_URL`.
- `/api/media/attach` accepts only ready, owner-matched assets whose visibility matches the post audience. Public posts require public assets and an active, non-protected author; followers/private posts require private assets. Backend locks and rechecks post/account visibility before attachment. The home feed independently rechecks asset/post audience parity, then issues viewer-bound CDN assertions only after its normal post visibility, follow, block and mute authorization. A mismatched legacy asset link is omitted rather than exposed. Flutter maps followers-only media to the private storage namespace; it never uploads restricted-post media as public.
- The Go CDN supports the stable `/v1/` media path and HLS/DASH paths. Configure `MEDIA_PUBLIC_BASE_URL=https://media.testagram.site/v1` only when DNS, TLS, CDN routing and the CDN origin are actually configured for that hostname and path.
- CDN is a delivery plane, not an authorization authority. Private objects require a short-lived object/viewer-bound Backend assertion plus separate CDN origin authentication. Public cache misses are eligible only after Backend's canonical metadata proves `ready` + `public` and the origin returns `X-Testagram-Visibility: public`. Never infer visibility from an object-key prefix or cache private responses as public.
- HLS playlists are short-lived; segments need cache lifetimes consistent with the playlist window. Range requests and content type must be preserved.

## Shared reliability and security rules
- JSON over HTTP(S); use HTTPS for public endpoints and private-network HTTP only for explicitly private service hostnames.
- Use distinct high-entropy service credentials per direction and audience; keep them in server-side secret stores only.
- Propagate a request ID across each service hop. Never log JWTs, service tokens, signed URLs, private content, or raw authorization headers.
- Enforce strict JSON schemas, body and batch limits, request deadlines, bounded concurrency and bounded retries.
- Retry only operations that are idempotent or protected by an idempotency key. A 2xx acknowledgement means durable acceptance only where the receiving contract explicitly guarantees it.
- Preserve privacy, blocks, moderation and deletion tombstones across every projection and delivery path.
- Readiness must include required dependencies, not merely process liveness. Optional ranking may fall back only according to explicit Backend policy.
- Use additive/versioned changes. Update both producer and consumer plus shared fixtures and tests before emitting a new contract.

## Known integration gates (not to be represented as completed)
- Backend -> Data Centre typed platform client and the four corresponding OpenAPI/server routes exist in source. Remaining integration work is to wire feature-flag and audit producers to approved Backend workflows, add cross-repository consumer/provider contract tests, and prove the private service credential, route reachability and durable writes in staging.
- TV catalogue API `GET /api/tv/catalog` is not registered in the Backend mainline; the health-monitor workflow cannot run successfully until a catalogue source and endpoint are implemented.
- CDN production hostname/origin wiring and private-media end-to-end verification must be checked in the deployed environment; repository configuration alone is not proof.
- Data Centre's documented API route inventory must match the actual platform server handlers before clients are generated.
- Full cross-repository contract tests and deployment smoke tests must pass against the same immutable image versions before production promotion.

## Release acceptance
1. Verify each repository's own CI on the proposed integration branch.
2. Run producer/consumer contract tests for Flutter/Backend, Backend/Algorithm, Backend/Federation, Backend/Data Centre and Backend/CDN media URL behavior.
3. Verify private-network DNS, ports, TLS, secrets, readiness and timeouts in staging.
4. Exercise authorization failures, malformed/oversized payloads, duplicate requests, upstream outage, retry and recovery.
5. Verify media upload -> completion -> CDN retrieval, including private-media denial and byte-range behavior.
6. Keep all changes in reviewable PRs. Merge and deploy only after the release owner explicitly approves the verified set.
