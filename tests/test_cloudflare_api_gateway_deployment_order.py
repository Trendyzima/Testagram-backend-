#!/usr/bin/env python3
"""Static safety checks for API Worker deployment and route activation order."""

from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parents[1]
WORKFLOW = (ROOT / ".github" / "workflows" / "cloudflare-api-gateway.yml").read_text(encoding="utf-8")
WRANGLER = (ROOT / "infra" / "cloudflare-api-gateway" / "wrangler.toml").read_text(encoding="utf-8")
CADDYFILE = (ROOT / "deploy" / "self-hosted" / "Caddyfile").read_text(encoding="utf-8")
DEPLOYMENT = (ROOT / "scripts" / "start-instabox-deployment.sh").read_text(encoding="utf-8")


class CloudflareApiGatewayDeploymentOrderTests(unittest.TestCase):
    def test_standard_https_api_origin_cannot_bypass_the_edge_token(self):
        api_block = CADDYFILE.split("{$API_DOMAIN} {", 1)[1].split("\n}", 1)[0]
        self.assertIn("@api_edge header X-Testagram-Edge-Token {$EDGE_PROXY_SHARED_TOKEN}", api_block)
        self.assertIn("handle @api_edge", api_block)
        self.assertIn("handle /healthz", api_block)
        self.assertIn("handle {\n    respond 404\n  }", api_block)
        self.assertNotIn("handle {\n    reverse_proxy api:8080", api_block)

    def test_caddy_8443_routes_only_authenticated_api_probes_without_edge_token(self):
        listener_start = CADDYFILE.index(":8443 {")
        probe_start = CADDYFILE.index("@api_probe {", listener_start)
        token_start = CADDYFILE.index("@api_edge header X-Testagram-Edge-Token", listener_start)
        self.assertLess(probe_start, token_start)
        self.assertIn("path /healthz /internal/edge/recovery-ready /internal/tv/catalog", CADDYFILE)
        self.assertIn("header X-Forwarded-Host api.testagram.site", CADDYFILE)
        self.assertIn("handle @api_probe", CADDYFILE)
        self.assertIn("reverse_proxy api:8080", CADDYFILE)
        self.assertIn("header_up -X-Testagram-Edge-Token", CADDYFILE)
        self.assertIn("@api_private_observability path /readyz /metrics", CADDYFILE)
        self.assertIn("handle @api_private_observability", CADDYFILE)
        self.assertIn("respond 404", CADDYFILE)
        self.assertIn("TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN", (ROOT / "deploy" / "self-hosted" / "docker-compose.yml").read_text(encoding="utf-8"))

    def test_api_gateway_targets_the_dedicated_caddy_8443_ingress(self):
        expected = "8443-agq4me2xgrgx5ge52ts437tqea.instabox.tech"
        bypass = "8080-agq4me2xgrgx5ge52ts437tqea.instabox.tech"
        self.assertIn(expected, WRANGLER)
        self.assertNotIn(bypass, WRANGLER)
        worker_source = (ROOT / "infra" / "cloudflare-api-gateway" / "src" / "index.mjs").read_text(encoding="utf-8")
        self.assertIn(expected, worker_source)
        self.assertNotIn(bypass, worker_source)

    def test_worker_is_not_publicly_routed_by_wrangler_before_secret_install(self):
        self.assertIn("workers_dev = false", WRANGLER)
        self.assertNotIn("routes =", WRANGLER)
        deploy = WORKFLOW.index("wrangler@4 deploy --config infra/cloudflare-api-gateway/wrangler.toml")
        binding_readback = WORKFLOW.index("workers/scripts/testagram-api-edge/settings")
        binding_assertion = WORKFLOW.index("Deployed API Worker is missing the canonical testagram-cdn service binding")
        secret = WORKFLOW.index("wrangler@4 secret put EDGE_PROXY_SHARED_TOKEN")
        attach = WORKFLOW.index("API edge secret installed before route attachment")
        self.assertLess(deploy, binding_readback)
        self.assertLess(binding_readback, binding_assertion)
        self.assertLess(binding_assertion, secret)
        self.assertLess(secret, attach)
        self.assertIn('CANONICAL_RECOVERY_EDGE', WORKFLOW)
        self.assertIn('testagram-cdn', WORKFLOW)

    def test_native_smtp_has_no_unhandled_cloudflare_email_sending_queue(self):
        worker_source = (ROOT / "infra" / "cloudflare-api-gateway" / "src" / "index.mjs").read_text(encoding="utf-8")
        self.assertNotIn("async queue(batch, env)", worker_source)
        self.assertNotIn("/internal/mail/events", worker_source)
        self.assertNotIn("queues.consumers", WRANGLER)
        self.assertNotIn("testagram-mail-delivery-events", WRANGLER)
        self.assertNotIn("queues subscription create testagram-mail-delivery-events", WORKFLOW)
        self.assertIn("native direct-MX SMTP", WRANGLER)
        self.assertIn("queues subscription update testagram-mail-delivery-events --id", WORKFLOW)
        self.assertIn("--enabled false", WORKFLOW)
        self.assertIn("Obsolete Cloudflare Email Sending subscription remains enabled", WORKFLOW)
        self.assertLess(WORKFLOW.index("queues subscription update testagram-mail-delivery-events"), WORKFLOW.index("# Recheck route ownership to close the preflight-to-deploy race."))

    def test_signed_native_bounce_ingress_uses_the_canonical_recovery_edge(self):
        worker_source = (ROOT / "infra" / "cloudflare-api-gateway" / "src" / "index.mjs").read_text(encoding="utf-8")
        bounce_worker = (ROOT / "cloudflare" / "email-bounce-worker" / "src" / "index.ts").read_text(encoding="utf-8")
        bounce_wrangler = (ROOT / "cloudflare" / "email-bounce-worker" / "wrangler.toml").read_text(encoding="utf-8")
        backend_routes = (ROOT / "cmd" / "api" / "main.go").read_text(encoding="utf-8")
        bounce_handler = (ROOT / "cmd" / "api" / "mail_bounce_http.go").read_text(encoding="utf-8")
        self.assertIn("CANONICAL_RECOVERY_EDGE", worker_source)
        self.assertIn("canonicalEdge.fetch", worker_source)
        self.assertIn("TESTAGRAM_BOUNCE_INGRESS_URL", bounce_worker)
        self.assertIn("https://api.testagram.site/internal/mail/bounce", bounce_wrangler)
        self.assertIn('mux.HandleFunc("POST "+nativeBounceIngressPath, s.nativeBounceHTTP)', backend_routes)
        self.assertIn('const nativeBounceIngressPath = "/internal/mail/bounce"', bounce_handler)
        self.assertIn("nativeBounceIngressMAC", bounce_handler)

    def test_route_attachment_is_explicit_and_verified_after_secret(self):
        secret = WORKFLOW.index("wrangler@4 secret put EDGE_PROXY_SHARED_TOKEN")
        post = WORKFLOW.index('--data-binary @"$RUNNER_TEMP/edge-route.json"')
        verify = WORKFLOW.index("Canonical API route was not verified after attachment")
        self.assertLess(secret, post)
        self.assertLess(post, verify)
        self.assertIn('--arg pattern "$HOSTNAME/*"', WORKFLOW)
        self.assertIn('--arg script "testagram-api-edge"', WORKFLOW)
        self.assertIn("{pattern:$pattern,script:$script}", WORKFLOW)

    def test_preflight_fails_closed_on_any_overlapping_route_owned_by_another_worker(self):
        self.assertIn('startswith($host + "/")', WORKFLOW)
        self.assertIn("partial or overlapping cutover", WORKFLOW)
        self.assertIn("An overlapping API route changed owner after preflight", WORKFLOW)

    def test_zone_is_exactly_the_expected_active_account_zone(self):
        self.assertIn(".result[0].account.id == $account", WORKFLOW)
        self.assertIn("exactly one active testagram.site zone in the pinned Cloudflare account", WORKFLOW)
        self.assertIn("Cloudflare zone/account changed after preflight", WORKFLOW)

    def test_api_gateway_uses_only_the_existing_edge_capability_token(self):
        deploy_script = (ROOT / "scripts" / "start-instabox-deployment.sh").read_text(encoding="utf-8")
        compose = (ROOT / "deploy" / "self-hosted" / "docker-compose.yml").read_text(encoding="utf-8")
        worker_source = (ROOT / "infra" / "cloudflare-api-gateway" / "src" / "index.mjs").read_text(encoding="utf-8")
        self.assertIn("TESTAGRAM_EDGE_PROXY_SHARED_TOKEN: ${EDGE_PROXY_SHARED_TOKEN:?Set EDGE_PROXY_SHARED_TOKEN in .env}", compose)
        self.assertIn("EDGE_PROXY_SHARED_TOKEN", deploy_script)
        self.assertIn("x-testagram-edge-token", worker_source)
        self.assertNotIn("INSTABOX_API_KEY", worker_source)
        self.assertNotIn("MACHINE_ID", worker_source)

    def test_caddy_api_ingress_uses_the_shared_token_not_proxy_rewritten_host_metadata(self):
        self.assertIn("@api_edge header X-Testagram-Edge-Token {$EDGE_PROXY_SHARED_TOKEN}", CADDYFILE)
        self.assertEqual(CADDYFILE.count("header X-Forwarded-Host api.testagram.site"), 1)
        probe_matcher = CADDYFILE.split("@api_probe {", 1)[1].split("}", 1)[0]
        self.assertIn("path /healthz /internal/edge/recovery-ready /internal/tv/catalog", probe_matcher)
        self.assertIn("header X-Forwarded-Host api.testagram.site", probe_matcher)
        self.assertNotIn("@api_edge header X-Forwarded-Host", CADDYFILE)
        self.assertIn("reverse_proxy api:8080", CADDYFILE)
        self.assertIn("header_up -X-Testagram-Edge-Token", CADDYFILE)
        self.assertIn('verify_container_env "$BASE_ENV" "$BASE_COMPOSE" caddy EDGE_PROXY_SHARED_TOKEN "$EDGE_PROXY_SHARED_TOKEN"', DEPLOYMENT)


if __name__ == "__main__":
    unittest.main()
