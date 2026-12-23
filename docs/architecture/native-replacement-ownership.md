# Legacy Backend source inventory and extraction rules

> **SUPERSEDES THE HISTORICAL RUNTIME CLAIMS BELOW.** This file is an archive/inventory, not an operational architecture or deployment guide. The Go/PostgreSQL Backend is not an active Testagram production API, identity provider, session authority or canonical database.

## Current production authority

`Trendyzima/blogger-and-GitHub-` is the sole Testagram production application and runtime. Main owns the Worker/Pages/D1 execution path, member identity, authentication, authorization, social records, Blogger publishing and media metadata, moderation, commerce, notifications, federation routes and release workflows.

`Trendyzima/testagram-api` owns API contracts and SDKs only. `Trendyzima/testagram-flutter-client-` is a client. `Trendyzima/actions-rank` is GitHub Actions evaluation/orchestration. `Trendyzima/federation` and `Trendyzima/cdn-` are protocol/compatibility sources. The Data Centre and this Backend remain supporting/legacy repositories only.

## Approved production and temporary-worker boundary

- Main Worker/Pages/D1 in `Trendyzima/blogger-and-GitHub-` is the sole Testagram product runtime and durable application data authority. It owns member identity, sessions, authorization, social records, Blogger publishing and metadata, notifications, commerce, moderation, federation routes and production releases.
- Each member owns publishing through their own Blogger blog. Blogger remains the durable origin for that member's public posts and media; do not introduce a central Testagram Blogger publishing account.
- The only permitted VPS workload is the explicitly bounded Blogger video-feed metadata ingestion/injection worker in this repository. It may retain metadata manifests for at most four hours, with hard byte/file quotas, bounded concurrency and cleanup. It must never download video bytes, proxy playback, transcode, host federation, hold OAuth credentials, own identity, run a public API or use PostgreSQL as a product database.
- The VPS worker is temporary staging only. Cloudflare Main/D1 remains the durable job, ownership, verification and feed authority. If the VPS is unavailable, Main serves already verified D1 data and defers new ingestion.
- The legacy Go/PostgreSQL API, identity/session service, media service, independent notification/federation runtime, historical Compose stack, Caddy edge and node agents are not approved production dependencies. CI containers and PostgreSQL fixtures on ephemeral GitHub-hosted runners are test infrastructure only.
- GitHub Actions is the build/CI/release control plane. Actions Rank is not a production ingestion runtime. Do not introduce Supabase, Xclone, a competing backend or a second durable media store.

## Historical source that may be reviewed

The repository retains Go handlers, PostgreSQL schema and migrations, native social API work, media lifecycle code, moderation, transactional outbox patterns, security tests and deployment history. These are potential source material, not live service ownership.

Before extracting any component, document its exact behavior, owner, data model, authorization semantics, contract, privacy guarantees, managed runtime requirements, migration/rollback plan and regression coverage. Move approved implementation into one of the nine integrated repositories and make Main the runtime owner. Do not deploy this repository as a service.

## Data and migration safety

- Preserve historical migration files and source history.
- Do not start, migrate, restore, wipe, rotate or connect any legacy production database without a separately reviewed data-preservation plan.
- Do not copy production records, tokens, keys or secrets into GitHub Actions artifacts, pull requests or another repository.
- Existing backups and records are archival evidence; their existence does not authorize restoring the legacy runtime.
- A source-level test passing here is not proof of Main production behavior or a completed migration.

## Superseded historical notes

Earlier revisions of this document described the Go service as the canonical product API and PostgreSQL as the identity/data authority, and described Data Centre, CDN, Algorithm and Federation as independent runtime services. Those statements are superseded by the single-Main architecture above. They remain in Git history for audit only.
