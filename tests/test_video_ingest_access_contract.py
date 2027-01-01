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

    def test_d1_journal_wildcard_bind_is_isolated_to_private_container_network(self):
        compose = (ROOT / "docker-compose.yml").read_text(encoding="utf-8")
        source = (ROOT / "cmd" / "d1-journal" / "main.go").read_text(encoding="utf-8")
        d1 = compose.split("\n  d1-journal:\n", 1)[1].split("\n  # Keep this Compose service", 1)[0]
        gateway = compose.split("\n  video-feed-ingest:\n", 1)[1].split("\n  cloudflared:\n", 1)[0]
        video_worker = compose.split("\n  video-feed-ingest-app:\n", 1)[1].split("\n  d1-journal:\n", 1)[0]
        cloudflared = compose.split("\n  cloudflared:\n", 1)[1].split("\nsecrets:\n", 1)[0]
        self.assertIn('D1_JOURNAL_LISTEN_ADDR: "0.0.0.0:8791"', d1)
        self.assertIn('D1_JOURNAL_ALLOW_PRIVATE_NETWORK_BIND: "true"', d1)
        self.assertIn("networks:\n      - d1-journal-private", d1)
        self.assertNotIn("\n    ports:", d1, "journal must not publish a host port")
        self.assertIn("networks:\n      - default\n      - d1-journal-private", gateway)
        self.assertIn("networks:\n  d1-journal-private:\n    internal: true", compose)
        self.assertNotIn("d1-journal-private", video_worker)
        self.assertNotIn("d1-journal-private", cloudflared)
        self.assertIn("safeListenAddress", source)
        self.assertIn("D1_JOURNAL_ALLOW_PRIVATE_NETWORK_BIND", source)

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


    def test_ci_checks_host_port_isolation_from_resolved_compose_model(self):
        workflow = (ROOT / ".github" / "workflows" / "ci.yml").read_text(encoding="utf-8")
        self.assertIn('journal.get("ports")', workflow, "Resolved Compose configuration must prove that the journal has no published host ports")
        self.assertNotIn("docker compose -f docker-compose.yml port d1-journal", workflow, "Compose port lookup is not a reliable host-publication assertion for an exposed-only service")
        self.assertIn('sudo rm -f "$D1_ID_FILE"', workflow, "CI must remove root-owned mounted secret fixtures during cleanup")
        self.assertIn('sudo rm -rf "$D1_STATE_DIR"', workflow, "CI must remove the journal state fixture after changing its owner")

if __name__ == "__main__":
    unittest.main()
