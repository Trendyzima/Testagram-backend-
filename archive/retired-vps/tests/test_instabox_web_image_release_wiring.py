from pathlib import Path
import unittest


ROOT = Path(__file__).resolve().parents[1]
DEPLOY = ROOT / "scripts" / "start-instabox-deployment.sh"
WORKFLOW = ROOT / ".github" / "workflows" / "instabox-deploy.yml"


class TestInstaBoxWebImageReleaseWiring(unittest.TestCase):
    def test_workflow_uses_the_latest_verified_flutter_web_release(self):
        workflow = WORKFLOW.read_text(encoding="utf-8")
        self.assertIn("TESTAGRAM_WEB_IMAGE: ghcr.io/trendyzima/testagram-web@sha256:73cc2d4ecc1334c19fd75288c75c96297b80ef97f833c2c93959ba99478723cf", workflow)
        self.assertIn("Immutable Flutter web release 8dfb4dcc; published and smoke-tested by run 47327401839.", workflow)
        self.assertNotIn("TESTAGRAM_WEB_IMAGE: ghcr.io/trendyzima/testagram-web:main", workflow)

    def test_production_deployment_verifies_live_native_signup_page(self):
        workflow = WORKFLOW.read_text(encoding="utf-8")
        self.assertIn("accept-web-authentication:", workflow)
        self.assertIn("needs: deploy", workflow)
        self.assertIn('base="https://www.testagram.site"', workflow)
        self.assertIn("https://api.testagram.site/api/auth/signup", workflow)
        self.assertIn('"$api_response"', workflow)
        self.assertIn('"$missing_consent_status" != "400"', workflow)
        self.assertIn('"$missing_consent_error" != "INVALID_PASSWORD"', workflow)
        self.assertIn('"$accepted_consent_status" != "400"', workflow)
        self.assertIn('"$accepted_consent_error" != "INVALID_PASSWORD"', workflow)
        self.assertIn("EXPECTED_BACKEND_REVISION: ${{ github.sha }}", workflow)
        self.assertIn('"https://api.testagram.site/healthz"', workflow)
        self.assertIn("Public API source revision verified", workflow)
        self.assertIn(".revision == $revision", workflow)
        self.assertIn("x-testagram-revision", workflow)
        missing_probe_start = workflow.index('missing_consent_status="$(curl --silent --show-error --max-time 20')
        missing_probe_end = workflow.index(')"', missing_probe_start)
        missing_probe = workflow[missing_probe_start:missing_probe_end]
        self.assertIn("-X POST", missing_probe)
        self.assertIn("--data", missing_probe)
        self.assertIn('"password":"short"', missing_probe)
        self.assertNotIn('"terms_accepted"', missing_probe)
        self.assertNotIn('"privacy_accepted"', missing_probe)
        self.assertNotIn('"age_confirmed"', missing_probe)
        self.assertIn('"terms_accepted":true', workflow)
        self.assertIn('"privacy_accepted":true', workflow)
        self.assertIn('"age_confirmed":true', workflow)
        self.assertNotIn('"LEGAL_ACCEPTANCE_REQUIRED"', workflow)
        self.assertIn('"INVALID_PASSWORD"', workflow)
        self.assertNotIn("IDENTITY_REVIEW_REQUIRED", missing_probe)
        self.assertIn('"/?mode=signup"', workflow)
        self.assertIn("for marker in \'Sign in\' \'Sign up\' \'Create account\' \'Reset password\' \'You do not need an ID document, ID number, selfie or identity approval to create an account.\'; do", workflow)
        self.assertIn("flutter_bootstrap.js", workflow)
        self.assertIn("main.dart.js", workflow)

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
        self.assertIn("confirm_diagnostic_wake:", workflow)
        self.assertIn("default: false", workflow[workflow.index("confirm_diagnostic_wake:"):workflow.index("permissions:")])
        self.assertIn("Run a read-only TCP/25, public IPv4 and PTR diagnostic", workflow)
        self.assertIn("default: true", workflow[workflow.index("diagnose_native_mail_egress:"):workflow.index("permissions:")])
        self.assertIn("if: false # Retired: no InstaBox/VPS production deployment is permitted.", workflow)
        self.assertNotIn("if: github.event_name == 'workflow_dispatch' && (inputs.confirm_production_deploy == true", workflow)
        self.assertNotIn("if: github.event_name == 'push'", workflow)
        self.assertIn(".tcp25.gmail.reachable == true", workflow)
        self.assertIn(".tcp25.outlook.reachable == true", workflow)
        self.assertIn(".tcp25.yahoo.reachable == true", workflow)
        self.assertIn(".smtp_starttls.gmail.ok == true", workflow)
        self.assertIn(".smtp_starttls.outlook.ok == true", workflow)
        self.assertIn(".smtp_starttls.yahoo.ok == true", workflow)
        self.assertIn("needs: [validate, diagnose-native-mail-egress]", workflow)
        self.assertIn("always()", workflow)
        self.assertNotIn("needs['diagnose-native-mail-egress'].result", workflow)
        self.assertIn("remote deployment performs its own live SMTP preflight", workflow)
        self.assertIn("keeps native mail fail-closed", workflow)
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
