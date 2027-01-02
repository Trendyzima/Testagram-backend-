import contextlib
import importlib.util
import io
import json
import os
import pathlib
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer

ROOT = pathlib.Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "scripts/instabox-video-ingest-inspect.py"
SPEC = importlib.util.spec_from_file_location("instabox_video_ingest_inspect", SCRIPT)
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)


class CaptureHandler(BaseHTTPRequestHandler):
    calls = []
    machine_state = "running"
    machine_desired_state = "running"
    auto_suspended_at = None

    def _send(self, status, payload):
        raw = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        type(self).calls.append(("GET", self.path, self.headers.get("X-API-Key")))
        if self.path == "/v1/machines/lucky-tiger-0935":
            return self._send(200, {
                "id": "m_abcdefghijklmnopqrstuvwxyz",
                "name": "lucky-tiger-0935",
                "state": type(self).machine_state,
                "desiredState": type(self).machine_desired_state,
                "autoSuspendedAt": type(self).auto_suspended_at,
                "spec": {"vcpus": 4, "memMiB": 8192},
                "storage": {"sizeGiB": 20, "mountPath": "/data"},
                "runtime": {"ready": True},
            })
        if self.path == "/error":
            return self._send(401, {"message": "provider-error-body-must-not-be-logged"})
        return self._send(404, {"message": "not found"})

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(length))
        type(self).calls.append(("POST", self.path, self.headers.get("Authorization"), body))
        self._send(200, {
            "stdout": "video_worker_container=absent\\n",
            "stderr": "",
            "exitCode": 0,
            "timedOut": False,
            "truncated": False,
        })

    def log_message(self, *_args):
        pass


class InstaBoxVideoIngestInspectionTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = HTTPServer(("127.0.0.1", 0), CaptureHandler)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()
        MODULE.API = f"http://127.0.0.1:{cls.server.server_port}"

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()

    def setUp(self):
        CaptureHandler.calls = []
        CaptureHandler.machine_state = "running"
        CaptureHandler.machine_desired_state = "running"
        CaptureHandler.auto_suspended_at = None
        self.env = {
            "INSTABOX_READONLY_API_KEY": "readonly-test-key",
            "INSTABOX_API_KEY": "exec-test-key",
            "INSTABOX_MACHINE_NAME": "lucky-tiger-0935",
        }

    def run_main(self):
        old = {key: os.environ.get(key) for key in self.env}
        os.environ.update(self.env)
        output = io.StringIO()
        try:
            with contextlib.redirect_stdout(output):
                code = MODULE.main()
            return code, output.getvalue()
        finally:
            for key, value in old.items():
                if value is None:
                    os.environ.pop(key, None)
                else:
                    os.environ[key] = value

    def test_uses_scoped_machine_read_then_fixed_exec(self):
        code, output = self.run_main()
        self.assertEqual(code, 0)
        self.assertIn("video_worker_container=absent", output)
        self.assertEqual([call[0] for call in CaptureHandler.calls], ["GET", "POST"])
        self.assertEqual(CaptureHandler.calls[0][1], "/v1/machines/lucky-tiger-0935")
        self.assertEqual(CaptureHandler.calls[0][2], "readonly-test-key")
        method, path, auth, body = CaptureHandler.calls[1]
        self.assertEqual(method, "POST")
        self.assertEqual(path, "/v1/machines/m_abcdefghijklmnopqrstuvwxyz/exec")
        self.assertEqual(auth, "Bearer exec-test-key")
        self.assertEqual(body["timeoutSeconds"], 90)
        self.assertEqual(body["argv"][:2], ["bash", "-lc"])
        command = body["argv"][2]
        self.assertIn("docker ps -a", command)
        self.assertIn("df -hT / /data", command)
        self.assertIn("du -x -h --max-depth=1 /data", command)
        self.assertIn("ss -ltnp 'sport = :3000'", command)
        self.assertIn("ps -eo pid,ppid,user,stat,comm", command)
        self.assertIn("/readyz", command)
        self.assertIn("hmac_key_file=absent", command)
        self.assertIn("BLOGGER_PUBLISH_RELAY_ENABLED", command)
        self.assertIn('awk -F=', command)
        self.assertIn("blogger_publish_state_mount=present", command)
        self.assertIn("blogger_publish_access_id_mount=present", command)
        self.assertIn("blogger_publish_access_secret_mount=present", command)
        self.assertIn("blogger_publish_hmac_mount=present", command)
        self.assertNotIn("docker inspect --format '{{json .Config.Env}}'", command)
        self.assertNotIn("cat /run/secrets", command)
        self.assertIn("cloudflared_binary=absent", command)
        self.assertIn("=== WORKSPACE REPOSITORY MIRRORS (READ ONLY METADATA) ===", command)
        self.assertIn("find /data/workspace", command)
        self.assertIn('remote get-url', command)
        self.assertIn("branch --show-current", command)
        for forbidden in ("git fetch", "git pull", "git push", "git clone", "git reset --hard"):
            self.assertNotIn(forbidden, command)
        for forbidden in ("docker compose up", "docker compose down", "docker system prune", "rm -rf", "systemctl restart"):
            self.assertNotIn(forbidden, command)

    def test_classifies_provider_idle_auto_pause_as_recoverable_without_mutating_machine(self):
        CaptureHandler.machine_state = "suspended"
        CaptureHandler.machine_desired_state = "suspended"
        CaptureHandler.auto_suspended_at = "2026-12-28T06:38:46Z"
        code, output = self.run_main()
        self.assertEqual(code, 0)
        self.assertIn("machine_lifecycle=provider_auto_pause", output)
        self.assertIn("recovery_action=authenticated_exec_auto_resume", output)
        self.assertIn("authenticated_exec_auto_resume", output)
        self.assertEqual([call[0] for call in CaptureHandler.calls], ["GET"])

    def test_refuses_manual_pause_without_auto_suspension_marker(self):
        CaptureHandler.machine_state = "suspended"
        CaptureHandler.machine_desired_state = "suspended"
        CaptureHandler.auto_suspended_at = None
        with self.assertRaises(SystemExit):
            self.run_main()
        self.assertEqual([call[0] for call in CaptureHandler.calls], ["GET"])

    def test_reuses_existing_full_access_key_when_readonly_key_is_absent(self):
        self.env["INSTABOX_READONLY_API_KEY"] = ""
        code, output = self.run_main()
        self.assertEqual(code, 0)
        self.assertEqual(CaptureHandler.calls[0][2], "exec-test-key")
        self.assertEqual(CaptureHandler.calls[1][2], "Bearer exec-test-key")
        self.assertNotIn("exec-test-key", output)

    def test_never_prints_credentials(self):
        code, output = self.run_main()
        self.assertEqual(code, 0)
        self.assertNotIn("readonly-test-key", output)
        self.assertNotIn("exec-test-key", output)

    def test_provider_error_body_is_not_echoed_to_logs(self):
        error = io.StringIO()
        with contextlib.redirect_stderr(error):
            with self.assertRaises(SystemExit):
                MODULE.request_json("/error", key="readonly-test-key", auth="")
        self.assertIn("HTTP 401", error.getvalue())
        self.assertNotIn("provider-error-body-must-not-be-logged", error.getvalue())


