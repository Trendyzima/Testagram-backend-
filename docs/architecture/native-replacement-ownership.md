# Legacy Backend source inventory and extraction rules

> **SUPERSEDES THE HISTORICAL RUNTIME CLAIMS BELOW.** This file is an archive/inventory, not an operational architecture or deployment guide. The Go/PostgreSQL Backend is not an active Testagram production API, identity provider, session authority or canonical database.

## Current production authority

`Trendyzima/blogger-and-GitHub-` is the sole Testagram production application and runtime. Main owns the Worker/Pages/D1 execution path, member identity, authentication, authorization, social records, Blogger publishing and media metadata, moderation, commerce, notifications, federation routes and release workflows.

`Trendyzima/testagram-api` owns API contracts and SDKs only. `Trendyzima/testagram-flutter-client-` is a client. `Trendyzima/actions-rank` is GitHub Actions evaluation/orchestration. `Trendyzima/federation` and `Trendyzima/cdn-` are protocol/compatibility sources. The Data Centre and this Backend remain supporting/legacy repositories only.

## No-VPS and no-competing-runtime boundary

- No VPS, InstaBox machine, self-hosted server, Compose stack, Caddy edge, node agent or persistent container host is required or permitted as a Testagram production dependency.
- No Backend-owned PostgreSQL instance, public Go API, identity/session service, media service or independent notification/federation runtime may receive Testagram production traffic.
- Legacy deployment, watchdog, sentinel, backup and secondary-gateway workflows are being disabled or reduced to explicit archival/validation operations. A CI container or PostgreSQL fixture on a temporary GitHub-hosted runner is test infrastructure, not a product runtime.
- GitHub Actions is the automation and orchestration plane. Google AI capabilities, where approved, belong behind Main's secured server-side adapter; do not add a standalone AI server here.
- Do not introduce Supabase, Xclone, a competing backend, or a second media binary store.

## Historical source that may be reviewed

The repository retains Go handlers, PostgreSQL schema and migrations, native social API work, media lifecycle code, moderation, transactional outbox patterns, security tests and deployment history. These are potential source material, not live service ownership.

Before extracting any component, document its exact behavior, owner, data model, authorization semantics, contract, privacy guarantees, managed runtime requirements, migration/rollback plan and regression coverage. Move approved implementation into one of the six core repositories and make Main the runtime owner. Do not deploy this repository as a service.

## Data and migration safety

- Preserve historical migration files and source history.
- Do not start, migrate, restore, wipe, rotate or connect any legacy production database without a separately reviewed data-preservation plan.
- Do not copy production records, tokens, keys or secrets into GitHub Actions artifacts, pull requests or another repository.
- Existing backups and records are archival evidence; their existence does not authorize restoring the legacy runtime.
- A source-level test passing here is not proof of Main production behavior or a completed migration.

## Superseded historical notes

Earlier revisions of this document described the Go service as the canonical product API and PostgreSQL as the identity/data authority, and described Data Centre, CDN, Algorithm and Federation as independent runtime services. Those statements are superseded by the single-Main architecture above. They remain in Git history for audit only.
