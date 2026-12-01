from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parents[1]
DEPLOY = (ROOT / "scripts" / "start-instabox-deployment.sh").read_text()


class InstaBoxPythonRuntimeTests(unittest.TestCase):
    def test_remote_runtime_bootstrap_installs_python3_when_missing(self):
        self.assertIn("! command -v python3 >/dev/null 2>&1", DEPLOY)
        self.assertIn("apt-get install -y git openssl curl jq ca-certificates python3", DEPLOY)

    def test_python3_is_available_before_remote_mail_preflight(self):
        bootstrap = DEPLOY.index("apt-get install -y git openssl curl jq ca-certificates python3")
        preflight = DEPLOY.index("python3 - <<'PY'")
        self.assertLess(bootstrap, preflight)

    def test_remote_probe_uses_python_standard_library(self):
        self.assertIn("import smtplib", DEPLOY)
        self.assertIn("import ssl", DEPLOY)
        self.assertNotIn("pip install", DEPLOY)


if __name__ == "__main__":
    unittest.main()
