# Testagram InstaBox Sentinel

An external Cloudflare Worker that receives signed InstaBox lifecycle webhooks and requests recovery of the Testagram VPS immediately after an unexpected stop. It runs outside the VPS and complements (does not replace) the GitHub Actions watchdog.

## Safety contract

- `sandbox.stopped` may request a start only after the provider snapshot confirms the exact machine is stopped, `desiredState=running`, and no lifecycle operation is active.
- `sandbox.suspended`, `sandbox.started` and unrelated lifecycle events are durably recorded. An idle suspension is classified as `native_wake_on_request`: the next genuine public-port request wakes it. The canonical CDN Worker handles that request through InstaBox's `/wake` endpoint, waits for provider runtime and private application readiness, then replays only explicitly replay-safe requests. The Sentinel does not create a second wake coordinator or force-resume idle pauses, which would create a resume/idle-pause loop and defeat the Free-plan policy.
- A user-requested suspension is explicitly respected. Other suspension reasons (including provider cooldowns) are recorded for diagnosis, not automatically resumed; the canonical CDN recovery path preserves provider `Retry-After` when a wake is refused.
- The Worker verifies the raw request body with InstaBox's HMAC-SHA256 signature, rejects timestamps outside five minutes, and checks delivery/event IDs.
- The event machine ID must match the unique InstaBox machine named `testagramdb`.
- Before starting, it fetches the current machine snapshot and requires `state=stopped`, `desiredState=running`, and no active `operationId`.
- Every start uses a deterministic `Idempotency-Key` based on the webhook delivery ID. A Durable Object serializes deliveries and stores event outcomes; failed provider calls are retried with exponential backoff for up to eight attempts, then marked failed and logged without exposing credentials.
- It never stops a machine, force-resumes an idle-suspended machine, changes storage, runs migrations, or touches database volumes. A separate, explicit operator recovery may resume a manually suspended machine after intent and cooldown are checked.
- The InstaBox public webhook responds quickly with HTTP 202; provider recovery runs asynchronously. GitHub failure webhooks are durably queued for triage and never trigger production mutations.
- No credential values are written to source, repository variables, logs, or test fixtures.

## Deploy

The GitHub Actions workflow `.github/workflows/deploy-instabox-sentinel.yml` deploys this directory when changes land on `main`. Configure these GitHub Actions secrets first:

- `CLOUDFLARE_API_TOKEN`: scoped to Workers Scripts read/edit and the required account permissions.
- `CLOUDFLARE_ACCOUNT_ID`: Cloudflare account ID.
- `INSTABOX_WATCHDOG_API_KEY`: the existing Testagram secret already used by the five-minute watchdog. The deploy workflow transfers its value directly into the Worker as the encrypted `INSTABOX_API_KEY` secret; it is never printed or committed.
- The webhook signing secret is provisioned directly from InstaBox into the Cloudflare Worker during the one-time webhook bootstrap. It is not printed or committed. The old GitHub Actions `INSTABOX_WEBHOOK_SECRET` entry is not used by subsequent deployments.

The workflow uploads the existing `INSTABOX_WATCHDOG_API_KEY` as an encrypted Worker secret during deployment. Reuse that same restricted key; it must have `machines:read` and `machines:write` for the workspace containing `testagramdb`. Do not create a second provider key solely for this Worker.

The one-time bootstrap registers or finds the exact endpoint `https://testagram.site/webhooks/instabox`, enforces the `sandbox.stopped`, `sandbox.suspended`, and `sandbox.started` subscriptions, rotates the signing secret, uploads the fresh value directly to Cloudflare, and sends a test delivery. Subsequent deployments preserve the Worker signing secret and do not rotate it. The signing secret is never printed or committed. Never paste credentials into chat, source code, issues, or repository variables.

## Register the InstaBox webhook

The production endpoint is `https://testagram.site/webhooks/instabox`. The one-time bootstrap is performed by the Sentinel deployment workflow. It finds an existing endpoint at that exact URL or creates one, restricts it to `sandbox.stopped`, `sandbox.suspended`, and `sandbox.started`, rotates the signing secret to invalidate any previously exposed value, stores the new secret directly in Cloudflare, and verifies a `webhook.test` delivery. Suspension events are telemetry, not a force-resume trigger.

Use the dashboard/CLI delivery test and confirm a valid test delivery receives HTTP 202. Then verify the Worker logs show only safe event/action metadata. Do not stop the production VPS to test recovery; use InstaBox's webhook test or a non-production machine first.

## GitHub event intake for the seven Testagram repositories

The Worker also accepts signed GitHub webhooks at `https://testagram.site/webhooks/github`. It verifies GitHub's `X-Hub-Signature-256` HMAC against the raw request body, enforces a fixed seven-repository allowlist, deduplicates deliveries in the Durable Object ledger, and classifies completed failed workflow runs, failed check runs and failed deployment statuses by Testagram organ.

Configure one GitHub repository webhook on each of these repositories:

- `Trendyzima/testagram-flutter-client-` — Flutter Client
- `Trendyzima/Testagram-backend-` — Backend
- `Trendyzima/Testagram-data-centre-` — Data Centre
- `Trendyzima/cdn-` — CDN
- `Trendyzima/federated-content` — Federation
- `Trendyzima/the-algorithm` — Algorithm
- `Trendyzima/testagram-api` — API Contract Control Plane

For each repository, use **Settings → Webhooks → Add webhook** with:
- Payload URL: `https://testagram.site/webhooks/github`
- Content type: `application/json`
- Secret: the same newly generated high-entropy secret stored as the Cloudflare Worker secret `GITHUB_WEBHOOK_SECRET`
- Events: **Workflow runs** (`workflow_run`), **Check runs** (`check_run`), and **Deployment statuses** (`deployment_status`).

Do not paste the secret into chat, a commit, an issue, or a repository variable. Configure the Worker secret with the approved Cloudflare deployment/admin process. Send a GitHub test delivery and verify HTTP 202 plus a corresponding structured Worker log before considering that repository connected.

The GitHub intake is deliberately **triage-only**: it records the organ, severity, workflow/check, conclusion, run URL and head SHA. It does not merge, deploy, restart, roll back, modify DNS, touch credentials, or mutate production data. P1/P2 classification is a signal for the recovery controller and operator, not authorization to perform a production mutation. Service-specific recovery policies must be reviewed and tested separately before any automated remediation is enabled.

## Monitoring and rollback

- The GitHub watchdog is operator-dispatched only; it is not a five-minute scheduled job. Use it for deliberate diagnostics/recovery after confirming operator intent. It requires `desiredState=running` before any lifecycle action.
- Check InstaBox webhook delivery history and Cloudflare Worker logs after initial registration.
- A provider/API failure is retried by the Durable Object alarm; repeated failures remain visible in Worker logs and InstaBox delivery history.
- A start request is not recorded as recovered when it is merely accepted: the Durable Object polls the exact InstaBox operation and then independently reads the exact machine until `state=running` and `desiredState=running` are confirmed. Pending operations remain `starting`; operation failures, identity mismatches and a ten-minute verification timeout fail closed and remain visible in logs.
- To disable event-driven recovery, disable/delete the InstaBox webhook endpoint. The GitHub watchdog remains independent.
- Health check: `GET /healthz`.

## Local tests

Run with Node.js 20 or newer:

```sh
node --test infra/instabox-sentinel/test/index.test.mjs
```
