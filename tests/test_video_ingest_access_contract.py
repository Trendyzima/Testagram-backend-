import pathlib
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[1]


class VideoIngestAccessContractTests(unittest.TestCase):
    def test_compose_uses_scoped_access_and_named_tunnel_credentials(self):
        compose = (ROOT / "docker-compose.yml").read_text(encoding="utf-8")
        self.assertIn("VIDEO_INGEST_ACCESS_CLIENT_ID_FILE", compose)
        self.assertIn("VIDEO_INGEST_ACCESS_CLIENT_SECRET_FILE", compose)
        self.assertIn("D1_JOURNAL_ACCESS_CLIENT_ID_FILE", compose)
        self.assertIn("D1_JOURNAL_ACCESS_CLIENT_SECRET_FILE", compose)
        self.assertIn("CLOUDFLARE_TUNNEL_CREDENTIALS_FILE", compose)
        self.assertIn("--config", compose)
        self.assertIn("CLOUDFLARE_TUNNEL_CONFIG_FILE", compose)
        self.assertIn("      - --config\n      - /etc/cloudflared/config.yml\n      - run\n", compose)
        self.assertIn("VIDEO_INGEST_HMAC_KEY_FILE", compose)
        self.assertIn("D1_JOURNAL_HMAC_KEY_FILE", compose)
        self.assertNotIn("CLOUDFLARE_TUNNEL_TOKEN_FILE", compose)
        self.assertNotIn("--token-file", compose)

    def test_wake_workflow_provisions_access_pairs_and_scoped_tunnel_json(self):
        workflow = (ROOT / ".github" / "workflows" / "instabox-video-ingest-wake.yml").read_text(encoding="utf-8")
        for value in (
            "VIDEO_INGEST_ACCESS_CLIENT_ID",
            "VIDEO_INGEST_ACCESS_CLIENT_SECRET",
            "D1_JOURNAL_ACCESS_CLIENT_ID",
            "D1_JOURNAL_ACCESS_CLIENT_SECRET",
            "CLOUDFLARE_TUNNEL_CREDENTIALS_JSON",
            "CLOUDFLARE_TUNNEL_ID",
            "CF-Access-Client-Id",
            "CF-Access-Client-Secret",
        ):
            self.assertIn(value, workflow)
        self.assertNotIn("CLOUDFLARE_TUNNEL_TOKEN", workflow)
        self.assertIn("VIDEO_INGEST_HMAC_KEY", workflow)
        self.assertIn("D1_JOURNAL_HMAC_KEY", workflow)
        self.assertIn("X-Testagram-Signature: $SIGNATURE", workflow)
        self.assertIn("hmac.new(os.environ[\"VIDEO_INGEST_HMAC_KEY\"]", workflow)
        self.assertIn("hashlib.sha256(body).hexdigest()", workflow)
        self.assertIn('canonical = "\\n".join', workflow)
        self.assertIn("/api/internal/instabox/wake/ack", workflow)
        self.assertIn("export TIMESTAMP NONCE", workflow)

    def test_ci_compose_fixture_uses_access_pairs_and_named_tunnel_files(self):
        workflow = (ROOT / ".github" / "workflows" / "ci.yml").read_text(encoding="utf-8")
        for value in (
            "D1_JOURNAL_ACCESS_CLIENT_ID_FILE",
            "D1_JOURNAL_ACCESS_CLIENT_SECRET_FILE",
            "VIDEO_INGEST_ACCESS_CLIENT_ID_FILE",
            "VIDEO_INGEST_ACCESS_CLIENT_SECRET_FILE",
            "CLOUDFLARE_TUNNEL_ID",
            "CLOUDFLARE_TUNNEL_CONFIG_FILE",
            "CLOUDFLARE_TUNNEL_CREDENTIALS_FILE",
        ):
            self.assertIn(value, workflow)
        self.assertIn("D1_JOURNAL_HMAC_KEY_FILE", workflow)
        self.assertIn("VIDEO_INGEST_HMAC_KEY_FILE", workflow)
        self.assertNotIn("CLOUDFLARE_TUNNEL_TOKEN_FILE", workflow)

    def test_video_ingest_server_authenticates_with_access_and_replay_nonce(self):
        source = (ROOT / "cmd" / "video-feed-ingest" / "main.go").read_text(encoding="utf-8")
        self.assertIn("AccessClientID", source)
        self.assertIn("AccessClientSecret", source)
        self.assertIn('r.Header.Get("CF-Access-Client-Id")', source)
        self.assertIn('r.Header.Get("CF-Access-Client-Secret")', source)
        self.assertIn('r.Header.Get("X-Testagram-Nonce")', source)
        self.assertIn('r.Header.Get("X-Testagram-Signature")', source)
        self.assertIn("subtle.ConstantTimeCompare", source)
        self.assertIn("cfg.HMACSecret", source)
        self.assertIn("VIDEO_INGEST_HMAC_KEY", source)

    def test_d1_journal_server_requires_hmac_plus_access_and_nonce(self):
        source = (ROOT / "cmd" / "d1-journal" / "main.go").read_text(encoding="utf-8")
        self.assertIn("D1_JOURNAL_ACCESS_CLIENT_ID", source)
        self.assertIn("D1_JOURNAL_ACCESS_CLIENT_SECRET", source)
        self.assertIn('r.Header.Get("CF-Access-Client-Id")', source)
        self.assertIn('r.Header.Get("CF-Access-Client-Secret")', source)
        self.assertIn("X-Testagram-Signature", source)
        self.assertIn("store.consumeNonce", source)
        self.assertIn("D1_JOURNAL_HMAC_KEY", source)


if __name__ == "__main__":
    unittest.main()
