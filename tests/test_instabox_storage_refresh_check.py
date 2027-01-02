import importlib.util
import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location(
    "instabox_storage_refresh_check",
    ROOT / "scripts" / "instabox-storage-refresh-check.py",
)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class Response:
    def __init__(self, value):
        self.value = value

    def __enter__(self):
        return self

    def __exit__(self, *_):
        return False

    def read(self, _limit=1024 * 1024):
        return json.dumps(self.value).encode()


class StorageRefreshCheckTests(unittest.TestCase):
    def test_running_provider_ready_machine_is_eligible(self):
        with mock.patch.object(MODULE.urllib.request, "urlopen", return_value=Response({
            "id": "m_abcdefghijklmnopqrstuvwxyz", "name": "lucky-tiger-0935",
            "state": "running", "runtime": {"ready": True},
        })):
            self.assertTrue(MODULE.check("api-key", "lucky-tiger-0935")["ready"])

    def test_suspended_machine_is_skipped_without_waking(self):
        with mock.patch.object(MODULE.urllib.request, "urlopen", return_value=Response({
            "id": "m_abcdefghijklmnopqrstuvwxyz", "name": "lucky-tiger-0935",
            "state": "suspended", "runtime": {"ready": False},
        })):
            self.assertFalse(MODULE.check("api-key", "lucky-tiger-0935")["ready"])

    def test_machine_identity_mismatch_fails_closed(self):
        with mock.patch.object(MODULE.urllib.request, "urlopen", return_value=Response({
            "id": "m_abcdefghijklmnopqrstuvwxyz", "name": "different-machine",
            "state": "running", "runtime": {"ready": True},
        })):
            with self.assertRaisesRegex(RuntimeError, "identity"):
                MODULE.check("api-key", "lucky-tiger-0935")


if __name__ == "__main__":
    unittest.main()
