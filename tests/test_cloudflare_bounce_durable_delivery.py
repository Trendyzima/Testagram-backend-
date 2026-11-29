import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
WORKER = ROOT / "cloudflare" / "email-bounce-worker" / "src" / "index.ts"
CONFIGS = [
    ROOT / "cloudflare" / "email-bounce-worker" / "wrangler.toml",
    ROOT / "cloudflare" / "email-bounce-worker" / "wrangler-bootstrap.toml",
    ROOT / "cloudflare" / "email-bounce-worker" / "wrangler-probe.toml",
]


class TestDurableBounceDelivery(unittest.TestCase):
    def test_email_handler_persists_original_bytes_before_acknowledging(self):
        source = WORKER.read_text(encoding="utf-8")
        email_handler = source.split("async email(message:", 1)[1]
        self.assertIn("env.BOUNCE_DELIVERIES.idFromName(deliveryId)", email_handler)
        self.assertIn('new Request("https://bounce.internal/enqueue"', email_handler)
        self.assertIn("body: raw", email_handler)
        self.assertIn("accepted.status !== 202", email_handler)
        self.assertNotIn("fetch(env.TESTAGRAM_BOUNCE_INGRESS_URL", email_handler)

    def test_durable_object_persists_bytes_and_schedules_retry_alarms(self):
        source = WORKER.read_text(encoding="utf-8")
        self.assertIn("export class BounceDelivery", source)
        self.assertIn('storage.put("raw", raw)', source)
        self.assertIn('storage.put("record", record)', source)
        self.assertIn("storage.setAlarm(Date.now() + 1000)", source)
        self.assertIn("storage.deleteAll().catch", source)
        self.assertIn("async alarm(): Promise<void>", source)
        self.assertIn('url.pathname === "/health"', source)
        self.assertIn("testagram-bounce-health-v1", source)
        self.assertIn("MAX_DELIVERY_ATTEMPTS = 40", source)
        self.assertIn("MAX_DELIVERY_AGE_MS = 14 * 24 * 60 * 60 * 1000", source)
        self.assertIn("retryDelayMs(record.attempts)", source)
        self.assertIn("signedBounceHeaders", source)
        self.assertIn("status = \"dead\"", source)
        self.assertIn("status = \"accepted\"", source)

    def test_every_wrangler_profile_has_the_same_sqlite_durable_object_migration(self):
        for path in CONFIGS:
            config = path.read_text(encoding="utf-8")
            self.assertIn('name = "BOUNCE_DELIVERIES"', config, path.name)
            self.assertIn('class_name = "BounceDelivery"', config, path.name)
            self.assertIn('tag = "v1"', config, path.name)
            self.assertIn('new_sqlite_classes = ["BounceDelivery"]', config, path.name)

    def test_runbook_describes_durable_retries_not_email_worker_exception_retries(self):
        readme = (ROOT / "cloudflare" / "email-bounce-worker" / "README.md").read_text(encoding="utf-8")
        self.assertIn("Durable Object", readme)
        self.assertIn("40 attempts over 14 days", readme)
        self.assertIn("does not rely on undocumented Email Worker exception", readme)


if __name__ == "__main__":
    unittest.main()
