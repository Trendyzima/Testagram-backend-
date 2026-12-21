from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]


class NativeMailDeploymentTest(unittest.TestCase):
    def test_existing_env_file_repairs_known_compose_progress_noise_before_source(self):
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        normalizer = deploy.split("normalize_env_file() {", 1)[1].split("\n}", 1)[0]
        self.assertIn("pre-compose-noise-repair", normalizer)
        self.assertIn('cp -a "$env_file" "$backup_file"', normalizer)
        self.assertIn('sed -i -E', normalizer)
        self.assertIn("Pulling|Pulled", normalizer)
        self.assertIn("Unsafe/malformed environment entry", normalizer)
        self.assertLess(deploy.index('normalize_env_file "$BASE_ENV"'), deploy.index('source "$BASE_ENV"'))

    def test_env_repair_removes_only_compose_noise_and_preserves_backup(self):
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        function = "normalize_env_file() {" + deploy.split("normalize_env_file() {", 1)[1].split("\n}", 1)[0] + "\n}"
        with tempfile.TemporaryDirectory() as directory:
            env_file = Path(directory) / ".env"
            env_file.write_bytes(b"APP_ENV=production\r\nPulling\r\nDATABASE_URL=postgres://db\r\n")
            result = subprocess.run(
                ["bash", "-c", function + '\nnormalize_env_file "$1"', "bash", str(env_file)],
                capture_output=True, text=True,
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(env_file.read_text(), "APP_ENV=production\nDATABASE_URL=postgres://db\n")
            backup = Path(str(env_file) + ".pre-compose-noise-repair")
            self.assertTrue(backup.exists())
            self.assertIn("Pulling", backup.read_text())

    def test_env_repair_refuses_unrecognized_executable_line(self):
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        function = "normalize_env_file() {" + deploy.split("normalize_env_file() {", 1)[1].split("\n}", 1)[0] + "\n}"
        with tempfile.TemporaryDirectory() as directory:
            env_file = Path(directory) / ".env"
            env_file.write_text("APP_ENV=production\nmalicious-command\n")
            result = subprocess.run(
                ["bash", "-c", function + '\nnormalize_env_file "$1"', "bash", str(env_file)],
                capture_output=True, text=True,
            )
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("Unsafe/malformed environment entry", result.stdout)

    def test_staff_invitation_producer_shares_outbox_encryption_key_with_api_worker(self):
        compose = (ROOT / "deploy/self-hosted/docker-compose.yml").read_text()
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        admin = compose.split("  admin-console:\n", 1)[1].split("\n  flutter-web:", 1)[0]
        api = compose.split("  api:\n", 1)[1].split("\n  admin-console:", 1)[0]
        self.assertIn("TESTAGRAM_MAIL_ENCRYPTION_KEY: ${TESTAGRAM_MAIL_ENCRYPTION_KEY:?Set TESTAGRAM_MAIL_ENCRYPTION_KEY in .env}", admin)
        self.assertIn("TESTAGRAM_MAIL_ENCRYPTION_KEY: ${TESTAGRAM_MAIL_ENCRYPTION_KEY:-}", api)
        self.assertIn('verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_MAIL_ENCRYPTION_KEY "$TESTAGRAM_MAIL_ENCRYPTION_KEY"', deploy)
        self.assertIn('verify_container_env "$BASE_ENV" "$BASE_COMPOSE" admin-console TESTAGRAM_MAIL_ENCRYPTION_KEY "$TESTAGRAM_MAIL_ENCRYPTION_KEY"', deploy)
        self.assertIn('build api admin-console', deploy)
        self.assertIn('up -d --force-recreate object-storage object-init api admin-console flutter-web caddy', deploy)

    def test_vps_owns_and_mounts_dkim_private_key(self):
        script = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        compose = (ROOT / "deploy/self-hosted/docker-compose.yml").read_text()
        self.assertIn("openssl genpkey -algorithm RSA", script)
        self.assertIn('chmod 600 "$MAIL_KEY_DIR/dkim-private.pem"', script)
        self.assertIn('chown 100:100 "$MAIL_KEY_DIR"', script)
        self.assertIn("/data/home/testagram/mail-keys:/run/testagram-mail:ro", compose)
        self.assertIn("TESTAGRAM_DKIM_PRIVATE_KEY_FILE", compose)
        self.assertIn("ensure_hex_secret TESTAGRAM_MAIL_VERP_KEY", script)
        self.assertIn("ensure_hex_secret TESTAGRAM_MAIL_ENCRYPTION_KEY", script)
        self.assertIn("TESTAGRAM_MAIL_VERP_KEY", compose)
        self.assertIn('chmod 600 "$BASE_ENV"', script)
        self.assertIn("TESTAGRAM_MAIL_VERP_KEY", (ROOT / "cmd/api/mail_return_path.go").read_text())

    def test_outbound_mail_stays_paused_until_cloudflare_bounce_route_is_verified(self):
        compose = (ROOT / "deploy/self-hosted/docker-compose.yml").read_text()
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        mail = (ROOT / "cmd/api/mail.go").read_text()
        self.assertIn("TESTAGRAM_MAIL_DELIVERY_ENABLED", compose)
        self.assertIn("export TESTAGRAM_MAIL_DELIVERY_ENABLED", deploy)
        self.assertIn('!strings.EqualFold(strings.TrimSpace(os.Getenv("TESTAGRAM_MAIL_DELIVERY_ENABLED")), "true")', mail)
        pause = deploy.index("write_env_value TESTAGRAM_MAIL_DELIVERY_ENABLED false")
        api_start = deploy.index("up -d --force-recreate object-storage object-init api")
        worker = deploy.index("deploy-cloudflare-bounce-worker.sh")
        enable = deploy.index("write_env_value TESTAGRAM_MAIL_DELIVERY_ENABLED true")
        api_restart = deploy.index("--no-deps --force-recreate api", enable)
        self.assertLess(pause, api_start)
        self.assertLess(api_start, worker)
        self.assertLess(worker, enable)
        self.assertLess(enable, api_restart)
        runtime_assertion = deploy.index('if ! sudo docker exec "$api_container" sh -ec', api_restart)
        self.assertGreater(runtime_assertion, api_restart)
        self.assertIn('printenv TESTAGRAM_MAIL_DELIVERY_ENABLED', deploy)
        self.assertIn('= true', deploy[runtime_assertion:])

    def test_native_mail_diagnostic_code_is_retained_but_job_disabled(self):
        workflow = (ROOT / ".github/workflows/instabox-deploy.yml").read_text()
        diagnostic = workflow.split("  diagnose-native-mail-egress:", 1)[1].split("\n  deploy:", 1)[0]
        self.assertIn("if: false # Retired: Testagram has no VPS dependency; retain this code for historical audit only.", diagnostic)
        self.assertIn("uses: actions/checkout@v4", diagnostic)
        self.assertIn("scripts/instabox-machine-lifecycle.py", diagnostic)
        self.assertIn("/v1/machines/$INSTABOX_MACHINE_ID/wake", diagnostic)
        self.assertIn("/v1/machines/$INSTABOX_MACHINE_ID/start", diagnostic)
        wake = diagnostic.index("/v1/machines/$INSTABOX_MACHINE_ID/wake")
        exec_call = diagnostic.index('python3 scripts/instabox-exec.py "$INSTABOX_MACHINE_ID" 150')
        self.assertLess(wake, exec_call)
        self.assertIn('if [[ "$desired_state" != "running" ]]', diagnostic)
        self.assertIn("Idempotency-Key: testagram-diagnostic-${lifecycle_label}-", diagnostic)

    def test_instabox_uses_http_bounce_ingress_not_unreachable_smtp_port(self):
        compose = (ROOT / "deploy/self-hosted/docker-compose.yml").read_text()
        main = (ROOT / "cmd/api/main.go").read_text()
        bounce = (ROOT / "cmd/api/mail_bounce.go").read_text()
        self.assertIn("TESTAGRAM_MAIL_BOUNCE_LISTEN_ADDR:-}", compose)
        self.assertNotIn('"25:2525"', compose)
        self.assertIn("startNativeBounceSMTP(signalCtx, db, bounceAddr)", main)
        self.assertIn("nativeBounceDomain", bounce)
        self.assertIn("tls.Server(conn, tlsConfig)", bounce)
        self.assertIn("recipient does not match the original message", bounce)

    def test_native_feedback_migration_is_mounted_and_applied(self):
        compose = (ROOT / "deploy/self-hosted/docker-compose.yml").read_text()
        script = (ROOT / "deploy/self-hosted/apply-native-identity-migrations.sh").read_text()
        migration = (ROOT / "migrations/20261126_testagram_native_mail_feedback.sql").read_text()
        self.assertIn("20261126_testagram_native_mail_feedback.sql", compose)
        self.assertIn("apply_migration 058h_testagram_native_mail_feedback.sql", script)
        self.assertIn("return_path_tokens", migration)
        self.assertIn("inbound_reports", migration)
        historical_event = "mail" + "jet.bounce"
        self.assertIn(repr(historical_event), migration)

    def test_cloudflare_worker_proves_api_reachability_before_email_route(self):
        worker = (ROOT / "cloudflare/email-bounce-worker/src/index.ts").read_text()
        final_config = (ROOT / "cloudflare/email-bounce-worker/wrangler.toml").read_text()
        probe_config = (ROOT / "cloudflare/email-bounce-worker/wrangler-probe.toml").read_text()
        bootstrap_config = (ROOT / "cloudflare/email-bounce-worker/wrangler-bootstrap.toml").read_text()
        deploy = (ROOT / "scripts/deploy-cloudflare-bounce-worker.sh").read_text()
        workflow = (ROOT / ".github/workflows/instabox-deploy.yml").read_text()
        handler = (ROOT / "cmd/api/mail_bounce_http.go").read_text()
        self.assertIn('workers_dev = true', probe_config)
        self.assertIn('workers_dev = false', final_config)
        self.assertIn('url.pathname !== "/__health"', worker)
        self.assertIn('probe.status !== 401', worker)
        self.assertIn('X-Testagram-Bounce-Endpoint', worker)
        self.assertIn('X-Testagram-Bounce-Endpoint', handler)
        self.assertLess(deploy.index("wrangler-probe.toml"), deploy.index("wrangler.toml"))
        self.assertIn('worker_health_status" != 204', deploy)
        self.assertIn("X-Testagram-Bounce-Endpoint", deploy)
        self.assertIn(".result.enabled == false", deploy)
        self.assertIn(".result.previews_enabled == false", deploy)
        self.assertIn("-X POST", deploy)
        self.assertIn("wrangler deploy --dry-run --config wrangler-bootstrap.toml", workflow)
        self.assertIn("wrangler deploy --dry-run --config wrangler-probe.toml", workflow)
        self.assertIn("wrangler deploy --dry-run --config wrangler.toml", workflow)

    def test_cloudflare_bounce_ingress_is_inbound_only_and_authenticated(self):
        compose = (ROOT / "deploy/self-hosted/docker-compose.yml").read_text()
        main = (ROOT / "cmd/api/main.go").read_text()
        handler = (ROOT / "cmd/api/mail_bounce_http.go").read_text()
        worker = (ROOT / "cloudflare/email-bounce-worker/src/index.ts").read_text()
        wrangler = (ROOT / "cloudflare/email-bounce-worker/wrangler.toml").read_text()
        script = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        self.assertNotIn("TESTAGRAM_MAIL_BOUNCE_INGRESS_SECRET", compose)
        self.assertIn("TESTAGRAM_MAIL_ENCRYPTION_KEY", compose)
        self.assertIn("TESTAGRAM_MAIL_BOUNCE_INGRESS_KEY", script)
        self.assertIn("bounce-ingress-hmac-sha256", script)
        self.assertNotIn("ensure_hex_secret TESTAGRAM_MAIL_BOUNCE_INGRESS_SECRET", script)
        self.assertIn("nativeBounceIngressPath", main)
        self.assertIn("hmac.New(sha256.New", handler)
        self.assertIn("nativeBounceIngressMaxSkew", handler)
        self.assertIn("processNativeBounceReport", handler)
        self.assertIn("message.raw", worker)
        self.assertIn("[400, 413, 422]", worker)
        self.assertIn("message.setReject", worker)
        self.assertIn('method: "POST"', worker)
        self.assertIn("HMAC", worker)
        self.assertNotIn("env.EMAIL.send", worker)
        self.assertIn('addresses = ["b@bounces.testagram.site"]', wrangler)

    def test_instabox_dns_and_cloudflare_bounce_worker_are_deployed_without_smtp_ingress(self):
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        dns = (ROOT / "scripts/reconcile-instabox-native-mail-dns.sh").read_text()
        worker_deploy = (ROOT / "scripts/deploy-cloudflare-bounce-worker.sh").read_text()
        workflow = (ROOT / ".github/workflows/instabox-deploy.yml").read_text()
        self.assertIn("verify-instabox-native-mail-egress.sh", deploy)
        self.assertIn("reconcile-instabox-native-mail-dns.sh", deploy)
        self.assertIn("deploy-cloudflare-bounce-worker.sh", deploy)
        self.assertIn("CLOUDFLARE_API_TOKEN", workflow)
        self.assertIn("CLOUDFLARE_WORKERS_DEPLOY_TOKEN", workflow)
        self.assertNotIn("CLOUDFLARE_DNS_API_TOKEN", workflow)
        self.assertNotIn("CLOUDFLARE_BOUNCE_WORKER_API_TOKEN", workflow)
        self.assertNotIn("TESTAGRAM_NATIVE_MAIL_EXPECTED_EGRESS_IPV4", workflow)
        self.assertIn("proxied:false", dns)
        self.assertIn("include:_spf.mx.cloudflare.net", dns)
        self.assertIn("ip4:$PUBLIC_IPV4", dns)
        self.assertIn("tg2026._domainkey.testagram.site", dns)
        self.assertNotIn('write_record MX', dns)
        self.assertIn(".result.support_subaddress == true", worker_deploy)
        self.assertIn("zone-wide", worker_deploy)
        self.assertNotIn("-X PATCH", worker_deploy)
        self.assertIn("wrangler deploy", worker_deploy)
        self.assertIn("wrangler secret put TESTAGRAM_BOUNCE_INGRESS_SECRET", worker_deploy)
        self.assertIn("bounces.testagram.site", worker_deploy)
        self.assertIn("existing-rules.json", worker_deploy)
        self.assertIn("pre-existing routing rule", worker_deploy)
        self.assertIn('--arg worker "testagram-bounce-ingress"', worker_deploy)
        self.assertIn("api.testagram.site/internal/mail/bounce", worker_deploy)

    def test_legacy_production_deploy_is_disabled(self):
        workflow = (ROOT / ".github/workflows/instabox-deploy.yml").read_text()
        deploy_header = workflow.split("  deploy:", 1)[1].split("    name:", 1)[0]
        self.assertIn("if: false # Retired: no InstaBox/VPS production deployment is permitted.", deploy_header)
        self.assertNotIn("inputs.confirm_production_deploy == true", deploy_header)
        self.assertNotIn("github.event_name == 'push'", deploy_header)
    def test_read_only_mail_diagnostic_and_core_deploy_are_disabled(self):
        workflow = (ROOT / ".github/workflows/instabox-deploy.yml").read_text()
        job_start = workflow.index("  diagnose-native-mail-egress:")
        job_end = workflow.index("  deploy:", job_start)
        diagnostic = workflow[job_start:job_end]
        deploy = workflow[job_end:]
        self.assertIn("if: false # Retired: Testagram has no VPS dependency; retain this code for historical audit only.", diagnostic)
        self.assertNotIn("github.event_name == 'push'", diagnostic)
        self.assertIn("needs: [validate, diagnose-native-mail-egress]", deploy)
        self.assertIn("always()", deploy)
        self.assertIn("needs: [validate, diagnose-native-mail-egress]", deploy)
        self.assertIn("if: false # Retired: no InstaBox/VPS production deployment is permitted.", deploy)
        self.assertNotIn("needs.validate.result == 'success'", deploy)
        self.assertNotIn("needs['diagnose-native-mail-egress'].result", deploy)
        self.assertIn("remote deployment performs its own live SMTP preflight", deploy)
        self.assertIn("keeps native mail fail-closed", deploy)
        self.assertIn("Read-only InstaBox native mail network diagnostic", diagnostic)
        self.assertIn(".ptr_matches_mail_host == true", diagnostic)
        self.assertIn(".tcp25.gmail.reachable == true", diagnostic)
        self.assertIn(".tcp25.outlook.reachable == true", diagnostic)
        self.assertIn(".tcp25.yahoo.reachable == true", diagnostic)
        self.assertIn(".smtp_starttls.gmail.ok == true", diagnostic)
        self.assertIn(".smtp_starttls.outlook.ok == true", diagnostic)
        self.assertIn(".smtp_starttls.yahoo.ok == true", diagnostic)
        self.assertIn("certificate-verified SMTP STARTTLS", diagnostic)
        self.assertIn('python3 scripts/instabox-exec.py "$INSTABOX_MACHINE_ID" 150', diagnostic)
        self.assertIn("socket.create_connection", diagnostic)
        self.assertIn("socket.gethostbyaddr", diagnostic)
        self.assertNotIn("CLOUDFLARE_DNS_API_TOKEN", diagnostic)
        self.assertNotIn("wrangler deploy", diagnostic)
        self.assertNotIn("docker compose", diagnostic)


    def test_mail_a_record_bootstraps_before_ptr_and_static_ip_is_attested(self):
        workflow = (ROOT / ".github/workflows/instabox-deploy.yml").read_text()
        bootstrap = (ROOT / "scripts/bootstrap-instabox-mail-host-a.sh").read_text()
        verify = (ROOT / "scripts/verify-instabox-native-mail-egress.sh").read_text()
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        runbook = (ROOT / "docs/instabox-native-mail-egress-runbook.md").read_text()
        self.assertIn("TESTAGRAM_MAIL_STATIC_EGRESS_IPV4", runbook)
        self.assertIn("A record first", runbook)
        self.assertIn("mail remains disabled", runbook)
        self.assertIn("TESTAGRAM_MAIL_STATIC_EGRESS_IPV4", workflow)
        self.assertIn("Bootstrap mail forward DNS before provider PTR configuration", workflow)
        self.assertIn("bash scripts/bootstrap-instabox-mail-host-a.sh", workflow)
        self.assertIn("core deployment continues, but native mail remains disabled", workflow)
        self.assertLess(workflow.index("Bootstrap mail forward DNS before provider PTR configuration"),
                        workflow.index("Start deployment on the machine"))
        self.assertIn("proxied:false", bootstrap)
        self.assertIn("Multiple A records exist", bootstrap)
        self.assertIn("CNAME exists", bootstrap)
        self.assertIn("cloudflare-dns.com/dns-query", bootstrap)
        self.assertIn("dns.google/resolve", bootstrap)
        self.assertIn("provider-confirmed static", bootstrap)
        self.assertIn("TESTAGRAM_MAIL_STATIC_EGRESS_IPV4", verify)
        self.assertIn("does not match provider-confirmed static IP", verify)
        self.assertIn("ptr != \"mail.testagram.site\"", verify)
        self.assertIn("TESTAGRAM_MAIL_STATIC_EGRESS_IPV4:$mail_static_ipv4", deploy)

    def test_verp_hmac_preserves_case_sensitive_token(self):
        handler = (ROOT / "cmd/api/mail_bounce_http.go").read_text()
        worker = (ROOT / "cloudflare/email-bounce-worker/src/index.ts").read_text()
        self.assertIn("canonicalNativeBounceRecipient", handler)
        self.assertIn("recipient[:at]", handler)
        self.assertNotIn("message.to.trim().toLowerCase()", worker)
        self.assertIn("rawRecipient.slice(0, at)", worker)
        self.assertIn("rawRecipient.slice(at + 1).toLowerCase()", worker)
        self.assertIn("authentication-results", worker)
        self.assertIn("mx\\.cloudflare", worker)
        self.assertIn("spf|dkim|dmarc", worker)
        self.assertIn("trustedAuthenticationResult", worker)

    def test_native_sender_has_no_external_mail_provider_requirement(self):
        smtp = (ROOT / "cmd/api/mail_smtp.go").read_text()
        script = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        env_example = (ROOT / "deploy/self-hosted/.env.example").read_text()
        self.assertNotIn("MAILJET_SMTP_USERNAME", env_example)
        self.assertNotIn("MAILJET_SMTP_PASSWORD", env_example)
        self.assertNotIn("AUTH_FROM_EMAIL", env_example)
        self.assertIn("TESTAGRAM_MAIL_VERP_KEY", env_example)
        self.assertNotIn("TESTAGRAM_MAIL_BOUNCE_INGRESS_SECRET", env_example)
        self.assertIn("TESTAGRAM_MAIL_ENCRYPTION_KEY", env_example)
        self.assertIn("TESTAGRAM_DKIM_PRIVATE_KEY_FILE", env_example)
        self.assertIn("LookupMX", smtp)
        self.assertIn("client.StartTLS", smtp)
        self.assertNotIn("MAILJET_API_KEY", script)
        self.assertNotIn("MAILJET_SECRET_KEY", script)
        self.assertIn("native DKIM signing failed", smtp)
        self.assertIn("TESTAGRAM_MAIL_VERP_KEY", (ROOT / "cmd/api/mail_return_path.go").read_text())


    def test_instabox_large_deployment_script_uses_bounded_stdin_without_retrying_exec(self):
        script = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        self.assertIn('remote_command_bytes="$(LC_ALL=C printf \'%s\' "$REMOTE_COMMAND" | wc -c', script)
        self.assertIn("remote_command_bytes > 1048576", script)
        self.assertIn('--arg cmd "bash -s"', script)
        self.assertIn('--arg stdin "$REMOTE_COMMAND"', script)
        self.assertIn("'{cmd:$cmd,stdin:$stdin,envs:{", script)
        self.assertIn('python3 "$SCRIPT_DIR/instabox-exec.py" "$MACHINE_ID"', script)
        self.assertNotIn('--data-binary @- "$API/v1/machines/$MACHINE_ID/exec"', script)
        self.assertNotIn('-d "$payload" "$API/v1/machines/$MACHINE_ID/exec"', script)
        self.assertIn("execution outcome may be unknown. Do not retry automatically.", script)
        self.assertNotIn("curl --retry 3 --retry-all-errors --retry-delay 2 -fsS -X POST", script)


    def test_bounce_routing_subdomain_is_provisioned_through_cloudflare_api_before_sender_dns(self):
        script = (ROOT / "scripts/reconcile-instabox-native-mail-dns.sh").read_text()
        provision = script.index('api_write POST "$API/zones/$zone_id/email/routing/dns"')
        mx_verified = script.index('Verified Cloudflare Email Routing MX for $BOUNCE_HOST')
        sender_a = script.index('write_record A "$MAIL_HOST" "$PUBLIC_IPV4"')
        self.assertLess(provision, mx_verified)
        self.assertLess(mx_verified, sender_a)
        self.assertIn("{name:$name}", script)
        self.assertIn("Zone Settings:Edit", script)
        self.assertNotIn('write_record MX', script)
        self.assertIn("apex MX records and existing routing rules were not modified", script)

    def test_public_dns_is_verified_through_two_resolvers_before_outbox_activation(self):
        reconciler = (ROOT / "scripts/reconcile-instabox-native-mail-dns.sh").read_text()
        verifier = (ROOT / "scripts/verify_native_mail_public_dns.py").read_text()
        deploy = (ROOT / "scripts/start-instabox-deployment.sh").read_text()
        dns_check = reconciler.index("verify_native_mail_public_dns.py")
        dns_success = reconciler.index('Verified mail.testagram.site A')
        self.assertLess(dns_check, dns_success)
        self.assertIn("https://cloudflare-dns.com/dns-query", verifier)
        self.assertIn("https://dns.google/resolve", verifier)
        self.assertIn("mail.testagram.site", verifier)
        self.assertIn("bounces.testagram.site", verifier)
        self.assertIn("tg2026._domainkey.testagram.site", verifier)
        self.assertIn("_dmarc.testagram.site", verifier)
        self.assertIn("include:_spf.mx.cloudflare.net", verifier)
        self.assertIn("TESTAGRAM_MAIL_DELIVERY_ENABLED true", deploy)
        self.assertIn("verify_native_mail_public_dns.py", reconciler)

if __name__ == "__main__":
    unittest.main()
