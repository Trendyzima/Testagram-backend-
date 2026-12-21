#!/usr/bin/env python3
"""Static audit of PostgreSQL init and backup-first runtime migration order."""
from __future__ import annotations

import re
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[1]
COMPOSE = ROOT / "deploy/self-hosted/docker-compose.yml"
RUNTIME = ROOT / "deploy/self-hosted/apply-runtime-migrations.sh"

def fail(message: str) -> None:
    raise SystemExit(f"FAIL: {message}")

compose = yaml.safe_load(COMPOSE.read_text(encoding="utf-8"))
volumes = compose["services"]["postgres"].get("volumes", [])
mounts: list[tuple[str, str]] = []
for entry in volumes:
    if not isinstance(entry, str) or "/docker-entrypoint-initdb.d/" not in entry:
        continue
    source, remainder = entry.split(":", 1)
    destination = remainder.split(":", 1)[0]
    name = Path(destination).name
    if not re.fullmatch(r"\d{3}[a-z]?_[a-z0-9_]+\.sql", name):
        fail(f"init migration destination lacks a deterministic numeric prefix: {name}")
    source_path = (COMPOSE.parent / source).resolve()
    if not source_path.is_file():
        fail(f"init migration source does not exist: {source}")
    mounts.append((name, source))

names = [name for name, _ in mounts]
if not names:
    fail("no PostgreSQL init migrations were found")
duplicates = sorted({name for name in names if names.count(name) > 1})
if duplicates:
    fail(f"duplicate init migration destination names: {duplicates}")
if any(name.startswith("2026") for name in names):
    fail("date-prefixed destination names can sort after the final runtime-role migration")

ordered = sorted(names)
positions = {name: index for index, name in enumerate(ordered)}
def before(left: str, right: str) -> None:
    if left not in positions or right not in positions:
        fail(f"required migration ordering anchor missing: {left} / {right}")
    if positions[left] >= positions[right]:
        fail(f"migration order is unsafe: {left} must precede {right}")

dependencies = [
    ("045_native_identity_status_access.sql", "045a_identity_evidence_retention_audit.sql"),
    ("051_native_auth_runtime_grants.sql", "051a_native_auth_registration_consent.sql"),
    ("051a_native_auth_registration_consent.sql", "051b_native_identity_intake_optional_fingerprint.sql"),
    ("058_testagram_mail_outbox_runtime_role.sql", "058a_native_identity_historical_account_archive.sql"),
    ("058d_native_identity_historical_attribution_archive.sql", "058e_testagram_email_verification_otp.sql"),
    ("058e_testagram_email_verification_otp.sql", "058f_testagram_social_email_consent.sql"),
    ("058f_testagram_social_email_consent.sql", "058g_testagram_mail_delivery_events.sql"),
    ("058g_testagram_mail_delivery_events.sql", "058h_testagram_native_mail_feedback.sql"),
    ("060_native_staff_webauthn.sql", "060a_native_staff_webauthn_approval_credentials.sql"),
    ("060a_native_staff_webauthn_approval_credentials.sql", "061_native_sensitive_action_integrity.sql"),
    ("061_native_sensitive_action_integrity.sql", "061a_native_staff_lifecycle_executor.sql"),
    ("061a_native_staff_lifecycle_executor.sql", "061b_native_staff_webauthn_dual_control.sql"),
    ("061b_native_staff_webauthn_dual_control.sql", "061c_native_staff_webauthn_approver_permission_revalidation.sql"),
    ("061c_native_staff_webauthn_approver_permission_revalidation.sql", "061d_staff_invitation_revocation.sql"),
    ("076_social_safety_lifecycle.sql", "077_client_backend_rls_policies.sql"),
    ("077_client_backend_rls_policies.sql", "078_social_product_backend_rls.sql"),
    ("078_social_product_backend_rls.sql", "079_story_idempotency.sql"),
    ("079_story_idempotency.sql", "080_communication_wallet_notification_rls.sql"),
    ("080_communication_wallet_notification_rls.sql", "081_communication_outbox_lease_fencing.sql"),
    ("081_communication_outbox_lease_fencing.sql", "082_wallet_ledger_invariants.sql"),
    ("082_wallet_ledger_invariants.sql", "083_social_moderation_visibility_guard.sql"),
    ("083_social_moderation_visibility_guard.sql", "084_social_moderation_audit_immutability.sql"),
    ("084_social_moderation_audit_immutability.sql", "085_runtime_backend_role.sql"),
]
for left, right in dependencies:
    before(left, right)
if ordered[-1] != "085_runtime_backend_role.sql":
    fail(f"runtime role migration must be the final init migration, found {ordered[-1]}")

runtime_source = RUNTIME.read_text(encoding="utf-8")
match = re.search(r"migrations=\((.*?)\n\)", runtime_source, re.S)
if not match:
    fail("backup-first runtime migration array was not found")
runtime_names = re.findall(r"^\s+(2026[^\s]+\.sql)\s*$", match.group(1), re.M)
required_runtime = [
    "20261202_client_backend_rls_policies.sql",
    "20261202_social_product_backend_rls.sql",
    "20261202_story_idempotency.sql",
    "20261202_communication_wallet_notification_rls.sql",
    "20261202_communication_outbox_lease_fencing.sql",
    "20261202_wallet_ledger_invariants.sql",
    "20261202_social_moderation_visibility_guard.sql",
    "20261202_social_moderation_audit_immutability.sql",
    "20261202_runtime_backend_role.sql",
]
cursor = -1
for migration in required_runtime:
    try:
        cursor = runtime_names.index(migration, cursor + 1)
    except ValueError:
        fail(f"runtime migration list is missing or misordered: {migration}")
if runtime_names[-1] != "20261202_runtime_backend_role.sql":
    fail("runtime backend role migration must remain last in the backup-first runner")

print(
    "PASS: "
    f"{len(ordered)} unique PostgreSQL init migrations have numeric lexical ordering; "
    "identity, staff, mail and social dependencies precede final runtime grants; "
    "backup-first runtime migrations are ordered with runtime role last."
)
