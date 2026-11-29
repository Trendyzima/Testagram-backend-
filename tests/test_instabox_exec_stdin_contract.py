from pathlib import Path
import unittest


ROOT = Path(__file__).resolve().parents[1]
SCRIPT = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
TRANSPORT = (ROOT / "scripts/instabox-exec.py").read_text()


class InstaBoxExecStdinContractTests(unittest.TestCase):
    def test_remote_script_uses_bounded_stdin_and_shared_transport(self):
        self.assertIn('remote_command_bytes="$(LC_ALL=C printf \'%s\' "$REMOTE_COMMAND" | wc -c', SCRIPT)
        self.assertIn("(( remote_command_bytes > 1048576 ))", SCRIPT)
        self.assertIn('--arg cmd "bash -s"', SCRIPT)
        self.assertIn('--arg stdin "$REMOTE_COMMAND"', SCRIPT)
        self.assertIn("'{cmd:$cmd,stdin:$stdin,envs:{", SCRIPT)
        self.assertIn('python3 "$SCRIPT_DIR/instabox-exec.py" "$MACHINE_ID"', SCRIPT)
        self.assertNotIn('curl -X POST -H "X-API-Key: $INSTABOX_API_KEY" \\\n  -H "Content-Type: application/json" \\\n  --data-binary @-', SCRIPT)

    def test_exec_request_is_not_retried_after_ambiguous_outcome(self):
        self.assertIn("execution outcome may be unknown. Do not retry automatically.", SCRIPT)
        self.assertNotIn('curl --retry 3 --retry-all-errors --retry-delay 2 -fsS -X POST', SCRIPT)

    def test_http_error_is_reported_without_dumping_provider_body(self):
        self.assertIn('if ! printf \'%s\' "$payload" | python3 "$SCRIPT_DIR/instabox-exec.py" "$MACHINE_ID" 120 > "$response_file"; then', SCRIPT)
        self.assertIn("InstaBox rejected or could not complete remote deployment exec", SCRIPT)
        self.assertIn("request_id", SCRIPT)
        self.assertNotIn('head -c 1000 "$response_file"', SCRIPT)

    def test_transport_validates_exactly_one_command_and_uses_bearer(self):
        self.assertIn("has_cmd == has_argv", TRANSPORT)
        self.assertIn('"Authorization": f"Bearer {token}"', TRANSPORT)
        self.assertIn('"Content-Length": str(len(raw))', TRANSPORT)


if __name__ == "__main__":
    unittest.main()
