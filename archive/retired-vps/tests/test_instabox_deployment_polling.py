from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
WORKFLOW = (ROOT / ".github/workflows/instabox-deploy.yml").read_text(encoding="utf-8")
DEPLOY_SCRIPT = (ROOT / "scripts/start-instabox-deployment.sh").read_text(encoding="utf-8")


class InstaBoxDeploymentPollingTests(unittest.TestCase):
    def test_transient_control_plane_failures_are_retried(self):
        step = WORKFLOW.split("- name: Wait for deployment and report logs", 1)[1].split("\n      - name:", 1)[0]
        self.assertIn('python3 scripts/instabox-exec.py "$MACHINE_ID" 20', step)
        self.assertIn('2>"$RUNNER_TEMP/instabox-poll-curl.err"', step)
        self.assertIn("InstaBox control plane is temporarily unreachable", step)
        self.assertIn("sleep 25", step)
        self.assertIn("continue", step)

    def test_non_execution_responses_retry_and_real_remote_failure_stays_fatal(self):
        step = WORKFLOW.split("- name: Wait for deployment and report logs", 1)[1].split("\n      - name:", 1)[0]
        self.assertIn('has("exitCode")', step)
        self.assertIn("non-execution response", step)
        self.assertIn("Remote deployment failed. Review the machine deployment log.", step)

    def test_env_writer_trims_surrounding_whitespace_before_sourcing(self):
        start = DEPLOY_SCRIPT.index("write_env_value() {")
        end = DEPLOY_SCRIPT.index("\n}", start) + 2
        writer = DEPLOY_SCRIPT[start:end]
        self.assertIn("sed 's/^[[:space:]]*//; s/[[:space:]]*$//'", writer)
        self.assertLess(writer.index("value=\"$(printf"), writer.index("escaped_value="))
        with tempfile.TemporaryDirectory() as directory:
            env_file = Path(directory) / ".env"
            env_file.write_text("EXISTING=value\n", encoding="utf-8")
            subprocess.run(
                [
                    "bash", "-c",
                    f'BASE_ENV="$1"; {writer}; write_env_value "$2" "$3"',
                    "test", str(env_file), "TESTAGRAM_WEBAUTHN_RPID",
                    "  ops.testagram.site  \r\n",
                ],
                check=True,
                capture_output=True,
                text=True,
            )
            self.assertIn(
                "TESTAGRAM_WEBAUTHN_RPID=ops.testagram.site",
                env_file.read_text(encoding="utf-8"),
            )


    def test_machine_lifecycle_reports_http_error_body_without_retrying_permanent_4xx(self):
        step = WORKFLOW.split("- name: Resolve and start the InstaBox machine", 1)[1].split("\n      - name:", 1)[0]
        self.assertIn('machine_status="$(curl --silent', step)
        self.assertIn('lifecycle_status="$(curl --silent', step)
        self.assertIn("HTTP $machine_status", step)
        self.assertIn("HTTP $lifecycle_status", step)
        self.assertIn('lifecycle_endpoint="$API/v1/machines/$machine_id/wake"', step)
        self.assertIn('lifecycle_endpoint="$API/v1/machines/$machine_id/start"', step)
        self.assertIn("scripts/instabox-machine-lifecycle.py", step)
        self.assertIn("--retry 3 --retry-connrefused", step)
        lifecycle_request = step.split('lifecycle_status="$(curl', 1)[1].split('lifecycle_payload=', 1)[0]
        self.assertNotIn("--retry-all-errors", lifecycle_request)

    def test_diagnostic_wake_uses_the_same_auto_suspend_policy(self):
        step = WORKFLOW.split("- name: Validate InstaBox diagnostic access", 1)[1].split(
            "- name: Inspect actual InstaBox SMTP egress", 1
        )[0]
        self.assertIn("scripts/instabox-machine-lifecycle.py", step)
        self.assertIn('lifecycle_endpoint="https://api.instabox.sh/v1/machines/$INSTABOX_MACHINE_ID/wake"', step)
        self.assertIn('lifecycle_endpoint="https://api.instabox.sh/v1/machines/$INSTABOX_MACHINE_ID/start"', step)
        self.assertIn('if [[ "$desired_state" != "running" ]]', step)
        self.assertIn('if [[ "$actual_machine_name" != "$INSTABOX_MACHINE_NAME" ]]', step)
        self.assertNotIn('if [[ "$state" != "running" || "$ready" != "true" ]]; then', step)

    def test_success_marker_is_still_required(self):
        step = WORKFLOW.split("- name: Wait for deployment and report logs", 1)[1].split("\n      - name:", 1)[0]
        self.assertIn("DEPLOY_EXIT=0", step)
        self.assertIn("DEPLOY_EXIT=", step)


if __name__ == "__main__":
    unittest.main()
