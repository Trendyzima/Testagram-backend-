import importlib.util
import unittest
from datetime import datetime, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location(
    "instabox_machine_lifecycle", ROOT / "scripts/instabox-machine-lifecycle.py"
)
LIFECYCLE = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
SPEC.loader.exec_module(LIFECYCLE)


class InstaBoxMachineLifecycleTests(unittest.TestCase):
    def machine(self, **updates):
        value = {
            "name": "testagramdb",
            "state": "running",
            "desiredState": "running",
            "operationId": None,
            "autoSuspendedAt": None,
            "cooldownUntil": None,
        }
        value.update(updates)
        return value

    def test_running_machine_is_not_restarted(self):
        self.assertEqual(LIFECYCLE.decide(self.machine())["action"], "none")

    def test_idle_auto_suspended_machine_uses_dedicated_wake(self):
        result = LIFECYCLE.decide(self.machine(
            state="suspended",
            autoSuspendedAt="2026-12-02T09:30:00Z",
        ))
        self.assertEqual(result["action"], "wake")
        self.assertIn("automatic idle suspension", result["reason"])

    def test_unexpected_stopped_machine_starts_only_when_desired_running(self):
        self.assertEqual(LIFECYCLE.decide(self.machine(state="stopped"))["action"], "start")

    def test_manual_pause_is_not_overridden(self):
        with self.assertRaisesRegex(ValueError, "desiredState=suspended"):
            LIFECYCLE.decide(self.machine(state="suspended", desiredState="suspended"))

    def test_suspended_without_auto_marker_is_not_resumed(self):
        with self.assertRaisesRegex(ValueError, "without the provider autoSuspendedAt marker"):
            LIFECYCLE.decide(self.machine(state="suspended"))

    def test_manual_stop_is_not_overridden(self):
        with self.assertRaisesRegex(ValueError, "desiredState=stopped"):
            LIFECYCLE.decide(self.machine(state="stopped", desiredState="stopped"))

    def test_active_start_or_resume_operation_is_waited_for(self):
        result = LIFECYCLE.decide(self.machine(state="resuming", operationId="op-123"))
        self.assertEqual(result["action"], "wait")

    def test_conflicting_lifecycle_operation_is_not_interrupted(self):
        with self.assertRaisesRegex(ValueError, "operation op-123 is active"):
            LIFECYCLE.decide(self.machine(state="suspending", operationId="op-123"))

    def test_max_runtime_cooldown_prevents_wake_and_reports_retry_time(self):
        now = datetime(2026, 12, 2, 10, 0, tzinfo=timezone.utc)
        with self.assertRaisesRegex(ValueError, "cooldown is active"):
            LIFECYCLE.decide(
                self.machine(
                    state="suspended",
                    autoSuspendedAt="2026-12-02T09:50:00Z",
                    cooldownUntil="2026-12-02T10:05:00Z",
                ),
                now=now,
            )

    def test_malformed_cooldown_fails_closed(self):
        with self.assertRaisesRegex(ValueError, "cooldownUntil is not a valid"):
            LIFECYCLE.decide(self.machine(cooldownUntil="tomorrow"))

    def test_transitional_state_without_operation_fails_closed(self):
        with self.assertRaisesRegex(ValueError, "without an operation ID"):
            LIFECYCLE.decide(self.machine(state="starting"))


    def test_deployment_workflow_uses_wake_for_auto_pause_and_preserves_manual_intent(self):
        workflow = (ROOT / ".github/workflows/instabox-deploy.yml").read_text()
        self.assertGreaterEqual(workflow.count("scripts/instabox-machine-lifecycle.py"), 2)
        self.assertGreaterEqual(workflow.count('/wake"'), 2)
        self.assertIn('lifecycle_endpoint="$API/v1/machines/$machine_id/wake"', workflow)
        self.assertIn('lifecycle_endpoint="$API/v1/machines/$machine_id/start"', workflow)
        self.assertIn("desired_state", workflow)
        self.assertIn("respecting operator intent", workflow)
        self.assertNotIn('if [[ "$state" != "running" ]]; then', workflow)

if __name__ == "__main__":
    unittest.main()
