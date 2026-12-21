#!/usr/bin/env python3
"""Guard sensitive-action migration prerequisites in every explicit runner."""

from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
MIGRATIONS = ROOT / "migrations"
TARGET = "061_native_sensitive_action_integrity.sql"
WEBAUTHN_DUAL_CONTROL = "20261128_native_staff_webauthn_dual_control.sql"
APPROVER_REVALIDATION = "20261129_native_staff_webauthn_approver_permission_revalidation.sql"
APPROVAL_COLUMNS = "20261204_native_staff_webauthn_approval_credentials.sql"
STAFF_LIFECYCLE = "20261127_native_staff_lifecycle_executor.sql"
PREREQUISITES = (
    "20261019_testagram_independent_auth.sql",
    "20261115_testagram_native_auth_cutover_foundation.sql",
    "20261118_native_admin_console.sql",
    "20261121_native_staff_webauthn.sql",
)


def main() -> None:
    target = MIGRATIONS / TARGET
    assert target.is_file(), f"applied migration history must remain immutable: {TARGET}"
    assert not (MIGRATIONS / "20261126_native_sensitive_action_integrity.sql").exists(), (
        "do not fork or rename an already-referenced migration to repair runner ordering"
    )
    for prerequisite in PREREQUISITES:
        assert (MIGRATIONS / prerequisite).is_file(), f"missing prerequisite migration: {prerequisite}"

    workflow = (ROOT / ".github/workflows/ci.yml").read_text()
    sql = target.read_text()

    # The isolated PostgreSQL integration uses canonical migration filenames
    # and must apply the same dependency chain before 061.
    admin_job = workflow.split("admin-security-schema-integration:", 1)[1]
    ordered = (
        "migrations/20261019_testagram_independent_auth.sql",
        "migrations/20261115_testagram_native_auth_cutover_foundation.sql",
        "migrations/20261118_native_admin_console.sql",
        "migrations/20261121_native_staff_webauthn.sql",
        f"migrations/{TARGET}",
        f"migrations/{STAFF_LIFECYCLE}",
        f"migrations/{WEBAUTHN_DUAL_CONTROL}",
        f"migrations/{APPROVER_REVALIDATION}",
    )
    positions = [admin_job.index(item) for item in ordered]
    assert positions == sorted(positions), "Backend PostgreSQL integration migration order regressed"

    for dependency in (
        "testagram_auth.native_sensitive_action_approvals",
        "testagram_auth.native_sensitive_action_requests",
        "testagram_auth.staff_webauthn_credentials",
    ):
        assert dependency in sql, f"expected dependency reference missing: {dependency}"

    enrollment_sql = (MIGRATIONS / WEBAUTHN_DUAL_CONTROL).read_text()
    columns_ddl = enrollment_sql.index("ALTER TABLE testagram_auth.native_sensitive_action_approvals")
    validation_function = enrollment_sql.index(
        "CREATE OR REPLACE FUNCTION testagram_auth.staff_webauthn_enrollment_authorization_is_valid"
    )
    assert columns_ddl < validation_function, "approval evidence columns must be added before dual-control functions reference them"
    for column in (
        "ADD COLUMN IF NOT EXISTS webauthn_rpid TEXT NOT NULL DEFAULT ''",
        "ADD COLUMN IF NOT EXISTS webauthn_credential_id BYTEA NOT NULL DEFAULT ''::bytea",
    ):
        assert column in enrollment_sql, f"dual-control migration omits approval evidence column: {column}"
    followup = (MIGRATIONS / APPROVAL_COLUMNS).read_text()
    for column in ("webauthn_rpid", "webauthn_credential_id"):
        assert f"ADD COLUMN IF NOT EXISTS {column}" in followup, f"existing databases need additive repair for {column}"
    for invariant in (
        "first_approver_user_id<>second_approver_user_id",
        "staff_webauthn_enrollment_authorization_is_valid",
        "native_sensitive_action_approvals",
        "consumed_at IS NULL AND revoked_at IS NULL",
    ):
        assert invariant in enrollment_sql, f"missing WebAuthn dual-control invariant: {invariant}"
    assert "BEGIN;" in sql and "COMMIT;" in sql, "migration must remain transactional"
    permission_sql = (MIGRATIONS / APPROVER_REVALIDATION).read_text()
    for invariant in (
        "native_staff_permission_overrides",
        "staff_role_permissions",
        "staff.webauthn.enroll.approve",
        "owner_role.role='owner'",
        "override.granted=TRUE",
        "req.requested_by_user_id IS DISTINCT FROM target_staff.user_id",
    ):
        assert invariant in permission_sql, f"missing live approver permission revalidation: {invariant}"
    assert "BEGIN;" in permission_sql and "COMMIT;" in permission_sql, (
        "approver permission revalidation migration must remain transactional"
    )
    assert "BEGIN;" in enrollment_sql and "COMMIT;" in enrollment_sql, (
        "WebAuthn dual-control migration must remain transactional"
    )
    print("Native sensitive-action migration dependency order: PASS")


if __name__ == "__main__":
    main()
