> **HISTORICAL / SUPERSEDED — NOT THE ACTIVE MEDIA RUNTIME.** The Go/PostgreSQL upload, replication and storage workers described below are retained as migration source only. Production public publishing/media ownership is member-owned Blogger through Main Worker/D1; Cloudflare is the durable platform layer. The optional VPS worker is metadata-only and must never store or serve video bytes. Do not deploy `cmd/api` or infer that the legacy PostgreSQL media pipeline is active.

# Native Testagram media lifecycle

## Historical owner — not active in Blueski/Testagram production

The Go/PostgreSQL native media authority described in this section is retained as migration and audit source only. It is not a production API, media store, identity authority or fallback. Main Worker and Cloudflare D1 own the current product; member-owned Blogger blogs store creator public media binaries and D1 stores metadata/references only.

- Upload intent, bounded upload gateway, completion and download authorization: cmd/api/media.go.
- PostgreSQL asset metadata, upload intents, storage quotas and deletion jobs: testagram_media and testagram_storage.
- Replica placement and transactional copy/delete events: testagram_media.storage_replicas and testagram_media.media_replication_outbox.
- Replication execution: native internal/replication worker.
- Expired upload cleanup and durable object deletion: cmd/api/storage_cleanup_worker.go and cmd/api/storage_deletion_worker.go.
- Identity evidence storage and retention: cmd/api/identity_evidence_storage.go and cmd/api/identity_evidence_retention.go.
- Provider clients and checksum verification: internal/virtualstorage and the approved Data Centre media client.

## Historical invariants (not an active product implementation)

1. PostgreSQL is authoritative for upload intents, owner, visibility, quota, asset status, provider placement and deletion jobs.
2. Upload intents are single-use and claimed before the API reads/spools upload bytes.
3. Backend computes the SHA-256 while streaming; client-reported digests are comparison-only.
4. A virtual-storage asset is not ready until all three independent providers have fresh (under 24 hours) size and SHA-256 read-back evidence. A provider degradation or stale/missing placement demotes an already-ready asset to `replication_pending` before repair.
5. Replication is a durable transactional outbox operation. A successful enqueue is not proof that replicas are verified.
6. CDN delivery cannot authorize access. Private media requires Backend authorization; only verified replicas are eligible.
7. Deletion is a durable, idempotent job. Quota and metadata are not released until provider deletion has been verified.
8. Identity evidence is quarantined before deletion; failed provider deletion remains retryable and the evidence stays inaccessible.

## Explicit scope boundary

The retired alternate `freshstorage` implementation also described separate story-expiry, cold-archive and purge workers. Those workers are not silently represented as implemented by the native upload/deletion pipeline. Any future story expiry or cold-archive feature must be designed against native PostgreSQL ledgers, have independent retention/legal-hold policy, and pass restore, checksum and destructive-operation tests before activation. Do not run the archived worker commands or point production at the former external-provider collections.

## Historical deployment inventory

The old self-hosted cmd/api deployment and PostgreSQL media service are not an approved Blueski/Testagram product runtime. Preserve this source for migration/audit only; do not deploy it as a competing API, database or media origin. Current production APIs and deployment are owned by `Trendyzima/blogger-and-GitHub-` on Cloudflare, with contracts governed by `Trendyzima/testagram-api`.

## Blogger-owned creator media boundary

The native Backend media lifecycle is not the upload authority for public media that belongs to a creator's Blogger publication. The Blogger integration in `Trendyzima/blogger-and-GitHub-` owns that flow: each creator selects their own connected Blogger blog, uploads supported images through the approved Mail2Blogger path, uploads Blogger-native video through Blogger's editor, and publishes by synchronizing the exact Blogger post. The Backend's general-media upload intents must not silently become a fallback for that public Blogger publishing path.

Private or encrypted media is not silently routed to the retired Backend storage pipeline or to public Blogger URLs. Until a separately approved private-media design is implemented in Main, private media publishing/delivery must fail closed. Identity evidence remains a separate protected lifecycle and is not part of public Blogger media.

Cross-repository rule: select the storage authority from the product intent and visibility before creating an upload intent. Do not route all files to Blogger merely because a file is an image or video, and do not route Blogger publication media to B2/R2 merely because the Backend has a generic upload gateway.


## Ten-repository media boundary

The optional `cmd/video-feed-ingest` worker is limited to public Blogger Atom feed metadata discovery. It may retain only bounded JSON manifests for no more than four hours, and deletes a manifest after Main acknowledges durable D1 queueing. It must never download video bytes, store media, hold OAuth credentials, serve playback, or become a general-purpose API. Blogger is the binary origin; Cloudflare D1 is the metadata authority. This repository's legacy PostgreSQL/B2/R2/MinIO media stack remains historical only.
