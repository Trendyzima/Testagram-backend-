import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
CADDYFILE = ROOT / "deploy" / "self-hosted" / "Caddyfile"


class TestCaddyFederationWakeMarker(unittest.TestCase):
    def test_both_apex_and_public_port_fail_closed_routes_mark_intentional_503(self):
        config = CADDYFILE.read_text(encoding="utf-8")
        sections = config.split("handle @activitypub {")[1:]
        self.assertEqual(len(sections), 2)
        handlers = [section.split(chr(10) + "  }", 1)[0] for section in sections]
        for handler in handlers:
            self.assertIn('header X-Testagram-Service "testagram-federation-disabled"', handler)
            self.assertIn("respond \"Federation is disabled until locked G3 protocol acceptance passes.\" 503", handler)

    def test_apex_edge_health_is_available_without_enabling_federation(self):
        config = CADDYFILE.read_text(encoding="utf-8")
        self.assertEqual(config.count('handle /_testagram/edge-health {'), 2)
        self.assertIn('"service":"testagram-apex-edge"', config)
        self.assertIn("Federation is disabled until locked G3 protocol acceptance passes.", config)


if __name__ == "__main__":
    unittest.main()
