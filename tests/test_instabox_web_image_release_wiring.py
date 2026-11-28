from pathlib import Path
import unittest


ROOT = Path(__file__).resolve().parents[1]
DEPLOY = ROOT / "scripts" / "start-instabox-deployment.sh"
WORKFLOW = ROOT / ".github" / "workflows" / "instabox-deploy.yml"


class TestInstaBoxWebImageReleaseWiring(unittest.TestCase):
    def test_workflow_uses_the_latest_verified_flutter_web_release(self):
        workflow = WORKFLOW.read_text(encoding="utf-8")
        self.assertIn("TESTAGRAM_WEB_IMAGE: ghcr.io/trendyzima/testagram-web@sha256:bb63dd03de6bfa2e70e796d4025a4855012e5142158c87e0ca70b59e6e6cf407", workflow)
        self.assertNotIn("TESTAGRAM_WEB_IMAGE: ghcr.io/trendyzima/testagram-web:main", workflow)

    def test_production_deployment_verifies_live_native_signup_page(self):
        workflow = WORKFLOW.read_text(encoding="utf-8")
        self.assertIn("accept-web-authentication:", workflow)
        self.assertIn("needs: deploy", workflow)
        self.assertIn('base="https://www.testagram.site"', workflow)
        self.assertIn("https://api.testagram.site/api/auth/signup", workflow)
        self.assertIn('"$api_response"', workflow)
        self.assertIn('"$api_status" != "400"', workflow)
        self.assertIn('"$api_error" != "INVALID_PASSWORD"', workflow)
        probe_start = workflow.index('api_status="$(curl --silent --show-error --max-time 20')
        probe_end = workflow.index(')"', probe_start)
        signup_probe = workflow[probe_start:probe_end]
        self.assertIn("-X POST", signup_probe)
        self.assertIn("--data", signup_probe)
        self.assertIn('"password":"short"', signup_probe)
        self.assertIn('"terms_accepted":true', signup_probe)
        self.assertIn('"privacy_accepted":true', signup_probe)
        self.assertIn('"age_confirmed":true', signup_probe)
        self.assertNotIn("IDENTITY_REVIEW_REQUIRED", signup_probe)
        self.assertIn('"/?mode=signup"', workflow)
        self.assertIn("for marker in \'Sign in\' \'Sign up\' \'Create account\' \'Reset password\' \'You do not need an ID document, ID number, selfie or identity approval to create an account.\'; do", workflow)
        self.assertIn("flutter_bootstrap.js", workflow)
        self.assertIn("main.dart.js", workflow)

    def test_production_signup_smoke_rejects_missing_legal_acceptance(self):
        workflow = WORKFLOW.read_text(encoding="utf-8")
        self.assertIn('consent_response="$tmp/signup-consent-probe.json"', workflow)
        self.assertIn('"username":"signup_consent_probe","password":"short"', workflow)
        self.assertIn('"$consent_error" != "LEGAL_ACCEPTANCE_REQUIRED"', workflow)
        self.assertIn("A stale backend may be live.", workflow)

    def test_existing_vps_env_files_are_normalized_before_sourcing(self):
        deploy = DEPLOY.read_text(encoding="utf-8")
        self.assertIn("normalize_env_file()", deploy)
        self.assertIn("sed -i 's/\\r$//' \"$env_file\"", deploy)
        self.assertLess(deploy.index('normalize_env_file "$BASE_ENV"'), deploy.index('source "$BASE_ENV"'))
        self.assertLess(deploy.index('normalize_env_file "$DC_ENV"'), deploy.index('source "$DC_ENV"'))
        remote_normalize = deploy.rindex("sed -i 's/\\r$//' \"$BASE_ENV\" \"$DC_ENV\"")
        self.assertLess(remote_normalize, deploy.rindex('source "$BASE_ENV"'))
        self.assertLess(remote_normalize, deploy.rindex('source "$DC_ENV"'))

    def test_rich_profile_migration_confirmation_reaches_the_remote_runner(self):
        deploy = DEPLOY.read_text(encoding="utf-8")
        workflow = WORKFLOW.read_text(encoding="utf-8")
        self.assertIn("confirm_rich_profile_migration:", workflow)
        self.assertIn("CONFIRM_RICH_PROFILE_MIGRATION: ${{ inputs.confirm_rich_profile_migration == true && 'APPLY-TESTAGRAM-RICH-PROFILES' || '' }}", workflow)
        self.assertIn('--arg rich_profile_migration_confirmation "${CONFIRM_RICH_PROFILE_MIGRATION:-}"', deploy)
        self.assertIn("CONFIRM_RICH_PROFILE_MIGRATION:$rich_profile_migration_confirmation", deploy)
        self.assertIn('CONFIRM_RICH_PROFILE_MIGRATION="${CONFIRM_RICH_PROFILE_MIGRATION:-}"', deploy)
        migration = (ROOT / "deploy" / "self-hosted" / "apply-rich-profile-migration.sh").read_text(encoding="utf-8")
        self.assertIn("pg_dump --format=custom", migration)
        self.assertIn("pg_restore --exit-on-error", migration)
        self.assertIn("sha256sum -c", migration)
        self.assertIn("diagnose_native_mail_egress:", workflow)
        self.assertIn("Run a read-only TCP/25, public IPv4 and PTR diagnostic", workflow)
        self.assertIn("default: true", workflow[workflow.index("diagnose_native_mail_egress:"):workflow.index("permissions:")])
        self.assertIn("if: github.event_name == 'workflow_dispatch' && (inputs.diagnose_native_mail_egress == true || inputs.confirm_production_deploy == true)", workflow)
        self.assertIn(".tcp25.gmail.reachable == true and .tcp25.outlook.reachable == true", workflow)
        self.assertIn("needs: [validate, diagnose-native-mail-egress]", workflow)
        self.assertIn("needs['diagnose-native-mail-egress'].result == 'success'", workflow)
        self.assertIn("Inventory is a read-only GET", workflow)
        self.assertIn("inventory_status", workflow)
        self.assertNotIn('Idempotency-Key: testagram-list-', workflow)

    def test_deployment_preserves_the_workflow_selected_digest(self):
        deploy = DEPLOY.read_text(encoding="utf-8")
        self.assertIn('TESTAGRAM_WEB_IMAGE="${DEPLOY_WEB_IMAGE:-}"', deploy)
        self.assertIn("Flutter web release must be supplied as an immutable GHCR digest", deploy)
        self.assertNotIn(r"ghcr\\.io", deploy)
        self.assertIn('export TESTAGRAM_WEB_IMAGE="__TESTAGRAM_WEB_IMAGE_PLACEHOLDER__"', deploy)
        self.assertIn('REMOTE_COMMAND="${REMOTE_COMMAND//__TESTAGRAM_WEB_IMAGE_PLACEHOLDER__/$TESTAGRAM_WEB_IMAGE}"', deploy)
        self.assertNotIn('export TESTAGRAM_WEB_IMAGE="$TESTAGRAM_WEB_IMAGE"', deploy)
        self.assertIn('DEPLOY_WEB_IMAGE="${TESTAGRAM_WEB_IMAGE:?TESTAGRAM_WEB_IMAGE was not forwarded into detached deployment}"', deploy)
        self.assertIn('if ! grep -Fq "export TESTAGRAM_WEB_IMAGE=', deploy)
        self.assertIn('TESTAGRAM_WEB_IMAGE" =~ ^ghcr', deploy)
        self.assertIn('@sha256:[a-f0-9]{64}', deploy)
        self.assertNotIn("sha256:aabdefce3c7d961e1cb3324b2c3cbfae69b02694212653f0555fd5e951da7a2b", deploy)

    def test_web_image_is_forwarded_to_remote_and_pinned_by_digest(self):
        deploy = DEPLOY.read_text(encoding="utf-8")
        self.assertIn('DEPLOY_WEB_IMAGE="${TESTAGRAM_WEB_IMAGE:?TESTAGRAM_WEB_IMAGE was not forwarded into detached deployment}"', deploy)
        self.assertIn('export TESTAGRAM_WEB_IMAGE="__TESTAGRAM_WEB_IMAGE_PLACEHOLDER__"', deploy)
        self.assertIn('write_env_value TESTAGRAM_WEB_IMAGE "$DEPLOY_WEB_IMAGE"', deploy)
        self.assertIn('--arg web_image "$TESTAGRAM_WEB_IMAGE"', deploy)
        self.assertIn("TESTAGRAM_WEB_IMAGE:$web_image", deploy)
        self.assertIn('write_env_value TESTAGRAM_WEB_IMAGE "$web_image_digest"', deploy)
        self.assertIn('sudo docker pull --platform linux/amd64 "$web_image_ref"', deploy)


if __name__ == "__main__":
    unittest.main()
