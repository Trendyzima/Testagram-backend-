import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
WORKFLOW = (ROOT / ".github" / "workflows" / "instabox-video-ingest-wake.yml").read_text()


class StorageRefreshWorkflowTests(unittest.TestCase):
    def test_six_hour_refresh_is_separate_from_quota_wake_and_skips_suspended_machine(self):
        self.assertIn('cron: "17 */6 * * *"', WORKFLOW)
        self.assertIn("github.event.schedule == '17 */6 * * *'", WORKFLOW)
        self.assertIn("needs.check.outputs.pending != 'true'", WORKFLOW)
        self.assertIn("scripts/instabox-storage-refresh-check.py", WORKFLOW)
        self.assertIn("steps.gate.outputs.run_refresh == 'true'", WORKFLOW)
        self.assertIn("never wakes a suspended machine", WORKFLOW)

    def test_cleanup_is_limited_to_disposable_caches_and_old_logs(self):
        self.assertIn("docker image prune --force", WORKFLOW)
        self.assertIn("docker image prune --force --filter until=168h", WORKFLOW)
        self.assertIn("docker builder prune --force --filter until=168h", WORKFLOW)
        self.assertIn("journalctl --vacuum-time=7d", WORKFLOW)
        self.assertNotIn("docker system prune", WORKFLOW)
        self.assertNotIn("docker volume prune", WORKFLOW)
        self.assertNotIn("docker container prune", WORKFLOW)

    def test_durable_state_is_preserved_and_disk_pressure_fails_closed(self):
        self.assertIn("Durable /data is never auto-deleted", WORKFLOW)
        self.assertIn("root_after >= 90 || data_after >= 90", WORKFLOW)
        self.assertIn("journal state, Blogger state, credentials", WORKFLOW)
        self.assertIn("if: vars.BLOGGER_PUBLISH_RELAY_ENABLED == 'true'", WORKFLOW)
        self.assertIn("pending/in-flight commands", (ROOT / "cmd" / "d1-journal" / "main.go").read_text())


if __name__ == "__main__":
    unittest.main()
