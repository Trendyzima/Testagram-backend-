import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


class TestPlatformAPIDeploymentWiring(unittest.TestCase):
    def test_backend_and_data_centre_share_the_same_private_platform_token(self):
        script = (ROOT / "scripts" / "start-instabox-deployment.sh").read_text(encoding="utf-8")
        backend_compose = (ROOT / "deploy" / "self-hosted" / "docker-compose.yml").read_text(encoding="utf-8")

        self.assertIn('PLATFORM_INTERNAL_TOKEN="$(read_dc_env_value PLATFORM_INTERNAL_TOKEN)"', script)
        self.assertIn('PLATFORM_INTERNAL_TOKEN="$(openssl rand -hex 32)"', script)
        self.assertIn('write_dc_env_value PLATFORM_INTERNAL_TOKEN "$PLATFORM_INTERNAL_TOKEN"', script)
        self.assertIn('write_env_value PLATFORM_API_URL "http://platform:8095"', script)
        self.assertIn('write_env_value PLATFORM_INTERNAL_TOKEN "$PLATFORM_INTERNAL_TOKEN"', script)
        self.assertIn('PLATFORM_API_URL: ${PLATFORM_API_URL:-http://platform:8095}', backend_compose)
        self.assertIn('PLATFORM_INTERNAL_TOKEN: ${PLATFORM_INTERNAL_TOKEN:-}', backend_compose)

    def test_platform_token_is_not_printed_by_deployment_script(self):
        script = (ROOT / "scripts" / "start-instabox-deployment.sh").read_text(encoding="utf-8")
        for line in script.splitlines():
            if "PLATFORM_INTERNAL_TOKEN" in line:
                self.assertNotRegex(line, r"(echo|printf).*\$PLATFORM_INTERNAL_TOKEN")


if __name__ == "__main__":
    unittest.main()
