# Backend schema and protocol forensic audit

Run with a dedicated read-only database role:
```bash
DATABASE_URL='postgresql://READ_ONLY_USER:...@HOST:5432/DB?sslmode=require' python3 scripts/audit-backend-schema-protocol.py
```
The tool opens a read-only transaction and inventories every non-system schema, table and sequence, including table ownership, direct ACL grants (PUBLIC and named roles), RLS enable/force flags, policies and USING/WITH CHECK expressions, all constraints and validation/deferrability state, index definitions and validity, SECURITY DEFINER functions without a fixed search_path, disabled triggers and migration-ledger tables. It does not read application rows or print secrets. `tables_without_rls_review` is deliberately an inventory rather than an automatic failure: each relation must be classified by its owner and access path before deciding whether RLS is appropriate.

## Source-review risks to close
1. Both `testagram_local` native migrations and a separate `migrations/neon/testagram`
   social data plane exist. Confirm deployment topology and canonical ownership;
   do not assume these schemas are synchronized.
2. Native social migrations grant CRUD to `testagram_app` and `service_role` on
   multiple relations. Verify actual memberships, callers and least-privilege needs.
3. Federation `local_actors` stores `private_key_pem`. Verify envelope encryption
   or a dedicated secret store across writes, reads, backups, logs and serialization.
   Column presence is not evidence of encryption.
4. Verify federation worker claims use row locking/skip-locked and lease-token
   fencing on completion. Retry columns alone do not prove stale workers are fenced.
5. Migration runners differ in ledger/checksum guarantees. Standardize immutable,
   checksummed, transactional application per database without violating ownership.
6. Source grants do not prove deployed grants. Run against every actual database.

## Authorization invariants
- Native Backend owns local identity, visibility and authorization decisions.
- CDN validates authorization before releasing media bytes.
- Algorithm supplies candidate ordering only; Backend rechecks visibility,
  blocks, suspension, moderation and viewer relationship.
- Federation stores remote protocol projections and delivery state, never local
  account/post authority.
- Cross-organ access uses authenticated, versioned, narrowly scoped contracts.
- RLS is not a blanket switch: test request identity propagation before enabling it.

## Acceptance
Follow inventory with integration tests for cross-account isolation, protected
accounts, bilateral blocks, private media, moderation removal, suspension, stale
CDN grants, event replay, duplicate federation delivery, lease expiry and stale
worker completion. Production acceptance requires evidence from live databases
and deployed request paths.
