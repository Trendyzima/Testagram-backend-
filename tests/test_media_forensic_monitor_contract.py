import pathlib
import unittest


class MediaForensicMonitorContractTest(unittest.TestCase):
    def setUp(self):
        self.workflow = pathlib.Path(
            ".github/workflows/media-production-forensic-monitor.yml"
        ).read_text(encoding="utf-8")

    def test_monitor_targets_approved_blueski_zone(self):
        self.assertIn("MEDIA_ZONE_NAME: blueski.top", self.workflow)
        self.assertIn("vars.TESTAGRAM_MEDIA_HOSTNAME", self.workflow)
        self.assertIn("must be a subdomain of blueski.top", self.workflow)
        self.assertNotIn("testagram.site", self.workflow)

    def test_media_hostname_is_explicit_not_guessed(self):
        self.assertIn("TESTAGRAM_MEDIA_HOSTNAME repository variable is required", self.workflow)
        self.assertNotIn("media.blueski.top", self.workflow)

    def test_vps_is_not_a_durable_cdn_availability_dependency(self):
        self.assertIn("temporary bounded video ingestion only", self.workflow)
        self.assertNotIn("INSTABOX_READONLY_API_KEY", self.workflow)
        self.assertNotIn("api.instabox.sh", self.workflow)
        self.assertNotIn("8081-", self.workflow)

    def test_worker_and_r2_ownership_use_configured_hostname(self):
        self.assertIn('--arg host "$MEDIA_HOSTNAME"', self.workflow)
        self.assertIn("select(.hostname==$host", self.workflow)
        self.assertIn("select(.domain==$host)", self.workflow)

    def test_monitor_remains_read_only(self):
        self.assertIn("contents: read", self.workflow)
        self.assertIn("no machine wake/start, DNS change, Worker deployment, R2 mutation", self.workflow)


if __name__ == "__main__":
    unittest.main()
