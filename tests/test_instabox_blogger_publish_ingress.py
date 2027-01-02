import hashlib
import hmac
import importlib.util
import io
import json
import os
import sys
import unittest
import urllib.error
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location(
    "verify_instabox_blogger_publish_ingress",
    ROOT / "scripts" / "verify-instabox-blogger-publish-ingress.py",
)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class Response:
    status = 200

    def __enter__(self):
        return self

    def __exit__(self, *_):
        return False

    def read(self, _limit=4096):
        return b'{"ready":true,"publish_state_mutated":false,"role":"blogger-publish-relay"}'


class BloggerPublishIngressTests(unittest.TestCase):
    def env(self):
        return {
            "BLOGGER_PUBLISH_ACCESS_CLIENT_ID": "publish-client-id",
            "BLOGGER_PUBLISH_ACCESS_CLIENT_SECRET": "publish-client-secret",
            "BLOGGER_PUBLISH_HMAC_KEY": "x" * 48,
        }

    def test_signed_readiness_probe_uses_exact_path_and_hmac(self):
        with mock.patch.dict(os.environ, self.env(), clear=False), \
             mock.patch.object(MODULE.urllib.request, "urlopen", return_value=Response()) as urlopen:
            MODULE.verify()
        request = urlopen.call_args.args[0]
        self.assertEqual(request.full_url, MODULE.URL)
        self.assertEqual(request.get_method(), "POST")
        self.assertEqual(request.data, b"{}")
        self.assertEqual(request.get_header("Cf-access-client-id"), "publish-client-id")
        timestamp = request.get_header("X-testagram-timestamp")
        nonce = request.get_header("X-testagram-nonce")
        digest = hashlib.sha256(b"{}").hexdigest()
        canonical = "\n".join(("POST", MODULE.PATH, timestamp, nonce, digest)).encode()
        expected = hmac.new(b"x" * 48, canonical, hashlib.sha256).hexdigest()
        self.assertTrue(hmac.compare_digest(request.get_header("X-testagram-signature"), expected))

    def test_missing_credentials_fail_closed(self):
        with mock.patch.dict(os.environ, {}, clear=True), \
             mock.patch.object(MODULE.urllib.request, "urlopen") as urlopen:
            with self.assertRaisesRegex(RuntimeError, "credentials are incomplete"):
                MODULE.verify()
        urlopen.assert_not_called()

    def test_non_ready_or_mutating_response_is_rejected(self):
        class UnsafeResponse(Response):
            def read(self, _limit=4096):
                return b'{"ready":true,"mutated":true,"role":"blogger-publish-relay"}'
        with mock.patch.dict(os.environ, self.env(), clear=False), \
             mock.patch.object(MODULE.urllib.request, "urlopen", return_value=UnsafeResponse()):
            with self.assertRaisesRegex(RuntimeError, "did not confirm the safe relay"):
                MODULE.verify()

    def test_access_denial_is_not_accepted(self):
        error = urllib.error.HTTPError(MODULE.URL, 403, "denied", {}, io.BytesIO(b"denied"))
        with mock.patch.dict(os.environ, self.env(), clear=False), \
             mock.patch.object(MODULE.urllib.request, "urlopen", side_effect=error):
            with self.assertRaisesRegex(RuntimeError, "expected 200"):
                MODULE.verify()


if __name__ == "__main__":
    unittest.main()
