import pathlib
import unittest


ROOT = pathlib.Path(__file__).resolve().parents[1]
WORKFLOW = ROOT / ".github/workflows/media-production-forensic-monitor.yml"


class OptionalVideoWorkerBoundaryTest(unittest.TestCase):
    def setUp(self):
        self.workflow = WORKFLOW.read_text(encoding="utf-8")

    def test_monitor_is_not_misrepresented_as_production_acceptance(self):
        self.assertIn("Validate metadata-only optional worker boundary", self.workflow)
        self.assertNotIn("environment: production", self.workflow)
        self.assertNotIn("media-production-acceptance", self.workflow)

    def test_no_provider_secrets_or_secret_prompts_are_required(self):
        self.assertNotIn("secrets.", self.workflow)
        self.assertNotIn("CLOUDFLARE_API_TOKEN", self.workflow)
        self.assertNotIn("INSTABOX_READONLY_API_KEY", self.workflow)
        self.assertNotIn("TESTAGRAM_MEDIA_HOSTNAME", self.workflow)

    def test_worker_is_not_a_public_media_origin(self):
        for obsolete in ("media.testagram.site", "media.blueski.top", "8081-", "api.instabox.sh"):
            self.assertNotIn(obsolete, self.workflow)
        self.assertNotIn("curl ", self.workflow)

    def test_monitor_is_local_and_read_only(self):
        self.assertIn("permissions:\n  contents: read", self.workflow)
        self.assertIn("persist-credentials: false", self.workflow)
        self.assertNotIn("wrangler deploy", self.workflow)
        self.assertNotIn("docker push", self.workflow)

    def test_main_domain_and_media_authority_are_not_redefined_here(self):
        self.assertNotIn("PUBLIC_HANDLE_ORIGIN", self.workflow)
        self.assertNotIn("APP_ORIGIN", self.workflow)
        self.assertNotIn("api.blueski.top", self.workflow)
        self.assertNotIn("Blogger CDN", self.workflow)


if __name__ == "__main__":
    unittest.main()