class BloggerPublishRelayReleaseBoundaryTests(unittest.TestCase):
    def setUp(self):
        self.workflow = (ROOT / ".github/workflows/instabox-video-ingest-wake.yml").read_text(encoding="utf-8")

    def test_image_publication_stays_non_deploying_but_verified_main_preflight_promotes_stack(self):
        release = self.workflow.split('if [[ "$GITHUB_EVENT_NAME" == "workflow_run" ]]; then', 1)[1]
        release = release.split('if [[ "$GITHUB_EVENT_NAME" == "repository_dispatch" ]]; then', 1)[0]
        self.assertIn('if [[ "$WORKFLOW_RUN_NAME" == "InstaBox continuity wake and read-only preflight" ]]', release)
        self.assertIn("Main-branch read-only continuity preflight passed", release)
        self.assertIn('echo "pending=true" >> "$GITHUB_OUTPUT"', release)
        self.assertIn('echo "force_wake=true" >> "$GITHUB_OUTPUT"', release)
        self.assertIn('echo "source=preflight" >> "$GITHUB_OUTPUT"', release)
        self.assertIn("image publication alone does not trigger production deployment", release)
        self.assertIn('echo "pending=false" >> "$GITHUB_OUTPUT"', release)
        self.assertIn("if: needs.check.outputs.pending == 'true'", self.workflow)

    def test_main_signed_quota_wake_and_manual_dispatch_remain_separate_authorized_paths(self):
        dispatch = self.workflow.split('if [[ "$GITHUB_EVENT_NAME" == "repository_dispatch" ]]; then', 1)[1]
        dispatch = dispatch.split('status="$(curl', 1)[0]
        self.assertIn('echo "pending=true" >> "$GITHUB_OUTPUT"', dispatch)
        self.assertIn('echo "source=dispatch" >> "$GITHUB_OUTPUT"', dispatch)
        self.assertIn("force_wake", self.workflow)
        self.assertIn("workflow_dispatch:", self.workflow)

    def test_blogger_publish_relay_is_disabled_by_default_and_uses_dedicated_service_secrets(self):
        self.assertIn("BLOGGER_PUBLISH_RELAY_ENABLED:", self.workflow)
        self.assertIn("|| 'false'", self.workflow)
        for name in ("BLOGGER_PUBLISH_ACCESS_CLIENT_ID", "BLOGGER_PUBLISH_ACCESS_CLIENT_SECRET", "BLOGGER_PUBLISH_HMAC_KEY"):
            self.assertIn(name, self.workflow)
        self.assertIn('if [[ "$BLOGGER_PUBLISH_RELAY_ENABLED" == "true" ]]; then', self.workflow)
        self.assertIn("BLOGGER_PUBLISH_ACCESS_CLIENT_ID_HOST_FILE=/data/blueski-blogger-publish/access_client_id", self.workflow)
        self.assertIn("BLOGGER_PUBLISH_ACCESS_CLIENT_SECRET_HOST_FILE=/data/blueski-blogger-publish/access_client_secret", self.workflow)
        self.assertIn("BLOGGER_PUBLISH_HMAC_KEY_HOST_FILE=/data/blueski-blogger-publish/hmac_key", self.workflow)
        for forbidden in ("BLOGGER_PUBLISH_ACCESS_TOKEN", "BLOGGER_PUBLISH_POST_CONTENT", "BLOGGER_PUBLISH_REFRESH_TOKEN"):
            self.assertNotIn(forbidden, self.workflow)




    def test_federation_relay_access_files_are_mapped_only_when_relay_is_enabled(self):
        env_template = self.workflow.split('cat > "$env_file" <<EOF', 1)[1].split("\n          EOF", 1)[0]
        self.assertNotIn("FEDERATION_RELAY_HMAC_KEY_HOST_FILE=", env_template)
        self.assertNotIn("FEDERATION_RELAY_ACCESS_CLIENT_ID_HOST_FILE=", env_template)
        self.assertNotIn("FEDERATION_RELAY_ACCESS_CLIENT_SECRET_HOST_FILE=", env_template)

        federation_env = self.workflow.split('cat > "$env_file" <<EOF', 1)[1].split(
            'if [[ "$BLOGGER_PUBLISH_RELAY_ENABLED" == "true" ]]; then', 1
        )[0]
        self.assertIn('if [[ "$FEDERATION_RELAY_ENABLED" == "true" ]]; then', federation_env)
        enabled_block = federation_env.split(
            'if [[ "$FEDERATION_RELAY_ENABLED" == "true" ]]; then', 1
        )[1].split("\n          fi", 1)[0]
        for value in (
            "FEDERATION_RELAY_HMAC_KEY_HOST_FILE=/data/blueski-video-ingest/federation_relay_hmac_key",
            "FEDERATION_RELAY_ACCESS_CLIENT_ID_HOST_FILE=/data/blueski-video-ingest/federation_relay_access_client_id",
            "FEDERATION_RELAY_ACCESS_CLIENT_SECRET_HOST_FILE=/data/blueski-video-ingest/federation_relay_access_client_secret",
        ):
            self.assertIn(value, enabled_block)

        compose = (ROOT / "docker-compose.yml").read_text(encoding="utf-8")
        placeholder = ROOT / "deploy" / "secrets" / "relay-disabled-placeholder"
        self.assertTrue(placeholder.is_file(), "disabled relay secrets need an existing Compose placeholder")
        self.assertEqual(placeholder.read_bytes(), b"", "disabled relay placeholder must not contain a credential")
        for name in (
            "FEDERATION_RELAY_HMAC_KEY_HOST_FILE",
            "FEDERATION_RELAY_ACCESS_CLIENT_ID_HOST_FILE",
            "FEDERATION_RELAY_ACCESS_CLIENT_SECRET_HOST_FILE",
        ):
            self.assertIn(
                f"file: ${{{name}:-./deploy/secrets/relay-disabled-placeholder}}",
                compose,
            )

if __name__ == "__main__":
    unittest.main()
