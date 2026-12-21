from pathlib import Path
import unittest


ROOT = Path(__file__).resolve().parents[1]
COMPOSE = ROOT / "deploy" / "self-hosted" / "docker-compose.yml"
SCRIPT = ROOT / "deploy" / "self-hosted" / "apply-social-platform-product-migration.sh"
MIGRATION = ROOT / "migrations" / "20261120_social_platform_product_foundation.sql"
README = ROOT / "deploy" / "self-hosted" / "README.md"
TOPIC_CATALOG = ROOT / "migrations" / "064_knowledge_topic_seed_catalog.sql"
SAFETY_MIGRATION = ROOT / "migrations" / "20261201_social_safety_lifecycle.sql"
SAFETY_CI = ROOT / ".github" / "workflows" / "social-safety-schema-integration.yml"
SAFETY_TEST = ROOT / "scripts" / "test-social-safety-lifecycle-migration.sh"


class TestSocialPlatformMigrationSafety(unittest.TestCase):
    def test_compose_mounts_the_reviewed_migration_for_new_volumes(self):
        compose = COMPOSE.read_text(encoding="utf-8")
        self.assertIn(
            "../../migrations/20261120_social_platform_product_foundation.sql:"
            "/docker-entrypoint-initdb.d/063_testagram_social_platform_product_foundation.sql:ro",
            compose,
        )
        self.assertIn(
            "../../migrations/064_knowledge_topic_seed_catalog.sql:"
            "/docker-entrypoint-initdb.d/064_knowledge_topic_seed_catalog.sql:ro",
            compose,
        )
        self.assertIn(
            "../../migrations/20261201_social_safety_lifecycle.sql:"
            "/docker-entrypoint-initdb.d/076_social_safety_lifecycle.sql:ro",
            compose,
        )

    def test_operator_script_backs_up_and_verifies_before_confirmation_and_apply(self):
        script = SCRIPT.read_text(encoding="utf-8")
        backup = script.index("pg_dump --format=custom")
        archive_validation = script.index("pg_restore --list")
        checksum = script.index("sha256sum -c")
        confirmation = script.index("APPLY-TESTAGRAM-SOCIAL-PLATFORM-FOUNDATION")
        apply = script.index('psql -v ON_ERROR_STOP=1', confirmation)
        self.assertLess(backup, archive_validation)
        self.assertLess(archive_validation, checksum)
        self.assertLess(checksum, confirmation)
        self.assertLess(confirmation, apply)
        self.assertIn("schema_ready", script)
        self.assertIn("062_testagram_knowledge_engine.sql", script)
        self.assertIn("063_testagram_social_platform_product_foundation.sql", script)
        self.assertIn("064_knowledge_topic_seed_catalog.sql", script)
        self.assertIn("catalog_ready", script)
        self.assertIn("safety_ready", script)
        self.assertIn("safety_prerequisites_ready", script)
        self.assertIn("testagram_auth.native_staff_permission_overrides", script)
        self.assertIn("076_social_safety_lifecycle.sql", script)
        self.assertIn("testagram_local.questions", script)
        self.assertIn("no migration applied", script)
        self.assertIn("social_moderation_appeals", script)

    def test_migration_is_additive_and_has_expected_product_tables(self):
        migration = MIGRATION.read_text(encoding="utf-8")
        for table in (
            "social_lists",
            "social_list_members",
            "social_list_posts",
            "post_drafts",
            "scheduled_posts",
            "stories",
            "social_reports",
            "social_moderation_actions",
            "social_moderation_appeals",
        ):
            self.assertIn(f"CREATE TABLE IF NOT EXISTS testagram_local.{table}", migration)
        self.assertNotRegex(migration, r"(?im)^\s*DROP\s+(TABLE|SCHEMA|DATABASE)")

    def test_trust_safety_migration_is_additive_and_append_only(self):
        migration = SAFETY_MIGRATION.read_text(encoding="utf-8")
        self.assertIn("ALTER TABLE testagram_local.social_reports", migration)
        self.assertIn("evidence_refs JSONB", migration)
        self.assertIn("social_safety_events", migration)
        self.assertIn("social_appeals_one_pending_idx", migration)
        self.assertIn("GRANT SELECT,INSERT ON testagram_local.social_safety_events", migration)
        self.assertNotRegex(migration, r"(?im)^\s*GRANT\s+.*\b(UPDATE|DELETE)\b.*social_safety_events")
        self.assertNotRegex(migration, r"(?im)^\s*DROP\s+(TABLE|SCHEMA|DATABASE)")

    def test_trust_safety_migration_has_real_postgres_apply_and_replay_ci(self):
        workflow = SAFETY_CI.read_text(encoding="utf-8")
        script = SAFETY_TEST.read_text(encoding="utf-8")
        self.assertIn("postgres:17-alpine", workflow)
        self.assertIn("test-social-safety-lifecycle-migration.sh", workflow)
        self.assertIn("ON_ERROR_STOP=1", script)
        self.assertIn("pending appeal uniqueness", script)
        self.assertIn("append-only", script)

    def test_topic_catalog_is_seeded_additively_and_replay_safely(self):
        migration = TOPIC_CATALOG.read_text(encoding="utf-8")
        expected = (
            "kenya", "east-africa", "technology", "software-engineering",
            "artificial-intelligence", "entrepreneurship", "business", "agriculture",
            "education", "science", "climate", "finance", "design", "photography",
            "sports", "music", "film", "travel", "history", "creative-writing",
        )
        for slug in expected:
            self.assertIn(f"('{slug}'", migration)
        self.assertIn("ON CONFLICT (slug) DO NOTHING", migration)
        self.assertNotRegex(migration, r"(?im)^\s*DROP\s+(TABLE|SCHEMA|DATABASE)")

    def test_operator_documentation_requires_the_backup_first_workflow(self):
        readme = README.read_text(encoding="utf-8")
        self.assertIn("bash ./apply-social-platform-product-migration.sh", readme)
        self.assertIn("migration 062 (Knowledge Engine)", readme)
        self.assertIn("migration 064 (curated topic catalog)", readme)
        self.assertIn("migration 076", readme)
        self.assertIn("native staff", readme)
        self.assertIn("APPLY-TESTAGRAM-SOCIAL-PLATFORM-FOUNDATION", readme)

    def test_list_member_add_enforces_privacy_capacity_and_serialized_writes(self):
        handler = (ROOT / "cmd" / "api" / "social_lists.go").read_text(encoding="utf-8")
        start = handler.index("func (s *service) socialListMemberAdd(")
        end = handler.index("\nfunc (s *service) socialListMemberRemove(", start)
        add = handler[start:end]
        self.assertIn("FOR UPDATE", add, "concurrent additions must serialize on the owning list row")
        self.assertIn("a.discoverable_by_username", add, "hidden accounts must not be added by UUID")
        self.assertIn("NOT a.protected_account OR EXISTS", add, "protected accounts require an accepted follow")
        self.assertIn("f.status='accepted'", add, "pending follows must not satisfy protected-account consent")
        self.assertIn("NOT EXISTS(\n      SELECT 1 FROM testagram_local.blocks", add, "either-direction blocks must prevent membership")
        self.assertIn("socialListMemberCapacityExceeded(count, alreadyMember)", add, "existing members remain idempotent at capacity")
        self.assertIn("SELECT EXISTS(", add, "duplicate membership must be detected before enforcing capacity")
        self.assertIn("LIST_CAPACITY_REACHED", add, "capacity exhaustion must be a stable conflict response")
        self.assertIn("tx.Commit(r.Context())", add, "membership changes must commit atomically")
        self.assertIn("defer tx.Rollback(context.Background())", add, "request cancellation must not skip transaction cleanup")


if __name__ == "__main__":
    unittest.main()
