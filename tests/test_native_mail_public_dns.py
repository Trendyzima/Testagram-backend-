import importlib.util
import pathlib
import threading
import unittest


ROOT = pathlib.Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location(
    "verify_native_mail_public_dns",
    ROOT / "scripts" / "verify_native_mail_public_dns.py",
)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class NativeMailPublicDNSTests(unittest.TestCase):
    def setUp(self):
        self.ip = "8.8.8.8"
        # Syntactically valid fixture length; no private key material is used.
        self.public_key = "A" * 392
        self.records = {
            ("mail.testagram.site", "A"): [{"type": 1, "data": self.ip}],
            ("bounces.testagram.site", "MX"): [
                {"type": 15, "data": "10 route1.mx.cloudflare.net."},
                {"type": 15, "data": "20 route2.mx.cloudflare.net."},
                {"type": 15, "data": "30 route3.mx.cloudflare.net."},
            ],
            ("bounces.testagram.site", "TXT"): [
                {"type": 16, "data": '"v=spf1 ip4:8.8.8.8 include:_spf.mx.cloudflare.net ~all"'},
            ],
            ("tg2026._domainkey.testagram.site", "TXT"): [
                {"type": 16, "data": f'"v=DKIM1; k=rsa; p={self.public_key}"'},
            ],
            ("_dmarc.testagram.site", "TXT"): [
                {"type": 16, "data": '"v=DMARC1; p=none; adkim=r; aspf=r"'},
            ],
        }

    def lookup(self, endpoint, name, record_type):
        return {
            "Status": 0,
            "Answer": self.records.get((name, record_type), []),
        }

    def test_public_dns_gate_accepts_both_independent_resolvers(self):
        result = MODULE.verify_public_dns(
            self.ip,
            self.public_key,
            lookup=self.lookup,
            sleep=lambda _: None,
        )
        self.assertEqual(result["status"], "accepted")
        self.assertEqual(result["resolvers"], ["Cloudflare", "Google"])
        self.assertIn("Testagram DKIM", result["records"])

    def test_rejects_spf_that_does_not_authorize_instabox_and_cloudflare(self):
        self.records[("bounces.testagram.site", "TXT")] = [
            {"type": 16, "data": '"v=spf1 ~all"'},
        ]
        with self.assertRaisesRegex(RuntimeError, "SPF"):
            MODULE.verify_resolver("https://resolver.invalid", self.ip, self.public_key, self.lookup)

    def test_rejects_dkim_key_mismatch_and_valid_key_with_suffix(self):
        for published_key in ("wrong", self.public_key + "attacker"):
            with self.subTest(published_key=published_key[:16]):
                self.records[("tg2026._domainkey.testagram.site", "TXT")] = [
                    {"type": 16, "data": f'"v=DKIM1; k=rsa; p={published_key}"'},
                ]
                with self.assertRaisesRegex(RuntimeError, "DKIM"):
                    MODULE.verify_resolver("https://resolver.invalid", self.ip, self.public_key, self.lookup)

    def test_rejects_missing_cloudflare_bounce_mx(self):
        self.records[("bounces.testagram.site", "MX")] = [
            {"type": 15, "data": "10 mail.testagram.site."},
        ]
        with self.assertRaisesRegex(RuntimeError, "MX"):
            MODULE.verify_resolver("https://resolver.invalid", self.ip, self.public_key, self.lookup)

    def test_rejects_lookalike_and_extra_bounce_mx_hosts(self):
        self.records[("bounces.testagram.site", "MX")] = [
            {"type": 15, "data": "10 route1.mx.cloudflare.net."},
            {"type": 15, "data": "20 route2.mx.cloudflare.net.attacker.example."},
            {"type": 15, "data": "30 route3.mx.cloudflare.net."},
        ]
        with self.assertRaisesRegex(RuntimeError, "exactly the three canonical"):
            MODULE.verify_resolver("https://resolver.invalid", self.ip, self.public_key, self.lookup)

    def test_public_gate_retries_propagation_failures(self):
        first_failure_pending = True
        lock = threading.Lock()

        def delayed_lookup(endpoint, name, record_type):
            nonlocal first_failure_pending
            with lock:
                if first_failure_pending:
                    first_failure_pending = False
                    raise OSError("resolver has not observed the new record")
            return self.lookup(endpoint, name, record_type)

        result = MODULE.verify_public_dns(
            self.ip,
            self.public_key,
            lookup=delayed_lookup,
            sleep=lambda _: None,
        )
        self.assertEqual(result["status"], "accepted")

    def test_rejects_non_global_or_malformed_sender_identity(self):
        with self.assertRaises(ValueError):
            MODULE.verify_public_dns("127.0.0.1", self.public_key, lookup=self.lookup, sleep=lambda _: None)
        with self.assertRaises(ValueError):
            MODULE.verify_public_dns(self.ip, "short", lookup=self.lookup, sleep=lambda _: None)


if __name__ == "__main__":
    unittest.main()
