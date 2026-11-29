import http.server
import json
import os
import pathlib
import subprocess
import threading
import unittest

SCRIPT = pathlib.Path(__file__).resolve().parents[1] / "scripts" / "instabox-exec.py"


class CaptureHandler(http.server.BaseHTTPRequestHandler):
    received = None
    status = 200
    response_body = b'{"stdout":"ok","stderr":"","exitCode":0,"timedOut":false,"truncated":false}'

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        type(self).received = {
            "path": self.path,
            "authorization": self.headers.get("Authorization"),
            "content_type": self.headers.get("Content-Type"),
            "content_length": length,
            "body": self.rfile.read(length),
        }
        self.send_response(type(self).status)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(type(self).response_body)

    def log_message(self, *_args):
        pass


class InstaBoxExecTransportTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = http.server.HTTPServer(("127.0.0.1", 0), CaptureHandler)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()
        cls.base = f"http://127.0.0.1:{cls.server.server_port}"

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()

    def run_helper(self, payload):
        env = os.environ.copy()
        env["INSTABOX_API_KEY"] = "unit-test-token"
        env["INSTABOX_API_BASE_URL"] = self.base
        return subprocess.run(
            ["python3", str(SCRIPT), "machine-test"],
            input=json.dumps(payload).encode(),
            capture_output=True,
            env=env,
            check=False,
        )

    def test_sends_exact_json_with_bearer_and_content_length(self):
        payload = {"cmd": "printf 'hello world'", "timeoutSeconds": 17}
        result = self.run_helper(payload)
        self.assertEqual(result.returncode, 0, result.stderr.decode())
        request = CaptureHandler.received
        self.assertEqual(request["path"], "/v1/machines/machine-test/exec")
        self.assertEqual(request["authorization"], "Bearer unit-test-token")
        self.assertEqual(request["content_type"], "application/json")
        self.assertEqual(request["content_length"], len(request["body"]))
        self.assertEqual(json.loads(request["body"]), payload)
        self.assertIn(b'"cmd"', request["body"])

    def test_rejects_both_cmd_and_argv_before_network(self):
        CaptureHandler.received = None
        result = self.run_helper({"cmd": "true", "argv": ["true"]})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b"exactly one", result.stderr)
        self.assertIsNone(CaptureHandler.received)

    def test_rejects_invalid_command_field_types_before_network(self):
        CaptureHandler.received = None
        result = self.run_helper({"cmd": 7, "argv": ["true"]})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b"cmd must be a string", result.stderr)
        self.assertIsNone(CaptureHandler.received)

    def test_preserves_provider_error_body_and_status(self):
        CaptureHandler.status = 400
        CaptureHandler.response_body = b'{"error_code":"bad_request","message":"cmd is required"}'
        try:
            result = self.run_helper({"argv": ["printf", "ok"]})
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(b"HTTP 400", result.stderr)
            self.assertIn(b'"error_code":"bad_request"', result.stdout)
        finally:
            CaptureHandler.status = 200
            CaptureHandler.response_body = b'{"stdout":"ok","stderr":"","exitCode":0,"timedOut":false,"truncated":false}'


if __name__ == "__main__":
    unittest.main()
