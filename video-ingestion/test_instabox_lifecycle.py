from __future__ import annotations

import importlib.util
import sys
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path

MODULE_PATH = Path(__file__).with_name("instabox-machine-lifecycle.py")
SPEC = importlib.util.spec_from_file_location("testagram_instabox_lifecycle", MODULE_PATH)
assert SPEC is not None and SPEC.loader is not None
lifecycle = importlib.util.module_from_spec(SPEC)
sys.modules[SPEC.name] = lifecycle
SPEC.loader.exec_module(lifecycle)


class InstaBoxLifecycleTests(unittest.TestCase):
    def setUp(self):
        self.now = datetime(2026, 12, 21, 12, 0, tzinfo=timezone.utc)

    def test_running_machine_is_left_running(self):
        result = lifecycle.decide({"state": "running", "desiredState": "running"}, self.now)
        self.assertEqual(result["action"], "none")

    def test_provider_auto_suspended_machine_may_be_woken(self):
        result = lifecycle.decide({
            "state": "suspended",
            "desiredState": "running",
            "autoSuspendedAt": "2026-12-21T11:00:00Z",
        }, self.now)
        self.assertEqual(result["action"], "wake")

    def test_suspended_machine_without_auto_pause_marker_is_not_resumed(self):
        with self.assertRaisesRegex(ValueError, "operator pause"):
            lifecycle.decide({"state": "suspended", "desiredState": "running"}, self.now)

    def test_operator_stopped_machine_is_never_started(self):
        with self.assertRaisesRegex(ValueError, "desiredState=stopped"):
            lifecycle.decide({"state": "stopped", "desiredState": "stopped"}, self.now)

    def test_unexpected_stopped_machine_with_running_intent_can_start(self):
        result = lifecycle.decide({"state": "stopped", "desiredState": "running"}, self.now)
        self.assertEqual(result["action"], "start")

    def test_existing_start_operation_is_not_duplicated(self):
        result = lifecycle.decide({
            "state": "starting",
            "desiredState": "running",
            "operationId": "operation-123",
        }, self.now)
        self.assertEqual(result["action"], "wait")

    def test_untracked_lifecycle_operation_is_rejected(self):
        with self.assertRaisesRegex(ValueError, "operation-123"):
            lifecycle.decide({
                "state": "running",
                "desiredState": "running",
                "operationId": "operation-123",
            }, self.now)

    def test_provider_cooldown_is_respected(self):
        cooldown = (self.now + timedelta(minutes=5)).isoformat()
        with self.assertRaisesRegex(ValueError, "cooldown"):
            lifecycle.decide({
                "state": "suspended",
                "desiredState": "running",
                "autoSuspendedAt": "2026-12-21T11:00:00Z",
                "cooldownUntil": cooldown,
            }, self.now)

    def test_unsafe_machine_states_are_rejected(self):
        for state in ("stopping", "suspending", "deleting", "deleted", "error", "creating"):
            with self.subTest(state=state), self.assertRaises(ValueError):
                lifecycle.decide({"state": state, "desiredState": "running"}, self.now)


if __name__ == "__main__":
    unittest.main()
