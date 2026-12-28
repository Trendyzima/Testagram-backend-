import importlib.util
import json
import pathlib
import unittest
from unittest.mock import patch
from urllib.parse import urlparse

ROOT = pathlib.Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "scripts/instabox-video-ingest-wake.py"
SPEC = importlib.util.spec_from_file_location("instabox_video_ingest_wake", SCRIPT)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class FakeResponse:
    def __init__(self, value):
        self.raw = json.dumps(value).encode()

    def __enter__(self):
        return self

    def __exit__(self, *_args):
        return False

    def read(self, _limit):
        return self.raw


class InstaBoxVideoIngestWakeTests(unittest.TestCase):
    def setUp(self):
        self.machine = {
            "id": "m_abcdefghijklmnopqrstuvwxyz",
            "name": "lucky-tiger-0935",
            "state": "suspended",
            "desiredState": "suspended",
            "autoSuspendedAt": "2026-12-28T06:38:46Z",
            "cooldownUntil": None,
            "operationId": None,
            "runtime": {"ready": False},
        }
        self.calls = []

    def run_script(self, responses):
        def fake_urlopen(req, timeout):
            self.calls.append((req, timeout))
            path = urlparse(req.full_url).path
            method = req.get_method()
            value = responses(method, path, req)
            return FakeResponse(value)

        with patch.dict("os.environ", {
            "INSTABOX_API_KEY": "test-api-key",
            "INSTABOX_MACHINE_NAME": "lucky-tiger-0935",
            "GITHUB_RUN_ID": "12345",
            "GITHUB_RUN_ATTEMPT": "1",
        }), patch.object(MODULE.urllib.request, "urlopen", side_effect=fake_urlopen):
            return MODULE.main()

    def test_wakes_only_auto_suspended_machine_and_waits_for_readiness(self):
        def responses(method, path, req):
            if method == "GET" and path == "/v1/machines/lucky-tiger-0935":
                if len(self.calls) == 1:
                    return self.machine
                return {**self.machine, "state": "running", "runtime": {"ready": True}}
            if method == "POST" and path == "/v1/machines/m_abcdefghijklmnopqrstuvwxyz/exec":
                self.assertEqual(json.loads(req.data), {"argv": ["true"], "timeoutSeconds": 30})
                self.assertIsNone(req.get_header("Idempotency-key"))
                return {"stdout": "", "stderr": "", "exitCode": 0, "timedOut": False}
            self.fail(f"unexpected provider request: {method} {path}")

        self.assertEqual(self.run_script(responses), 0)
        self.assertEqual([call[0].get_method() for call in self.calls], ["GET", "POST", "GET"])

    def test_refuses_manual_pause_without_provider_marker(self):
        self.machine["autoSuspendedAt"] = None

        def responses(method, path, _req):
            self.assertEqual((method, path), ("GET", "/v1/machines/lucky-tiger-0935"))
            return self.machine

        with self.assertRaisesRegex(RuntimeError, "automatic idle pause"):
            self.run_script(responses)
        self.assertEqual(len(self.calls), 1)

    def test_refuses_future_provider_cooldown(self):
        self.machine["cooldownUntil"] = "2999-01-01T00:00:00Z"

        def responses(method, path, _req):
            self.assertEqual((method, path), ("GET", "/v1/machines/lucky-tiger-0935"))
            return self.machine

        with self.assertRaisesRegex(RuntimeError, "cooldown is active"):
            self.run_script(responses)
        self.assertEqual(len(self.calls), 1)

    def test_refuses_existing_operation_for_another_machine(self):
        self.machine["operationId"] = "op_other"

        def responses(method, path, _req):
            if method == "GET" and path == "/v1/machines/lucky-tiger-0935":
                return self.machine
            if method == "GET" and path == "/v1/operations/op_other":
                return {"id": "op_other", "state": "running", "machineId": "m_some_other_machine"}
            self.fail(f"unexpected provider request: {method} {path}")

        with self.assertRaisesRegex(RuntimeError, "different machine"):
            self.run_script(responses)
        self.assertEqual(len(self.calls), 2)


if __name__ == "__main__":
    unittest.main()
