import pathlib
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[1]


class InstaBoxNativeMailEgressTests(unittest.TestCase):
    def test_egress_check_discovers_ipv4_and_requires_matching_ptr(self):
        script = (ROOT / "scripts/verify-instabox-native-mail-egress.sh").read_text()
        self.assertNotIn("TESTAGRAM_NATIVE_MAIL_EXPECTED_EGRESS_IPV4", script)
        self.assertIn("api.ipify.org", script)
        self.assertIn("checkip.amazonaws.com", script)
        self.assertIn("socket.gethostbyaddr", script)
        self.assertIn("mail.testagram.site", script)
        self.assertIn("address.is_global", script)
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        self.assertIn('"gmail": ["gmail-smtp-in.l.google.com"]', deploy)
        self.assertIn('"outlook": ["outlook-com.olc.protection.outlook.com"]', deploy)
        self.assertIn('"mta5.am0.yahoodns.net"', deploy)
        self.assertIn('"mta6.am0.yahoodns.net"', deploy)
        self.assertIn('"mta7.am0.yahoodns.net"', deploy)
        self.assertIn("smtplib.SMTP", deploy)
        self.assertIn("ssl.create_default_context()", deploy)
        self.assertIn("certificate-validated STARTTLS", deploy)
        self.assertIn("Direct SMTP TCP/25 + verified STARTTLS preflight failed", deploy)
        workflow = (ROOT / ".github/workflows/instabox-deploy.yml").read_text()
        self.assertIn(".tcp25.gmail.reachable == true", workflow)
        self.assertIn(".tcp25.outlook.reachable == true", workflow)
        self.assertIn(".tcp25.yahoo.reachable == true", workflow)
        self.assertIn(".tcp25.yahoo.reachable == true", workflow)

    def test_deploy_discovers_the_verified_egress_ip(self):
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        workflow = (ROOT / ".github/workflows/instabox-deploy.yml").read_text()
        self.assertIn("verify-instabox-native-mail-egress.sh", deploy)
        self.assertIn("TESTAGRAM_MAIL_EGRESS_IPV4", deploy)
        self.assertNotIn("TESTAGRAM_NATIVE_MAIL_EXPECTED_EGRESS_IPV4", workflow)

    def test_core_deploy_continues_when_mail_preflight_fails_but_outbox_stays_paused(self):
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        workflow = (ROOT / ".github/workflows/instabox-deploy.yml").read_text()
        self.assertIn("MAIL_EGRESS_READY=false", deploy)
        self.assertIn("MAIL_DNS_READY=false", deploy)
        self.assertIn("MAIL_BOUNCE_READY=false", deploy)
        self.assertIn('if [[ "$MAIL_EGRESS_READY" == "true" && "$MAIL_DNS_READY" == "true" && "$MAIL_BOUNCE_READY" == "true" ]]', deploy)
        self.assertIn('write_env_value TESTAGRAM_MAIL_DELIVERY_ENABLED false', deploy)
        self.assertIn("Core services deployed; native mail outbox remains paused", deploy)
        deploy_header = workflow.split("  deploy:", 1)[1].split("    name:", 1)[0]
        self.assertIn("needs: [validate, diagnose-native-mail-egress]", deploy_header)
        self.assertIn("always()", deploy_header)
        self.assertIn("if: false # Retired: no InstaBox/VPS production deployment is permitted.", deploy_header)
        self.assertNotIn("inputs.confirm_production_deploy == true", deploy_header)
        self.assertNotIn("needs['diagnose-native-mail-egress'].result", deploy_header)
        self.assertIn("remote deployment performs its own live SMTP preflight", deploy_header)

    def test_exec_diagnostic_uses_cmd_field_after_provider_cmd_required_error(self):
        workflow = (ROOT / ".github/workflows/instabox-deploy.yml").read_text()
        diagnostic = workflow.split("  diagnose-native-mail-egress:", 1)[1].split("\n  deploy:", 1)[0]
        self.assertIn("cmd is required", diagnostic)
        self.assertIn("'{cmd:$cmd,timeoutSeconds:$timeoutSeconds}'", diagnostic)
        self.assertNotIn("'{argv:", diagnostic)
        self.assertIn('(.cmd | type == "string" and length > 0)', diagnostic)

    def test_instabox_disables_inbound_smtp_listener_and_host_port_probe(self):
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        compose = (ROOT / "deploy/self-hosted/docker-compose.yml").read_text()
        self.assertIn('write_env_value TESTAGRAM_MAIL_BOUNCE_LISTEN_ADDR ""', deploy)
        self.assertNotIn('write_env_value TESTAGRAM_MAIL_BOUNCE_LISTEN_ADDR ":2525"', deploy)
        self.assertNotIn('/dev/tcp/127.0.0.1/25', deploy)
        self.assertNotIn('"25:2525"', compose)


if __name__ == "__main__":
    unittest.main()
