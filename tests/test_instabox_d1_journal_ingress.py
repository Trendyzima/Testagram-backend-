import hashlib
import hmac
import io
import json
import os
import sys
import unittest
import urllib.error
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import importlib.util

SPEC = importlib.util.spec_from_file_location(
    "verify_instabox_d1_journal_ingress",
    ROOT / "scripts" / "verify-instabox-d1-journal-ingress.py",
)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class Response:
    status = 400

    def __enter__(self):
        return self

    def __exit__(self, *_):
        return False

    def read(self, _limit=4096):
        return b'{"error":"invalid_command"}'


class D1JournalPrivateIngressTests(unittest.TestCase):
    def env(self):
        return {
            "D1_JOURNAL_ACCESS_CLIENT_ID": "access-client-id",
            "D1_JOURNAL_ACCESS_CLIENT_SECRET": "access-client-secret",
            "D1_JOURNAL_HMAC_KEY": "x" * 48,
        }

    def test_valid_probe_uses_exact_path_access_headers_and_hmac(self):
        with mock.patch.dict(os.environ, self.env(), clear=False), \
             mock.patch.object(MODULE.urllib.request, "urlopen", return_value=Response()) as urlopen:
            MODULE.verify()
        request = urlopen.call_args.args[0]
        self.assertEqual(request.full_url, "https://ingest.blueski.top/v1/journal/commands")
        self.assertEqual(request.get_method(), "POST")
        self.assertEqual(request.data, b"{}")
        self.assertEqual(request.get_header("Cf-access-client-id"), "access-client-id")
        self.assertEqual(request.get_header("Cf-access-client-secret"), "access-client-secret")
        timestamp = request.get_header("X-testagram-timestamp")
        nonce = request.get_header("X-testagram-nonce")
        signature = request.get_header("X-testagram-signature")
        digest = hashlib.sha256(b"{}").hexdigest()
        canonical = "\n".join(("POST", "/v1/journal/commands", timestamp, nonce, digest)).encode()
        expected = hmac.new(b"x" * 48, canonical, hashlib.sha256).hexdigest()
        self.assertTrue(hmac.compare_digest(signature, expected))

    def test_missing_credentials_fail_before_network(self):
        with mock.patch.dict(os.environ, {}, clear=True), \
             mock.patch.object(MODULE.urllib.request, "urlopen") as urlopen:
            with self.assertRaisesRegex(RuntimeError, "credentials are incomplete"):
                MODULE.verify()
        urlopen.assert_not_called()

    def test_access_or_hmac_failure_is_not_accepted(self):
        error = urllib.error.HTTPError(
            MODULE.URL, 401, "unauthorized", {}, io.BytesIO(b"secret-provider-body")
        )
        with mock.patch.dict(os.environ, self.env(), clear=False), \
             mock.patch.object(MODULE.urllib.request, "urlopen", side_effect=error):
            with self.assertRaisesRegex(RuntimeError, "expected authenticated HTTP 400"):
                MODULE.verify()

    def test_success_requires_authenticated_command_validator_rejection(self):
        class WrongResponse(Response):
            def read(self, _limit=4096):
                return b'{"error":"unauthorized"}'
        with mock.patch.dict(os.environ, self.env(), clear=False), \
             mock.patch.object(MODULE.urllib.request, "urlopen", return_value=WrongResponse()):
            with self.assertRaisesRegex(RuntimeError, "did not reach the authenticated command validator"):
                MODULE.verify()


if __name__ == "__main__":
    unittest.main()
