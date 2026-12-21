# InstaBox native mail egress acceptance runbook

This runbook covers the provider-controlled network prerequisites for Testagram's direct-to-recipient-MX mail transport.

## Required identity

The production sender must use one stable, dedicated public IPv4 address. The following must agree:

- The public IPv4 observed from the InstaBox machine.
- The GitHub Actions production environment variable `TESTAGRAM_MAIL_STATIC_EGRESS_IPV4`.
- The DNS-only A record `mail.testagram.site`.
- The provider-managed PTR record for that IPv4, which must resolve to `mail.testagram.site`.

Do not set `TESTAGRAM_MAIL_STATIC_EGRESS_IPV4` until InstaBox/AWS confirms in writing that the address is static, dedicated to this sender, and retained across restarts/redeployments. A public IP reflector alone cannot establish allocation ownership or permanence.

## Correct bootstrap order

1. Ask InstaBox to confirm the machine's underlying provider, region, public egress allocation, and whether outbound TCP/25 is restricted.
2. Obtain a static/dedicated IPv4 address if the current egress is not guaranteed stable.
3. Configure the GitHub Actions `production` environment variable `TESTAGRAM_MAIL_STATIC_EGRESS_IPV4` to that confirmed IPv4.
4. Run the dedicated GitHub Actions workflow **Bootstrap Testagram mail hostname in Cloudflare** from the Backend repository's Actions tab. Select the `production` environment and set `confirm_cloudflare_mail_a=true`. This workflow uses the existing `CLOUDFLARE_API_TOKEN` secret and the production environment variable above; it runs `scripts/bootstrap-instabox-mail-host-a.sh` and changes only the DNS-only `mail.testagram.site A` record. It refuses ambiguous A/CNAME states and verifies visibility through Cloudflare and Google public recursive resolvers. This is separate from the InstaBox deployment workflow and does not wake the machine or deploy services.
5. After the A record is publicly visible, the provider can configure the matching PTR. For EC2 Elastic IPs, AWS requires the corresponding forward A record before reverse DNS can be registered.
6. Request removal of any provider/EC2 outbound TCP/25 restriction. If the machine is EC2-backed, this is an AWS account/region-level support request; the InstaBox machine operator may need to submit it.
7. Re-run the read-only diagnostic and deployment. Native mail activation still requires two independent public IPv4 reflectors to match the approved static IP, matching PTR, TCP/25 reachability, certificate-verified SMTP STARTTLS to Gmail/Outlook/Yahoo, successful DNS/authentication reconciliation, and verified Cloudflare bounce ingress.

## Failure behaviour

- If the approved static-IP variable is absent, the dedicated DNS workflow refuses to run and makes no DNS change; native mail remains disabled.
- If observed VPS egress differs from the approved static IP, native mail remains disabled.
- If PTR is missing or mismatched, native mail remains disabled.
- If outbound TCP/25 or STARTTLS fails, core services can still deploy, but the mail outbox remains paused.
- A green deployment does not mean email is production-ready. Actual mailbox receipt, bounce/DSN processing, and verification-token consumption remain separate acceptance tests.

## AWS-specific checks

If InstaBox confirms the machine is backed by Amazon EC2:

- Confirm the sender uses an Elastic IP, not an ephemeral public address.
- Publish the forward A record first.
- Configure the Elastic IP reverse DNS/PTR to `mail.testagram.site`.
- Submit the AWS request to remove email-sending limitations for the correct AWS region and include the sender's use case and abuse-prevention controls.
- Confirm AWS approval and then retest from the actual InstaBox machine.

AWS documentation:
- [Remove EC2 outbound port 25 restrictions](https://repost.aws/knowledge-center/ec2-port-25-throttle)
- [Configure reverse DNS for EC2 email](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/Using_Elastic_Addressing_Reverse_DNS.html)

Do not work around a failed direct-MX acceptance by disabling checks or declaring mail healthy. An authenticated relay on TCP/587 or TCP/465 is a separate transport architecture decision and requires its own credentials, security review, retry, bounce, and delivery acceptance.
