> **ARCHITECTURE STATUS — SUPPORTING / LEGACY SOURCE ONLY (2026-12-21).** This repository is not an independent Testagram production API, identity authority, database or runtime. The authoritative product runtime is `Trendyzima/blogger-and-GitHub-` (Main Worker/Pages/D1). Preserve this repository's Go/PostgreSQL source and migration history for controlled review and migration reuse only. Do not deploy its InstaBox/self-hosted stack, expose its API, connect its database to production, or introduce a competing authentication/session authority. No VPS is required or permitted as a Testagram production dependency. GitHub Actions performs CI and orchestration; Google AI capabilities, where approved, are integrated through Main's secured server-side adapter.

# Testagram runtime ownership and service boundaries

## Canonical product authority

The only supported public product API runtime is the Testagram Go service assembled by cmd/api/main.go. It owns native PostgreSQL account/session validation, identity intake and provisioning, staff authorization, profiles, social APIs, moderation, media metadata and product orchestration.

The Backend is the authority for account status, privacy, visibility, feed eligibility, moderation decisions and product transactions. No specialist service may independently authorize a product action.

## Service ownership

- Flutter client: user interface and client-side state only; no privileged service credentials.
- Testagram Backend: canonical product API, identity, profiles, social graph, posts, feed authorization, moderation, notifications and product outboxes.
- Testagram Data Centre: private platform APIs, storage nodes, media processing, realtime and platform operations.
- Testagram CDN: public/private media byte transport; private access requires Backend-issued viewer authorization and a separate origin credential.
- Testagram Algorithm: private candidate ranking only; Backend rehydrates and reauthorizes every candidate.
- Testagram Federation: isolated protocol boundary with independent credentials, signatures, inbox/outbox and staging acceptance.
- Testagram API: build-time contracts, SDKs, immutable source pins and cross-repository governance; never a runtime hop.

## Native authentication and staff authorization

- User bearer tokens are issued by Testagram and checked against live PostgreSQL account/session state.
- Refresh credentials are opaque, one-time-use and rotated; replay revokes the token family.
- Invalid native credentials fail closed. There is no external provider selector or fallback.
- Staff access requires enabled native staff principals, server-side role grants and backend-verified WebAuthn/MFA elevation.
- Identity intake does not create an account. Provisioning requires completed evidence review, independent dual control and a consumed one-time native authorization.
- Email verification and account activation are separate mandatory gates.

## Content moderation boundary

Testagram uses a first-party deterministic text-safety rules baseline and a durable pre-publication review workflow. High-confidence rule matches remain unpublished until an authorized reviewer makes a reasoned decision under a fresh MFA step-up. Review events are append-only at the database layer.

The current rules baseline is not a general-purpose language model and does not provide complete multilingual, image, video or audio moderation. Do not describe it as complete safety coverage. Do not restore an external moderation vendor or bypass the fail-closed review path.

## Native media contract

- PostgreSQL owns upload intents, owner/visibility, quotas, checksums, assets, replica state and durable deletion jobs.
- The API claims upload intents before accepting bytes and computes the authoritative SHA-256.
- Replication and deletion are durable, retryable operations. A queue event is not proof of a verified replica or completed deletion.
- CDN transports bytes but never authorizes access. Private media requires Backend authorization and only verified placements are eligible.
- Public and private media must have separate cache and authorization behavior.

## Migration and history policy

Applied migration files are immutable history. Do not re-run historical migrations against an existing database or treat old schema comments as active runtime configuration. Forward changes must use reviewed additive migrations, verified backups, explicit compatibility tests and isolated restore evidence.

Historical migration records may be retained for audit and data lineage. They do not authorize restoring retired runtime providers, external authentication paths, external mail APIs or alternate product authorities.

## Acceptance checks

- go test -race -count=1 ./...
- go vet ./...
- CGO_ENABLED=0 go build ./cmd/api ./admin-console
- scripts/validate-native-api-contract.py
- PostgreSQL integration for signup, identity review, dual-control provisioning, email verification, login, refresh rotation, logout and staff WebAuthn.
- Media upload, checksum, replication, private CDN authorization and deletion integration tests.
- Pre-publication moderation migration, queue pagination, reviewer authorization, decision and audit integration tests.
- Production smoke tests proving that only the native route contract is served and no retired-provider traffic occurs.
