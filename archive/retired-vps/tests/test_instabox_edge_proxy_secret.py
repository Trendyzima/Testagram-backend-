#!/usr/bin/env python3
"""Regression tests for the Cloudflare-to-Caddy edge shared credential path."""

from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parents[1]
WORKFLOW = ROOT / ".github" / "workflows" / "instabox-deploy.yml"
DEPLOY_SCRIPT = ROOT / "scripts" / "start-instabox-deployment.sh"


class EdgeProxySharedSecretTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.workflow = WORKFLOW.read_text(encoding="utf-8")
        cls.script = DEPLOY_SCRIPT.read_text(encoding="utf-8")

    def test_production_workflow_requires_and_passes_the_exact_secret(self):
        secret_ref = "TESTAGRAM_EDGE_PROXY_SHARED_TOKEN: ${{ secrets.TESTAGRAM_EDGE_PROXY_SHARED_TOKEN }}"
        self.assertIn(secret_ref, self.workflow)
        self.assertIn("Validate edge proxy shared credential", self.workflow)
        self.assertIn('[[ ! "${TESTAGRAM_EDGE_PROXY_SHARED_TOKEN:-}" =~ ^[A-Fa-f0-9]{64}$ ]]', self.workflow)
        self.assertIn('--arg edge_proxy_token "$TESTAGRAM_EDGE_PROXY_SHARED_TOKEN"', self.script)
        self.assertIn("EDGE_PROXY_SHARED_TOKEN:$edge_proxy_token", self.script)
        self.assertIn('write_env_value EDGE_PROXY_SHARED_TOKEN "$EDGE_PROXY_SHARED_TOKEN"', self.script)
        self.assertNotIn('write_env_value EDGE_PROXY_SHARED_TOKEN "$TESTAGRAM_EDGE_PROXY_SHARED_TOKEN"', self.script)
        self.assertNotIn("ensure_random_secret EDGE_PROXY_SHARED_TOKEN", self.script)
        self.assertNotIn('EDGE_PROXY_SHARED_TOKEN="$(openssl rand', self.script)

    def test_production_deployment_requires_the_same_readiness_secret_as_the_edge_worker(self):
        secret_ref = "TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN: ${{ secrets.TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN }}"
        self.assertIn(secret_ref, self.workflow)
        self.assertIn("Validate dedicated edge recovery readiness credential", self.workflow)
        self.assertIn('[[ ! "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN" =~ ^[A-Fa-f0-9]{64}$ ]]', self.workflow)
        self.assertIn('--arg edge_recovery_readiness_token "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN"', self.script)
        self.assertIn("TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN:$edge_recovery_readiness_token", self.script)
        self.assertIn('write_env_value TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN"', self.script)

    def test_environment_file_writers_escape_secret_metacharacters(self):
        self.assertIn('local key="$1" value="$2" escaped_value', self.script)
        self.assertIn("escaped_value", self.script)
        self.assertIn('sed -i "s|^${key}=.*|${key}=${escaped_value}|"', self.script)
        self.assertNotIn('sed -i "s|^${key}=.*|${key}=${value}|"', self.script)

    def test_production_media_gates_are_checked_before_machine_selection(self):
        gate_step = self.workflow.index("      - name: Validate independent production media feature gates")
        machine_step = self.workflow.index("      - name: Resolve and start the InstaBox machine")
        self.assertLess(gate_step, machine_step)
        gate = self.workflow[gate_step:machine_step]
        self.assertIn("vars.DATA_CENTRE_MEDIA_ENABLED || 'false'", gate)
        self.assertIn("vars.FRESH_MEDIA_ENABLED || 'false'", gate)
        self.assertIn('[[ "$early_fresh_gate" == true && "$early_dc_media_enabled" != true ]]', gate)
        self.assertIn('echo "media_enabled=$early_dc_media_enabled" >> "$GITHUB_OUTPUT"', gate)
        self.assertIn("Core-only deployment selected.", gate)
        self.assertNotIn("exit 1", gate.split("if [[ \"$early_dc_media_enabled\" == true ]]; then", 1)[1])

    def test_machine_selection_is_pinned_to_the_intended_machine_name(self):
        start = self.workflow.index("      - name: Resolve and start the InstaBox machine")
        end = self.workflow.index("      - name: Ensure Data Centre R2 media and metadata buckets exist", start)
        machine = self.workflow[start:end]
        self.assertIn("INSTABOX_MACHINE_NAME: ${{ vars.INSTABOX_MACHINE_NAME || 'testagramdb' }}", self.workflow)
        self.assertIn('EXPECTED_MACHINE_NAME="${INSTABOX_MACHINE_NAME:-testagramdb}"', machine)
        self.assertIn('select(.name == $name)', machine)
        self.assertIn('if [[ "$actual_machine_name" != "$EXPECTED_MACHINE_NAME" ]]', machine)
        self.assertIn("Refusing to deploy to machine", machine)
        self.assertNotIn("if (.machines | length) == 1", machine)

    def test_machine_creation_start_and_readiness_timeouts_fail_closed(self):
        start = self.workflow.index("      - name: Resolve and start the InstaBox machine")
        end = self.workflow.index("      - name: Ensure Data Centre R2 media and metadata buckets exist", start)
        machine = self.workflow[start:end]
        self.assertIn('if [[ "$creation_succeeded" != true ]]', machine)
        self.assertIn('if [[ "$lifecycle_succeeded" != true ]]', machine)
        self.assertIn('if [[ "$state" != "running" || "$ready" != "true" || "$desired_state" != "running" ]]', machine)
        self.assertIn('lifecycle_endpoint="$API/v1/machines/$machine_id/wake"', machine)
        self.assertIn('scripts/instabox-machine-lifecycle.py', machine)
        self.assertIn("did not become ready within 300 seconds", machine)
        self.assertIn("exit 1", machine)

    def test_identity_evidence_storage_is_not_part_of_ordinary_production_deployment(self):
        for forbidden in (
            "R2_IDENTITY_BUCKET",
            "CLOUDFLARE_R2_IDENTITY_EVIDENCE_PRIVATE_BUCKET",
            "Provision dedicated private B2 identity-evidence bucket",
            "B2_S3_IDENTITY_EVIDENCE_PRIVATE_BUCKET",
            "B2_S3_IDENTITY_EVIDENCE_ACCESS_KEY_ID",
            "B2_S3_IDENTITY_EVIDENCE_SECRET_ACCESS_KEY",
        ):
            with self.subTest(forbidden=forbidden):
                self.assertNotIn(forbidden, self.workflow)
        self.assertIn('write_dc_env_value B2_S3_IDENTITY_EVIDENCE_PRIVATE_BUCKET ""', self.script)
        self.assertIn('write_dc_env_value IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN ""', self.script)

    def test_public_api_uses_protected_caddy_8443_and_never_publishes_direct_8080(self):
        self.assertNotIn('"port":8080', self.workflow)
        self.assertIn('"port":8443,"name":"testagram-apex-edge","protocol":"http","access":"public"', self.workflow)
        self.assertIn('API_ORIGIN="${{ steps.publish_apex.outputs.apex_url }}"', self.workflow)
        self.assertIn('URL="${{ steps.publish_apex.outputs.apex_url }}"', self.workflow)
        self.assertIn('-H "X-Forwarded-Host: api.testagram.site" "$API_ORIGIN/healthz"', self.workflow)
        preflight = self.workflow.index("      - name: Refuse legacy direct API public port 8080")
        port_agent = self.workflow.index("      - name: Ensure InstaBox public-port agent is installed")
        publish_cdn = self.workflow.index("      - name: Publish Go CDN media endpoint over HTTPS")
        self.assertLess(preflight, port_agent)
        self.assertLess(port_agent, publish_cdn)
        self.assertIn("Legacy direct API port 8080 is still publicly published", self.workflow)

    def test_legacy_api_public_port_unpublish_is_exact_and_explicitly_approved(self):
        unpublish = (ROOT / ".github" / "workflows" / "instabox-unpublish-api-public-port.yml").read_text(encoding="utf-8")
        self.assertIn("default: true", unpublish)
        self.assertIn("confirm_no_external_api_clients", unpublish)
        self.assertIn("confirm_unpublish_port_8080", unpublish)
        self.assertIn("default: false", unpublish)
        self.assertIn('.port == 8080 and', unpublish)
        self.assertIn('.name == "testagram-api"', unpublish)
        self.assertIn('.access == "public"', unpublish)
        self.assertIn('https://8080-agq4me2xgrgx5ge52ts437tqea.instabox.tech', unpublish)
        self.assertIn('"$API/v1/machines/$INSTABOX_MACHINE_ID/ports/8080"', unpublish)
        self.assertIn("Port 8080 still appears in the published-port list after unpublish", unpublish)
        self.assertIn("The retired 8080 public URL still serves the Backend API", unpublish)
        self.assertIn("https://8080-agq4me2xgrgx5ge52ts437tqea.instabox.tech", unpublish)
        self.assertIn('"$legacy_url/healthz"', unpublish)

    def test_compose_and_caddy_consume_the_persisted_name(self):
        compose = (ROOT / "deploy" / "self-hosted" / "docker-compose.yml").read_text(encoding="utf-8")
        caddy = (ROOT / "deploy" / "self-hosted" / "Caddyfile").read_text(encoding="utf-8")
        env_example = (ROOT / "deploy" / "self-hosted" / ".env.example").read_text(encoding="utf-8")
        self.assertIn("EDGE_PROXY_SHARED_TOKEN", compose)
        self.assertIn("TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN", compose)
        self.assertIn("TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN=REPLACE_WITH_A_SEPARATE_RANDOM_32_BYTE_HEX_SECRET", env_example)
        self.assertEqual(env_example.count("EDGE_PROXY_SHARED_TOKEN="), 1)
        self.assertIn("REPLACE_WITH_A_SEPARATE_RANDOM_32_BYTE_EDGE_TOKEN", env_example)
        self.assertIn("{$EDGE_PROXY_SHARED_TOKEN}", caddy)


if __name__ == "__main__":
    unittest.main()
