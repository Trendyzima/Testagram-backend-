set -euo pipefail
API="https://api.instabox.sh"
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
MACHINE_ID="${MACHINE_ID:?machine output is required}"
AUTH_PUBLIC_BASE_URL="${AUTH_PUBLIC_BASE_URL:-https://testagram.site}"
TESTAGRAM_AUTH_JWT_SECRET="${TESTAGRAM_AUTH_JWT_SECRET:-}"
TESTAGRAM_VIDEO_NETWORK="${TESTAGRAM_VIDEO_NETWORK:-testagram-video-private}"
TESTAGRAM_EDGE_PROXY_SHARED_TOKEN="${TESTAGRAM_EDGE_PROXY_SHARED_TOKEN:-}"
TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN="${TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN:-}"
[[ -n "${CLOUDFLARE_API_TOKEN:-}" ]] || { echo "::error::The existing CLOUDFLARE_API_TOKEN is required to publish Testagram-owned SPF/DKIM/A records."; exit 1; }
[[ -n "${CLOUDFLARE_WORKERS_DEPLOY_TOKEN:-}" ]] || { echo "::error::The existing CLOUDFLARE_WORKERS_DEPLOY_TOKEN is required to deploy the inbound-only bounce Worker."; exit 1; }
[[ -n "${CLOUDFLARE_ACCOUNT_ID:-}" ]] || { echo "::error::CLOUDFLARE_ACCOUNT_ID is required to deploy the inbound-only bounce Worker."; exit 1; }

if [[ -n "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN" && ! "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN" =~ ^[A-Fa-f0-9]{64}$ ]]; then echo "::error::TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN must be exactly 32 random bytes encoded as 64 hexadecimal characters when configured."; exit 1; fi
[[ "$TESTAGRAM_EDGE_PROXY_SHARED_TOKEN" =~ ^[A-Fa-f0-9]{64}$ ]] || { echo "::error::TESTAGRAM_EDGE_PROXY_SHARED_TOKEN must be a configured 32-byte hexadecimal secret shared with the Cloudflare API Worker."; exit 1; }
[[ ${#TESTAGRAM_AUTH_JWT_SECRET} -ge 32 ]] || { echo "::error::Testagram native authentication requires TESTAGRAM_AUTH_JWT_SECRET with at least 32 characters."; exit 1; }
[[ "$AUTH_PUBLIC_BASE_URL" == https://* ]] || { echo "::error::AUTH_PUBLIC_BASE_URL must use HTTPS for native authentication."; exit 1; }
[[ "$TESTAGRAM_WEB_IMAGE" =~ ^ghcr\.io/trendyzima/testagram-web@sha256:[a-f0-9]{64}$ ]] || { echo "::error::TESTAGRAM_WEB_IMAGE must be the approved immutable digest before remote deployment starts."; exit 1; }
# GitHub Actions variables may contain accidental surrounding whitespace or CRLF.
# Normalize the edges but reject every value other than the exact boolean literals.
normalize_boolean() {
  local name="$1" default="$2" value
  value="${!name:-$default}"
  value="$(printf '%s' "$value" | tr -d '\r' | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')"
  case "$value" in
    true|false) printf -v "$name" '%s' "$value" ;;
    *) echo "::error::$name must be true or false (surrounding whitespace is ignored)."; exit 1 ;;
  esac
}
normalize_boolean FRESH_MEDIA_ENABLED false
normalize_boolean DATA_CENTRE_MEDIA_ENABLED false
normalize_boolean MEDIA_REPLICATION_ENABLED false
normalize_boolean TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED false
normalize_boolean TESTAGRAM_STAFF_WEBAUTHN_ENROLLMENT_ENABLED false
if [[ "$FRESH_MEDIA_ENABLED" == "true" && "$DATA_CENTRE_MEDIA_ENABLED" != "true" ]]; then
  echo "::error::FRESH_MEDIA_ENABLED=true requires DATA_CENTRE_MEDIA_ENABLED=true so the private Data Centre media service is available."
  exit 1
fi
# Ordinary Testagram account creation uses the native /api/auth/signup flow:
# it creates an unverified account and queues email OTP/link verification.
# It must never depend on private identity-evidence storage or staff review.
# The separate evidence-based /api/identity/applications workflow remains
# fail-closed in its own handler until private evidence storage and review
# readiness are available; disabling media must not disable ordinary signup.
if [[ "$DATA_CENTRE_MEDIA_ENABLED" != "true" ]]; then
  echo "Private identity-evidence applications remain unavailable; native self-service email-verified signup remains enabled."
fi
if [[ "$TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED" == "true" ]]; then
  [[ "$DATA_CENTRE_MEDIA_ENABLED" == "true" ]] || { echo "::error::Identity review cannot be enabled without the private Data Centre evidence-storage profile."; exit 1; }
  readiness_token="${TESTAGRAM_WEBAUTHN_READINESS_TOKEN:-}"
  [[ ${#readiness_token} -ge 32 ]] || { echo "::error::Identity review requires TESTAGRAM_WEBAUTHN_READINESS_TOKEN (32+ characters)."; exit 1; }
  [[ -n "${TESTAGRAM_WEBAUTHN_RPID:-}" ]] || { echo "::error::Identity review requires TESTAGRAM_WEBAUTHN_RPID."; exit 1; }
  [[ "${TESTAGRAM_WEBAUTHN_ORIGINS:-}" == https://* ]] || { echo "::error::Identity review requires HTTPS TESTAGRAM_WEBAUTHN_ORIGINS."; exit 1; }
fi
[[ -n "$TESTAGRAM_TERMS_VERSION" && ${#TESTAGRAM_TERMS_VERSION} -le 64 ]] || { echo "::error::Native account registration requires TESTAGRAM_TERMS_VERSION (1-64 characters)."; exit 1; }
[[ -n "$TESTAGRAM_PRIVACY_VERSION" && ${#TESTAGRAM_PRIVACY_VERSION} -le 64 ]] || { echo "::error::Native account registration requires TESTAGRAM_PRIVACY_VERSION (1-64 characters)."; exit 1; }
# Create an ephemeral, cryptographically strong service credential when no
# operator-provided value is supplied. It is transferred over the authenticated
# InstaBox control-plane request and persisted for both services on the VPS.
FEDERATION_BACKEND_INTERNAL_TOKEN="${FEDERATION_BACKEND_INTERNAL_TOKEN:-$(openssl rand -hex 32)}"
if [[ ${#FEDERATION_BACKEND_INTERNAL_TOKEN} -lt 64 ]]; then
  echo "::error::Federation service credential must contain at least 256 bits."
  exit 1
fi

read -r -d '' REMOTE_COMMAND <<'REMOTE_OUTER' || true
set -euo pipefail
# Export the approved digest in the remote parent shell so nohup's detached
# deployment process inherits it independently of InstaBox exec env handling.
export TESTAGRAM_WEB_IMAGE="__TESTAGRAM_WEB_IMAGE_PLACEHOLDER__"
ROOT=/data/home/testagram
mkdir -p "$ROOT/repos"
cat > "$ROOT/deploy.sh" <<'REMOTE_SCRIPT'
#!/usr/bin/env bash
set -Eeuo pipefail
ROOT=/data/home/testagram
DEPLOY_WEB_IMAGE="${TESTAGRAM_WEB_IMAGE:?TESTAGRAM_WEB_IMAGE was not forwarded into detached deployment}"
REPOS="$ROOT/repos"
BACKEND="$REPOS/backend"
DATACENTRE="$REPOS/data-centre"
mkdir -p "$REPOS" "$ROOT/storage/media"
# The Data Centre video worker runs as the unprivileged 65532:65532 identity.
# Bind mounts hide image-layer ownership, so provision the host-backed media
# root explicitly before Compose starts the worker. Keep this scoped to the
# dedicated media tree; never relax permissions on the VPS storage parent.
sudo install -d -o 65532 -g 65532 -m 0770 "$ROOT/storage/media"
sudo chown -R 65532:65532 "$ROOT/storage/media"
sudo chmod 0770 "$ROOT/storage/media"

trap 'code=$?; echo "DEPLOY_EXIT=$code"; if [[ "$code" -ne 0 ]]; then echo "Deployment stopped at line $LINENO"; fi' EXIT

if ! command -v git >/dev/null 2>&1 || ! command -v openssl >/dev/null 2>&1 || ! command -v curl >/dev/null 2>&1 || ! command -v python3 >/dev/null 2>&1; then
  sudo apt-get update
  sudo apt-get install -y git openssl curl jq ca-certificates python3
fi
if [[ ! -s /etc/ssl/certs/ca-certificates.crt ]]; then
  sudo apt-get update
  sudo apt-get install -y ca-certificates
fi
if ! command -v docker >/dev/null 2>&1; then
  sudo apt-get update
  sudo apt-get install -y docker.io docker-compose-v2
fi
sudo systemctl enable --now docker || sudo service docker start
if ! sudo docker compose version >/dev/null 2>&1; then
  sudo apt-get update
  sudo apt-get install -y docker-compose-v2
fi
sudo docker info >/dev/null

# Direct-MX delivery must work for every target mailbox family before the
# release can enable native mail. Test real TCP/25 sockets from the machine,
# not DNS-only resolution or a GitHub runner's network.
MAIL_MX_PREFLIGHT_READY=false
if python3 - <<'PY'
import json
import socket
import smtplib
import ssl
import sys

providers = {
    "gmail": ["gmail-smtp-in.l.google.com"],
    "outlook": ["outlook-com.olc.protection.outlook.com"],
    "yahoo": [
        "mta5.am0.yahoodns.net",
        "mta6.am0.yahoodns.net",
        "mta7.am0.yahoodns.net",
    ],
}
results = {}
for provider, hosts in providers.items():
    connected = None
    errors = []
    for host in hosts:
        try:
            addresses = socket.getaddrinfo(host, 25, socket.AF_INET, socket.SOCK_STREAM)
        except OSError as exc:
            errors.append(host + ": DNS " + type(exc).__name__)
            continue
        for item in addresses[:6]:
            address = item[4][0]
            try:
                with socket.create_connection((address, 25), timeout=7):
                    connected = {"host": host, "ipv4": address}
                    break
            except OSError as exc:
                errors.append(host + " " + address + ": " + type(exc).__name__)
        if connected:
            break

    tls = None
    tls_errors = []
    for host in hosts:
        try:
            with smtplib.SMTP(host, 25, timeout=7) as client:
                code, _ = client.ehlo("mail.testagram.site")
                if code != 250 or not client.has_extn("starttls"):
                    raise RuntimeError("MX did not advertise SMTP STARTTLS after EHLO")
                client.starttls(context=ssl.create_default_context())
                code, _ = client.ehlo("mail.testagram.site")
                if code != 250:
                    raise RuntimeError("post-TLS EHLO was not accepted")
                tls = {"ok": True, "host": host, "tls_version": client.sock.version()}
                break
        except Exception as exc:
            tls_errors.append(host + " " + type(exc).__name__ + ": " + str(exc))

    results[provider] = {
        "reachable": connected is not None,
        "connection": connected,
        "errors": errors[-3:],
        "starttls": tls or {"ok": False, "errors": tls_errors[-3:]},
    }
print(json.dumps(results, indent=2, sort_keys=True))
failed = [
    name for name, result in results.items()
    if not result["reachable"] or not result["starttls"]["ok"]
]
if failed:
    print("Direct SMTP TCP/25 + verified STARTTLS preflight failed for: " + ", ".join(failed), file=sys.stderr)
    raise SystemExit(1)
print("Verified direct SMTP TCP/25, EHLO and certificate-validated STARTTLS to Gmail, Outlook and Yahoo MX networks.")
PY
then
  MAIL_MX_PREFLIGHT_READY=true
else
  echo "::warning::Native email preflight failed. Core services will continue deploying, but native mail will remain disabled until SMTP egress is accepted."
fi

# Native Testagram mail connects directly to recipient MX hosts; no provider preflight or credentials are used.

sync_repo() {
  local url="$1" path="$2"
  if [[ -d "$path/.git" ]]; then
    git -C "$path" fetch --depth 1 origin main
    git -C "$path" reset --hard FETCH_HEAD
  else
    git clone --depth 1 --branch main "$url" "$path"
  fi
}

sync_repo https://github.com/Trendyzima/Testagram-backend-.git "$BACKEND"
TESTAGRAM_BACKEND_REVISION="$(git -C "$BACKEND" rev-parse HEAD)"
[[ "$TESTAGRAM_BACKEND_REVISION" =~ ^[a-f0-9]{40}$ ]] || {
  echo "::error::Could not resolve the exact deployed Backend source revision."
  exit 1
}
if [[ -n "${EXPECTED_BACKEND_REVISION:-}" && "$TESTAGRAM_BACKEND_REVISION" != "$EXPECTED_BACKEND_REVISION" ]]; then
  echo "::error::Backend source moved after this release was approved. Expected $EXPECTED_BACKEND_REVISION, fetched $TESTAGRAM_BACKEND_REVISION. Refusing a moving-main deployment."
  exit 1
fi
TESTAGRAM_BUILD_REVISION="$TESTAGRAM_BACKEND_REVISION"
export TESTAGRAM_BUILD_REVISION
echo "Backend release source revision: $TESTAGRAM_BACKEND_REVISION"
# The approved production deploy performs the one-time persistent Docker data-root migration.
sudo bash "$BACKEND/deploy/self-hosted/configure-instabox-docker-data-root.sh" --confirm
python3 "$BACKEND/scripts/instabox-host-preflight.py"
MAIL_EGRESS_READY=false
TESTAGRAM_MAIL_EGRESS_IPV4=""
if [[ "$MAIL_MX_PREFLIGHT_READY" == "true" ]] && TESTAGRAM_MAIL_EGRESS_IPV4="$(bash "$BACKEND/scripts/verify-instabox-native-mail-egress.sh")"; then
  MAIL_EGRESS_READY=true
  echo "Verified current InstaBox outbound SMTP IPv4 and PTR identity."
else
  TESTAGRAM_MAIL_EGRESS_IPV4=""
  echo "::warning::Public SMTP egress IPv4/PTR is not accepted. Native mail will remain paused; Backend, Data Centre and other core services can still deploy."
fi
export TESTAGRAM_MAIL_EGRESS_IPV4 MAIL_EGRESS_READY
sync_repo https://github.com/Trendyzima/Testagram-data-centre-.git "$DATACENTRE"

sync_repo https://github.com/Trendyzima/cdn-.git "$REPOS/cdn"
if [[ "$(git -C "$REPOS/cdn" rev-parse --is-shallow-repository)" == "true" ]]; then
  git -C "$REPOS/cdn" fetch --unshallow origin main
fi
CDN_RUNTIME_SHA="$(git -C "$REPOS/cdn" log -1 --format=%H -- go.mod go.sum Dockerfile cmd internal .github/workflows/container-release.yml)"
[[ "$CDN_RUNTIME_SHA" =~ ^[a-f0-9]{40}$ ]] || {
  echo "::error::Could not resolve the Go CDN runtime source revision."
  exit 1
}
resolve_cdn_image() {
  local image="$1" tag revision repo_digests digest
  tag="$image:sha-$CDN_RUNTIME_SHA"
  sudo docker pull "$tag"
  revision="$(sudo docker image inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$tag")"
  if [[ "$revision" != "$CDN_RUNTIME_SHA" ]]; then
    echo "::error::Go CDN image was built from $revision, expected $CDN_RUNTIME_SHA."
    return 1
  fi
  repo_digests="$(sudo docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$tag")"
  digest="$(grep -F "$image@sha256:" <<<"$repo_digests" | head -n 1 || true)"
  if [[ ! "$digest" =~ ^ghcr\.io/trendyzima/testagram-edge@sha256:[a-f0-9]{64}$ ]]; then
    echo "::error::Go CDN image did not resolve to an immutable GHCR manifest digest."
    return 1
  fi
  printf '%s' "$digest"
}
sync_repo https://github.com/Trendyzima/the-algorithm.git "$REPOS/algorithm"
sync_repo https://github.com/Trendyzima/federated-content.git "$REPOS/federated-content"
sync_repo https://github.com/Trendyzima/testagram-flutter-client-.git "$REPOS/flutter-client"

# Resolve the most recent source revision that can affect the Data Centre
# media/video runtime. The image workflow publishes all three images for this
# exact commit; a missing tag or mismatched OCI revision aborts deployment.
if [[ "$(git -C "$DATACENTRE" rev-parse --is-shallow-repository)" == "true" ]]; then
  git -C "$DATACENTRE" fetch --unshallow origin main
fi
DATA_CENTRE_RUNTIME_SHA="$(git -C "$DATACENTRE" log -1 --format=%H -- \
  go.mod go.sum internal/videomedia backend/internal/nativeauth backend/services/media backend/services/video \
  backend/services/video-worker .github/workflows/publish-runtime-images.yml)"
[[ "$DATA_CENTRE_RUNTIME_SHA" =~ ^[a-f0-9]{40}$ ]] || {
  echo "::error::Could not resolve the Data Centre media/video runtime source revision."
  exit 1
}
resolve_data_centre_image() {
  local image="$1" tag revision repo_digests digest
  tag="$image:sha-$DATA_CENTRE_RUNTIME_SHA"
  sudo docker pull "$tag"
  revision="$(sudo docker image inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$tag")"
  if [[ "$revision" != "$DATA_CENTRE_RUNTIME_SHA" ]]; then
    echo "::error::Data Centre image $image was built from $revision, expected $DATA_CENTRE_RUNTIME_SHA."
    return 1
  fi
  repo_digests="$(sudo docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$tag")"
  digest="$(grep -E "^$image@sha256:[a-f0-9]{64}$" <<<"$repo_digests" | head -n 1 || true)"
  if [[ ! "$digest" =~ ^ghcr\.io/trendyzima/testagram-(media|video|video-worker)@sha256:[a-f0-9]{64}$ ]]; then
    echo "::error::Data Centre image $image did not resolve to an immutable GHCR manifest digest."
    return 1
  fi
  printf '%s' "$digest"
}
TESTAGRAM_MEDIA_IMAGE="$(resolve_data_centre_image ghcr.io/trendyzima/testagram-media)"
TESTAGRAM_VIDEO_IMAGE="$(resolve_data_centre_image ghcr.io/trendyzima/testagram-video)"
TESTAGRAM_VIDEO_WORKER_IMAGE="$(resolve_data_centre_image ghcr.io/trendyzima/testagram-video-worker)"
echo "Resolved Data Centre runtime images from source $DATA_CENTRE_RUNTIME_SHA (manifest digests verified)."

BASE_ENV="$BACKEND/deploy/self-hosted/.env"
BASE_COMPOSE="$BACKEND/deploy/self-hosted/docker-compose.yml"
normalize_env_file() {
  local env_file="$1" backup_file line_number
  # Existing VPS .env files may have been edited on Windows; CRLF turns the final
  # character of a sourced assignment into a shell command and aborts deployment.
  sed -i 's/\r$//' "$env_file"

  # A previous interrupted/manual Compose session can leave standalone progress
  # words (for example, "Pulling") in .env. Because this deployment sources the
  # file as Bash, those words become commands and abort the rollout. Preserve the
  # original before removing only known Compose progress tokens.
  backup_file="${env_file}.pre-compose-noise-repair"
  if grep -Eq '^(Pulling|Pulled|Creating|Created|Starting|Started|Recreating|Recreated|Stopping|Stopped|Removing|Removed|Downloading|Extracting|Waiting|Verifying Checksum|Download complete|Pull complete|Already exists)
if [[ ! -f "$BASE_ENV" ]]; then
  POSTGRES_PASSWORD="$(openssl rand -hex 32)"
  TESTAGRAM_APP_PASSWORD="$(openssl rand -hex 32)"
  MINIO_ROOT_PASSWORD="$(openssl rand -hex 32)"
  MINIO_MEDIA_SECRET_KEY="$(openssl rand -hex 32)"
  VPS_INTERNAL_TOKEN="$(openssl rand -hex 32)"
  VPS_NODE_BOOTSTRAP_TOKEN="$(openssl rand -hex 32)"
  ALGORITHM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
  FEDERATION_INGRESS_TOKEN="$(openssl rand -hex 32)"
  FEDERATION_INTERNAL_TOKEN="$FEDERATION_INGRESS_TOKEN"
  FEDERATION_BACKEND_INTERNAL_TOKEN="${FEDERATION_BACKEND_INTERNAL_TOKEN:-$(openssl rand -hex 32)}"
  ADMIN_SESSION_KEY="$(openssl rand -hex 32)"
  GRAFANA_ADMIN_PASSWORD="$(openssl rand -hex 24)"
  cat > "$BASE_ENV" <<EOF
POSTGRES_DB=testagram
POSTGRES_USER=testagram
POSTGRES_PASSWORD=$POSTGRES_PASSWORD
TESTAGRAM_APP_PASSWORD=$TESTAGRAM_APP_PASSWORD
DB_MAX_CONNS=20
VPS_INTERNAL_TOKEN=$VPS_INTERNAL_TOKEN
VPS_NODE_BOOTSTRAP_TOKEN=$VPS_NODE_BOOTSTRAP_TOKEN
VPS_ALLOWED_WORKLOAD_IMAGES=
TESTAGRAM_BASE_DOMAIN=
TESTAGRAM_DOMAIN=
TESTAGRAM_PUBLIC_ORIGIN_IP=
TESTAGRAM_DOMAIN_TARGETS=
MINIO_ROOT_USER=testagram-admin
MINIO_ROOT_PASSWORD=$MINIO_ROOT_PASSWORD
MINIO_BUCKET=testagram-private-media
PUBLIC_MEDIA_BUCKET=testagram-public-media
MINIO_MEDIA_ACCESS_KEY=testagram-media-api
MINIO_MEDIA_SECRET_KEY=$MINIO_MEDIA_SECRET_KEY
VIRTUAL_STORAGE_ENABLED=true
MEDIA_REPLICATION_ENABLED=false
TESTAGRAM_TERMS_VERSION=${TESTAGRAM_TERMS_VERSION:-2026-11-28}
TESTAGRAM_PRIVACY_VERSION=${TESTAGRAM_PRIVACY_VERSION:-2026-11-28}
CLOUDFLARE_R2_ENDPOINT=
CLOUDFLARE_R2_REGION=auto
CLOUDFLARE_R2_BUCKET=
CLOUDFLARE_R2_PRIVATE_BUCKET=
CLOUDFLARE_R2_PUBLIC_BUCKET=
CLOUDFLARE_R2_ACCESS_KEY_ID=
CLOUDFLARE_R2_SECRET_ACCESS_KEY=
B2_S3_ENDPOINT=
B2_S3_REGION=
B2_S3_BUCKET=
B2_S3_PRIVATE_BUCKET=
B2_S3_PUBLIC_BUCKET=
B2_S3_ACCESS_KEY_ID=
B2_S3_SECRET_ACCESS_KEY=
TESTAGRAM_AUTH_JWT_SECRET=${TESTAGRAM_AUTH_JWT_SECRET:-}
AUTH_PUBLIC_BASE_URL=$AUTH_PUBLIC_BASE_URL
TESTAGRAM_MAIL_ENCRYPTION_KEY=
ALGORITHM_URL=http://algorithm:8092
ALGORITHM_INTERNAL_TOKEN=$ALGORITHM_INTERNAL_TOKEN
FEDERATION_INTERNAL_URL=http://federation:8081
FEDERATION_INGRESS_TOKEN=$FEDERATION_INGRESS_TOKEN
FEDERATION_INTERNAL_TOKEN=$FEDERATION_INTERNAL_TOKEN
FEDERATION_BACKEND_INTERNAL_TOKEN=$FEDERATION_BACKEND_INTERNAL_TOKEN
MEDIA_S3_ENDPOINT=
MEDIA_S3_SIGNING_HOST=
MEDIA_S3_ACCESS_KEY=
MEDIA_S3_SECRET_KEY=
MEDIA_S3_REGION=us-east-1
MEDIA_PRIVATE_BUCKET=testagram-private-media
MEDIA_PUBLIC_BUCKET=testagram-public-media
MINIO_PUBLIC_ENDPOINT=http://object-storage:9000
MEDIA_PUBLIC_BASE_URL=https://media.testagram.site/testagram-public-media
MINIO_REGION=us-east-1
ALLOWED_ORIGINS=https://testagram.site,https://www.testagram.site
API_DOMAIN=api.testagram.site
MEDIA_DOMAIN=media.testagram.site
ACME_EMAIL=ops@testagram.site
ADMIN_DOMAIN=ops.testagram.site
ADMIN_PUBLIC_URL=https://ops.testagram.site
ADMIN_SESSION_KEY=$ADMIN_SESSION_KEY
ADMIN_COOKIE_SECURE=true
GRAFANA_URL=http://127.0.0.1:3000
GRAFANA_ADMIN_USER=testagram-ops
GRAFANA_ADMIN_PASSWORD=$GRAFANA_ADMIN_PASSWORD
ALERTMANAGER_WEBHOOK_URL=
MEDIA_USER_QUOTA_BYTES=2147483648
MEDIA_MODERATION_TOKEN=
EOF
  chmod 600 "$BASE_ENV"
fi
normalize_env_file "$BASE_ENV"
chmod 600 "$BASE_ENV"

# Keep the two Federation directions independently keyed, including on existing VPS installs.
read_env_value() { sed -n "s/^$1=//p" "$BASE_ENV" | tail -n 1; }
# Escape provider-secret metacharacters before using sed to update .env values.
write_env_value() {
  local key="$1" value="$2" escaped_value
  # GitHub Actions variables/secrets can contain CRLF copied from terminals.
  # A literal carriage return in .env breaks shell parsing and aborts deployment.
  # .env values are single-line by contract, so strip both line-ending bytes
  # before escaping and writing them; never let a value inject another setting.
  # Treat deployment values as single-line shell/.env data. GitHub Actions
  # secrets and variables are occasionally pasted with surrounding whitespace;
  # retaining it creates invalid assignments when this file is sourced (for
  # example, TESTAGRAM_WEBAUTHN_RPID= ops.testagram.site executes the hostname).
  # Trim only the edges; preserve internal characters and never log the value.
  value="$(printf '%s' "$value" | tr -d '\r\n' | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')"
  escaped_value="$(printf '%s' "$value" | sed 's/[\\&|]/\\&/g')"
  if grep -q "^${key}=" "$BASE_ENV"; then
    sed -i "s|^${key}=.*|${key}=${escaped_value}|" "$BASE_ENV"
  else
    printf '%s=%s\n' "$key" "$value" >> "$BASE_ENV"
  fi
}
# Generate Testagram-owned DKIM material on the VPS. The private key never
# enters GitHub Actions, the .env file, or a third-party mail provider.
MAIL_KEY_DIR="$ROOT/mail-keys"
sudo mkdir -p "$MAIL_KEY_DIR"
sudo chmod 700 "$MAIL_KEY_DIR"
if ! sudo test -s "$MAIL_KEY_DIR/dkim-private.pem"; then
  sudo openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$MAIL_KEY_DIR/dkim-private.pem"
fi
# The Go image runs as uid/gid 100; grant only that runtime identity access.
sudo chown 100:100 "$MAIL_KEY_DIR" "$MAIL_KEY_DIR/dkim-private.pem"
sudo chmod 700 "$MAIL_KEY_DIR"
sudo chmod 600 "$MAIL_KEY_DIR/dkim-private.pem"
MAIL_TLS_DIR="$ROOT/mail-tls"
sudo mkdir -p "$MAIL_TLS_DIR"
sudo chown 100:100 "$MAIL_TLS_DIR"
sudo chmod 700 "$MAIL_TLS_DIR"
if sudo test -s "$MAIL_TLS_DIR/fullchain.pem" && sudo test -s "$MAIL_TLS_DIR/privkey.pem"; then
  sudo chown 100:100 "$MAIL_TLS_DIR/fullchain.pem" "$MAIL_TLS_DIR/privkey.pem"
  sudo chmod 600 "$MAIL_TLS_DIR/fullchain.pem" "$MAIL_TLS_DIR/privkey.pem"
  write_env_value TESTAGRAM_MAIL_TLS_CERT_FILE "/run/testagram-mail-tls/fullchain.pem"
  write_env_value TESTAGRAM_MAIL_TLS_KEY_FILE "/run/testagram-mail-tls/privkey.pem"
else
  write_env_value TESTAGRAM_MAIL_TLS_CERT_FILE ""
  write_env_value TESTAGRAM_MAIL_TLS_KEY_FILE ""
  echo "Inbound SMTP STARTTLS is disabled until a valid mail.testagram.site certificate is installed in $MAIL_TLS_DIR."
fi
write_env_value TESTAGRAM_DKIM_PRIVATE_KEY_FILE "/run/testagram-mail/dkim-private.pem"
write_env_value TESTAGRAM_DKIM_SELECTOR "tg2026"
write_env_value TESTAGRAM_MAIL_BOUNCE_LISTEN_ADDR ""
DKIM_PUBLIC_KEY="$(sudo openssl pkey -in "$MAIL_KEY_DIR/dkim-private.pem" -pubout -outform DER | base64 -w0)"
MAIL_DNS_READY=false
if [[ "$MAIL_EGRESS_READY" == "true" ]]; then
  if TESTAGRAM_MAIL_EGRESS_IPV4="$TESTAGRAM_MAIL_EGRESS_IPV4" DKIM_PUBLIC_KEY="$DKIM_PUBLIC_KEY" CLOUDFLARE_API_TOKEN="$CLOUDFLARE_API_TOKEN" bash "$BACKEND/scripts/reconcile-instabox-native-mail-dns.sh"; then
    MAIL_DNS_READY=true
    echo "Native mail DNS identity reconciled against the verified InstaBox egress address."
  else
    echo "::warning::Native mail DNS reconciliation failed. Core deployment continues with native mail disabled."
  fi
else
  echo "Skipping native mail DNS changes because public SMTP egress identity has not been accepted."
fi
# The edge proxy token must match the Cloudflare API Worker credential. Never
# generate a replacement here: a mismatch would make the canonical API route fail closed.
write_env_value EDGE_PROXY_SHARED_TOKEN "$EDGE_PROXY_SHARED_TOKEN"
write_env_value TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN"
if [[ -n "$DEPLOY_WEB_IMAGE" ]]; then write_env_value TESTAGRAM_WEB_IMAGE "$DEPLOY_WEB_IMAGE"; fi
# Preserve Data Centre-only provider inputs before the Backend .env is scrubbed.
DC_B2_S3_ENDPOINT="${B2_S3_ENDPOINT:-}"
DC_B2_S3_REGION="${B2_S3_REGION:-}"
DC_B2_S3_BUCKET="${B2_S3_BUCKET:-}"
DC_B2_S3_ACCESS_KEY_ID="${B2_S3_ACCESS_KEY_ID:-}"
DC_B2_S3_SECRET_ACCESS_KEY="${B2_S3_SECRET_ACCESS_KEY:-}"
DC_B2_S3_ACCESS_KEY_ID="$(printf '%s' "$DC_B2_S3_ACCESS_KEY_ID" | tr -d '\r\n[:space:]')"
DC_B2_S3_SECRET_ACCESS_KEY="$(printf '%s' "$DC_B2_S3_SECRET_ACCESS_KEY" | tr -d '\r\n[:space:]')"
DC_R2_ENDPOINT="${CLOUDFLARE_R2_ENDPOINT:-}"
DC_R2_REGION="${CLOUDFLARE_R2_REGION:-auto}"
DC_R2_BUCKET="${CLOUDFLARE_R2_BUCKET:-}"
DC_R2_ACCESS_KEY_ID="${CLOUDFLARE_R2_ACCESS_KEY_ID:-}"
DC_R2_SECRET_ACCESS_KEY="${CLOUDFLARE_R2_SECRET_ACCESS_KEY:-}"
DC_R2_METADATA_BUCKET="${CLOUDFLARE_R2_METADATA_BUCKET:-}"
DC_MEDIA_PROFILE_ENABLED="${DATA_CENTRE_MEDIA_ENABLED:-false}"
DC_FRESH_MEDIA_ENABLED="${FRESH_MEDIA_ENABLED:-false}"
ensure_random_secret() {
  local key="$1" value
  value="$(read_env_value "$key")"
  if [[ "$value" == REPLACE_WITH_* || ! "$value" =~ ^[A-Za-z0-9_-]{32,}$ ]]; then
    value="$(openssl rand -hex 32)"
    write_env_value "$key" "$value"
  fi
  printf -v "$key" '%s' "$value"
}
ensure_random_secret FEDERATION_INGRESS_TOKEN
# Native mail secrets are generated and persisted on InstaBox; no SMTP-provider credentials are used.
# The existing encryption key protects queued payloads and is HKDF-separated for inbound bounce HMAC; VERP signs bounce tokens.
# Keep VERP stable until every outstanding return-path token has expired.
ensure_hex_secret() {
  local key="$1" value
  value="$(read_env_value "$key")"
  if [[ ! "$value" =~ ^[A-Fa-f0-9]{64}$ ]]; then
    value="$(openssl rand -hex 32)"
    write_env_value "$key" "$value"
  fi
  printf -v "$key" '%s' "$value"
}
ensure_hex_secret TESTAGRAM_MAIL_ENCRYPTION_KEY
ensure_hex_secret TESTAGRAM_MAIL_VERP_KEY
TESTAGRAM_MAIL_BOUNCE_INGRESS_KEY="$(python3 - "$TESTAGRAM_MAIL_ENCRYPTION_KEY" <<'PY'
import hashlib, hmac, sys
master = bytes.fromhex(sys.argv[1])
salt = b"Testagram native mail key separation v1"
info = b"bounce-ingress-hmac-sha256"
prk = hmac.new(salt, master, hashlib.sha256).digest()
okm = hmac.new(prk, info + b"\x01", hashlib.sha256).digest()
print(okm.hex())
PY
)"
# Purge obsolete external mail-provider credentials from older VPS .env files.
sed -i '/^MAILJET_/d; /^AUTH_FROM_EMAIL=/d; /^TESTAGRAM_MAIL_FROM=/d' "$BASE_ENV"
# Identity-application evidence is owned by the private Data Centre media service.
# Backend-local object storage is not an evidence fallback. This restriction
# applies only to evidence-based identity applications; it does not gate the
# independent native /api/auth/signup + email verification account flow.
write_env_value AUTH_PUBLIC_BASE_URL "$AUTH_PUBLIC_BASE_URL"
for key in TESTAGRAM_AUTH_JWT_SECRET TESTAGRAM_WEBAUTHN_READINESS_TOKEN TESTAGRAM_WEBAUTHN_RPID TESTAGRAM_WEBAUTHN_ORIGINS; do
  value="${!key:-}"
  if [[ -n "$value" ]]; then write_env_value "$key" "$value"; fi
done
# Remove obsolete Cloudflare Email Sending credentials from the VPS environment.
write_env_value CLOUDFLARE_EMAIL_ACCOUNT_ID ""
write_env_value CLOUDFLARE_EMAIL_API_TOKEN ""
write_env_value VIRTUAL_STORAGE_ENABLED true
# Remove the retired R2 identity bucket setting from older VPS environments.
write_env_value CLOUDFLARE_R2_IDENTITY_EVIDENCE_PRIVATE_BUCKET ""
write_env_value IDENTITY_EVIDENCE_PRIVATE_BUCKET ""
write_env_value B2_S3_IDENTITY_EVIDENCE_PRIVATE_BUCKET ""
write_env_value CLOUDFLARE_R2_METADATA_BUCKET "$DC_R2_METADATA_BUCKET"
write_env_value TESTAGRAM_TERMS_VERSION "$TESTAGRAM_TERMS_VERSION"
write_env_value TESTAGRAM_PRIVACY_VERSION "$TESTAGRAM_PRIVACY_VERSION"
write_env_value TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED "$TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED"
write_env_value TESTAGRAM_STAFF_WEBAUTHN_ENROLLMENT_ENABLED "$TESTAGRAM_STAFF_WEBAUTHN_ENROLLMENT_ENABLED"
if [[ -z "$(read_env_value MEDIA_REPLICATION_ENABLED)" ]]; then write_env_value MEDIA_REPLICATION_ENABLED false; fi
# The Backend three-provider replicator has its own explicit activation
# switch; credentials are copied only when that switch is true.
write_env_value MEDIA_REPLICATION_ENABLED "$MEDIA_REPLICATION_ENABLED"
if [[ "$(read_env_value MEDIA_REPLICATION_ENABLED)" == "true" ]]; then
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_PRIVATE_BUCKET B2_S3_PUBLIC_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_PRIVATE_BUCKET CLOUDFLARE_R2_PUBLIC_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY; do
    value="${!key:-}"
    if [[ -n "$value" ]]; then write_env_value "$key" "$value"; fi
  done
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_PRIVATE_BUCKET B2_S3_PUBLIC_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_PRIVATE_BUCKET CLOUDFLARE_R2_PUBLIC_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY; do
    if [[ -z "$(read_env_value "$key")" ]]; then
      echo "::error::MEDIA_REPLICATION_ENABLED=true requires complete B2/R2 settings; missing $key (value redacted)."
      exit 1
    fi
  done
  [[ "$(read_env_value B2_S3_ENDPOINT)" == https://* && "$(read_env_value CLOUDFLARE_R2_ENDPOINT)" == https://* ]] || {
    echo "::error::B2 and R2 replication endpoints must use HTTPS."
    exit 1
  }
  [[ "$(read_env_value B2_S3_PRIVATE_BUCKET)" != "$(read_env_value B2_S3_PUBLIC_BUCKET)" ]] || {
    echo "::error::B2 private and public buckets must be distinct."
    exit 1
  }
  [[ "$(read_env_value CLOUDFLARE_R2_PRIVATE_BUCKET)" != "$(read_env_value CLOUDFLARE_R2_PUBLIC_BUCKET)" ]] || {
    echo "::error::R2 private and public buckets must be distinct."
    exit 1
  }
else
  # Do not leave old provider credentials mounted in the Backend
  # container after replication is disabled.
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_PRIVATE_BUCKET B2_S3_PUBLIC_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_PRIVATE_BUCKET CLOUDFLARE_R2_PUBLIC_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY; do
    write_env_value "$key" ""
  done
fi
ensure_random_secret CDN_ORIGIN_AUTH_TOKEN
ensure_random_secret CDN_MEDIA_ASSERTION_SECRET
ensure_random_secret CDN_PURGE_TOKEN
MINIO_METADATA_ACCESS_KEY="$(read_env_value MINIO_METADATA_ACCESS_KEY)"
if [[ ! "$MINIO_METADATA_ACCESS_KEY" =~ ^[A-Za-z0-9_-]{3,20}$ ]]; then
  MINIO_METADATA_ACCESS_KEY=testagram-metadata
  write_env_value MINIO_METADATA_ACCESS_KEY "$MINIO_METADATA_ACCESS_KEY"
fi
ensure_random_secret MINIO_METADATA_SECRET_KEY
MINIO_METADATA_BUCKET="$(read_env_value MINIO_METADATA_BUCKET)"
if [[ -z "$MINIO_METADATA_BUCKET" ]]; then
  MINIO_METADATA_BUCKET=testagram-media-metadata
  write_env_value MINIO_METADATA_BUCKET "$MINIO_METADATA_BUCKET"
fi
if [[ -n "$DC_R2_BUCKET" && "$DC_R2_METADATA_BUCKET" == "$DC_R2_BUCKET" ]]; then
  echo "::error::R2 media and metadata buckets must be distinct."
  exit 1
fi
if [[ "$CDN_ORIGIN_AUTH_TOKEN" == "$CDN_MEDIA_ASSERTION_SECRET" || "$CDN_ORIGIN_AUTH_TOKEN" == "$CDN_PURGE_TOKEN" || "$CDN_MEDIA_ASSERTION_SECRET" == "$CDN_PURGE_TOKEN" ]]; then echo "CDN origin, viewer-assertion and purge credentials must be distinct" >&2; exit 1; fi
# The repository secret is the source of truth for standard Backend -> Federation reads.
if [[ -n "${FEDERATION_BACKEND_INTERNAL_TOKEN:-}" ]]; then
  write_env_value FEDERATION_BACKEND_INTERNAL_TOKEN "$FEDERATION_BACKEND_INTERNAL_TOKEN"
fi
ensure_random_secret FEDERATION_BACKEND_INTERNAL_TOKEN
if [[ "$FEDERATION_INGRESS_TOKEN" == "$FEDERATION_BACKEND_INTERNAL_TOKEN" ]]; then
  echo "::error::FEDERATION_BACKEND_INTERNAL_TOKEN must be distinct from FEDERATION_INGRESS_TOKEN."
  exit 1
fi
FEDERATION_INTERNAL_TOKEN="$FEDERATION_INGRESS_TOKEN"
write_env_value FEDERATION_INTERNAL_TOKEN "$FEDERATION_INTERNAL_TOKEN"
TESTAGRAM_CDN_IMAGE="$(resolve_cdn_image ghcr.io/trendyzima/testagram-edge)"
write_env_value TESTAGRAM_CDN_IMAGE "$TESTAGRAM_CDN_IMAGE"
# Preserve the exact immutable image selected by the protected deployment
# workflow. For a recovery run without an override, retain only the previously
# pinned digest from .env; never replace it with a baked-in historical image.
TESTAGRAM_WEB_IMAGE="${DEPLOY_WEB_IMAGE:-}"
if [[ ! "$TESTAGRAM_WEB_IMAGE" =~ ^ghcr\.io/trendyzima/testagram-web@sha256:[a-f0-9]{64}$ ]]; then
  echo "::error::Flutter web release must be supplied as an immutable GHCR digest."
  exit 1
fi
write_env_value TESTAGRAM_WEB_IMAGE "$TESTAGRAM_WEB_IMAGE"
if [[ -z "$(read_env_value CDN_MEDIA_BASE_URL)" ]]; then write_env_value CDN_MEDIA_BASE_URL "https://media.testagram.site"; fi
CDN_MEDIA_BASE_URL="$(read_env_value CDN_MEDIA_BASE_URL)"
if [[ "$CDN_MEDIA_BASE_URL" != https://* ]]; then
  echo "::error::CDN_MEDIA_BASE_URL must be HTTPS; refusing an insecure public media origin."
  exit 1
fi
sed -i '/^TESTAGRAM_AUTH_PROVIDER=/d' "$BASE_ENV"
TESTAGRAM_APP_PASSWORD="$(read_env_value TESTAGRAM_APP_PASSWORD)"
if [[ ! "$TESTAGRAM_APP_PASSWORD" =~ ^[A-Fa-f0-9]{64}$ ]]; then
  TESTAGRAM_APP_PASSWORD="$(openssl rand -hex 32)"
  write_env_value TESTAGRAM_APP_PASSWORD "$TESTAGRAM_APP_PASSWORD"
fi
set -a
# shellcheck disable=SC1090
source "$BASE_ENV"
set +a
# Restore the Data Centre-only provider inputs in memory after reading Backend .env.
B2_S3_ENDPOINT="$DC_B2_S3_ENDPOINT"; B2_S3_REGION="$DC_B2_S3_REGION"; B2_S3_BUCKET="$DC_B2_S3_BUCKET"
B2_S3_ACCESS_KEY_ID="$DC_B2_S3_ACCESS_KEY_ID"; B2_S3_SECRET_ACCESS_KEY="$DC_B2_S3_SECRET_ACCESS_KEY"
CLOUDFLARE_R2_ENDPOINT="$DC_R2_ENDPOINT"; CLOUDFLARE_R2_REGION="$DC_R2_REGION"; CLOUDFLARE_R2_BUCKET="$DC_R2_BUCKET"
CLOUDFLARE_R2_ACCESS_KEY_ID="$DC_R2_ACCESS_KEY_ID"; CLOUDFLARE_R2_SECRET_ACCESS_KEY="$DC_R2_SECRET_ACCESS_KEY"; CLOUDFLARE_R2_METADATA_BUCKET="$DC_R2_METADATA_BUCKET"
DATA_CENTRE_MEDIA_ENABLED="$DC_MEDIA_PROFILE_ENABLED"; FRESH_MEDIA_ENABLED="$DC_FRESH_MEDIA_ENABLED"
export -n B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY CLOUDFLARE_R2_METADATA_BUCKET MINIO_METADATA_ACCESS_KEY MINIO_METADATA_SECRET_KEY

# Staff identity review and account authentication are Testagram-native. No external identity-provider credentials are required.
# No third-party AI vendor is part of Testagram deployment. The Backend
# retains its own fail-closed publishing behavior when moderation is unavailable.
echo "No external AI moderation provider is configured; protected publishing remains fail-closed."

# Pull the Flutter web release and immediately pin its resolved registry digest.
# The GHCR package must be public or the host must have a read-only registry login.
web_image_ref="$(read_env_value TESTAGRAM_WEB_IMAGE)"
if [[ -z "$web_image_ref" ]]; then
  echo "::error::TESTAGRAM_WEB_IMAGE is missing from the protected deployment environment."
  exit 1
fi
sudo docker pull --platform linux/amd64 "$web_image_ref"
web_image_digest="$(sudo docker image inspect --format='{{index .RepoDigests 0}}' "$web_image_ref")"
if [[ "$web_image_digest" != "$web_image_ref" || ! "$web_image_digest" =~ ^ghcr\.io/trendyzima/testagram-web@sha256:[a-f0-9]{64}$ ]]; then
  echo "::error::Flutter web image did not resolve to the exact reviewed immutable GHCR digest."
  exit 1
fi
write_env_value TESTAGRAM_WEB_IMAGE "$web_image_digest"
TESTAGRAM_WEB_IMAGE="$web_image_digest"
export TESTAGRAM_WEB_IMAGE
# Fail closed: the API may start before the Cloudflare bounce Worker is ready,
# but the outbox sender must remain paused until the inbound route is verified.
write_env_value TESTAGRAM_MAIL_DELIVERY_ENABLED false
TESTAGRAM_MAIL_DELIVERY_ENABLED=false
export TESTAGRAM_MAIL_DELIVERY_ENABLED

echo "Starting PostgreSQL, MinIO, Flutter web and the native Go API with outbound mail paused..."
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" config -q
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" run --rm --no-deps caddy caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile
host_arch="$(uname -m)"; case "$host_arch" in x86_64|amd64) ;; *) echo "InstaBox host architecture $host_arch is not supported by the pinned linux/amd64 CDN image" >&2; exit 1 ;; esac; sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d postgres
# A successful "docker compose up -d" only means the container was started;
# PostgreSQL may still be initializing or replaying WAL. Do not invoke the
# migration preflight until the database is accepting authenticated queries.
postgres_ready=false
for attempt in $(seq 1 60); do
  if sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T postgres \
    sh -ec 'pg_isready -U "$POSTGRES_USER" -d "$POSTGRES_DB"' >/dev/null 2>&1; then
    postgres_ready=true
    break
  fi
  sleep 2
done
if [[ "$postgres_ready" != "true" ]]; then
  echo "::error::PostgreSQL did not become ready within 120 seconds; migrations and application rollout are blocked."
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps postgres
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=120 postgres
  exit 1
fi
echo "PostgreSQL is accepting authenticated connections; checking the least-privilege Backend runtime role."
runtime_role_ready="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T postgres psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atqc "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app' AND rolcanlogin AND NOT rolsuper AND NOT rolbypassrls AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolinherit) AND NOT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind IN ('r','p') AND c.relrowsecurity AND n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg_toast%' AND n.nspname NOT LIKE 'pg_temp_%' AND NOT EXISTS (SELECT 1 FROM pg_policies p WHERE p.schemaname=n.nspname AND p.tablename=c.relname AND p.roles @> ARRAY['testagram_app']::name[]))")"
if [[ "$runtime_role_ready" != "t" ]]; then
  echo "::error::The existing PostgreSQL volume is missing the verified testagram_app runtime role or one or more Backend RLS policies. Run deploy/self-hosted/apply-runtime-migrations.sh with its backup and explicit confirmation before restarting services."
  exit 1
fi
app_login_ready="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T postgres env PGPASSWORD="$TESTAGRAM_APP_PASSWORD" psql -h 127.0.0.1 -U testagram_app -d "$POSTGRES_DB" -Atqc "SELECT 1")"
if [[ "$app_login_ready" != "1" ]]; then
  echo "::error::testagram_app cannot authenticate with TESTAGRAM_APP_PASSWORD. Run the backup-first runtime migration to synchronize the role secret before deployment."
  exit 1
fi
echo "Least-privilege testagram_app login and RLS policy coverage verified."
# Existing PostgreSQL volumes do not replay initdb mounts. The shared
# preflight skips a complete schema, otherwise it fails closed unless the
# workflow carries explicit approval. The helper takes and fully restore-tests
# a backup before applying any additive identity migrations.
sudo env \
  CONFIRM_NATIVE_IDENTITY_MIGRATIONS="${CONFIRM_NATIVE_IDENTITY_MIGRATIONS:-}" \
  COMPOSE_FILE="$BASE_COMPOSE" ENV_FILE="$BASE_ENV" BACKUP_DIR="$ROOT/backups" \
  bash "$BACKEND/deploy/self-hosted/apply-native-identity-migrations.sh"
# Rich profile columns are additive and independently gated. Existing PostgreSQL
# volumes do not replay initdb mounts, so apply only after a verified backup.
sudo env \
  CONFIRM_RICH_PROFILE_MIGRATION="${CONFIRM_RICH_PROFILE_MIGRATION:-}" \
  COMPOSE_FILE="$BASE_COMPOSE" ENV_FILE="$BASE_ENV" BACKUP_DIR="$ROOT/backups" \
  bash "$BACKEND/deploy/self-hosted/apply-rich-profile-migration.sh"
# Build the Backend once, capture its immutable local image ID, and deploy that exact image.
sudo env TESTAGRAM_BUILD_REVISION="$TESTAGRAM_BUILD_REVISION" docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" build api admin-console
api_image_ref="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" config --format json | jq -r '.services.api.image // empty')"
if [[ -z "$api_image_ref" ]]; then
  echo "::error::Backend Compose service has no explicit image reference; refusing an unverifiable deployment."
  exit 1
fi
api_expected_image_id="$(sudo docker image inspect --format '{{.Id}}' "$api_image_ref" 2>/dev/null || true)"
if [[ ! "$api_expected_image_id" =~ ^sha256:[a-f0-9]{64}$ ]]; then
  echo "::error::Backend build did not produce a verifiable immutable image ID for $api_image_ref."
  exit 1
fi
api_image_revision="$(sudo docker image inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$api_image_ref")"
if [[ "$api_image_revision" != "$TESTAGRAM_BACKEND_REVISION" ]]; then
  echo "::error::Backend image label revision $api_image_revision does not match source $TESTAGRAM_BACKEND_REVISION."
  exit 1
fi
echo "Built Backend image $api_image_ref with immutable ID $api_expected_image_id and source revision $api_image_revision."
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d --force-recreate object-storage object-init api admin-console flutter-web caddy
api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
if [[ -z "$api_container" ]]; then
  echo "::error::Backend API container was not created after deployment."
  exit 1
fi
api_actual_image_id="$(sudo docker inspect --format '{{.Image}}' "$api_container")"
if [[ "$api_actual_image_id" != "$api_expected_image_id" ]]; then
  echo "::error::Running Backend container does not match the image built for this release."
  echo "Expected image ID: $api_expected_image_id"
  echo "Running image ID: $api_actual_image_id"
  exit 1
fi
echo "Verified running Backend immutable image ID: $api_actual_image_id."

# Verify the application binary itself reports the exact source revision that
# this deployment checked out and supplied as a Docker build argument.
api_probe_dir="$(mktemp -d)"
if ! curl --silent --show-error --fail --connect-timeout 5 --max-time 15 \
  -D "$api_probe_dir/headers" -o "$api_probe_dir/body" \
  http://127.0.0.1:8080/healthz; then
  echo "::error::The deployed Backend revision endpoint is not reachable."
  rm -rf "$api_probe_dir"
  exit 1
fi
if ! jq -e --arg revision "$TESTAGRAM_BACKEND_REVISION" \
  '.ok == true and .service == "testagram-api" and .revision == $revision' \
  "$api_probe_dir/body" >/dev/null || \
  ! grep -Eiq "^x-testagram-revision:[[:space:]]*$TESTAGRAM_BACKEND_REVISION[[:space:]]*$" "$api_probe_dir/headers"; then
  echo "::error::Running Backend binary revision does not match the checked-out release source."
  cat "$api_probe_dir/body"
  rm -rf "$api_probe_dir"
  exit 1
fi
rm -rf "$api_probe_dir"
echo "Backend release provenance: revision=$TESTAGRAM_BACKEND_REVISION image_id=$api_actual_image_id"

echo "Verifying the self-hosted Flutter web origin..."
web_ready=false
for attempt in $(seq 1 24); do
  if sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T flutter-web wget -q -O - http://127.0.0.1:8080/healthz | grep -Fq '"service":"testagram-web"'; then
    web_ready=true
    break
  fi
  sleep 5
done
if [[ "$web_ready" != "true" ]]; then
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=100 flutter-web caddy
  exit 1
fi
web_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q flutter-web)"
web_actual_ref="$(sudo docker inspect --format '{{.Config.Image}}' "$web_container")"
web_actual_image_id="$(sudo docker inspect --format '{{.Image}}' "$web_container")"
web_actual_digests="$(sudo docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$web_actual_image_id")"
if [[ "$web_actual_ref" != "$TESTAGRAM_WEB_IMAGE" ]] || ! grep -Fqx -- "$TESTAGRAM_WEB_IMAGE" <<<"$web_actual_digests"; then
  echo "::error::Flutter web container is not running the exact reviewed image digest."
  echo "Configured reference: $web_actual_ref"
  echo "Expected digest reference: $TESTAGRAM_WEB_IMAGE"
  exit 1
fi
echo "Verified Flutter web immutable image digest: ${TESTAGRAM_WEB_IMAGE##*@}"

echo "Pulling the immutable Go CDN image and starting the private Backend-origin edge..."
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" pull media-cache
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d --force-recreate media-cache
cdn_ready=false
for attempt in $(seq 1 36); do
  if sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T media-cache /app/healthcheck; then
    cdn_ready=true
    break
  fi
  sleep 5
done
if [[ "$cdn_ready" != "true" ]]; then
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=100 media-cache api
  exit 1
fi

echo "Waiting for Backend readiness..."
backend_ready=false
for attempt in $(seq 1 60); do
  if sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T api wget -q -O /dev/null http://127.0.0.1:8082/readyz; then
    backend_ready=true
    break
  fi
  sleep 5
done
if [[ "$backend_ready" != "true" ]]; then
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=100 postgres api object-storage object-init
  exit 1
fi

api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
api_actual_image_id="$(sudo docker inspect --format '{{.Image}}' "$api_container")"
if [[ "$api_actual_image_id" != "$api_expected_image_id" ]]; then
  echo "::error::Backend container is not running the exact image built for this deployment."
  echo "Expected Backend image ID: $api_expected_image_id"
  echo "Running Backend image ID: $api_actual_image_id"
  exit 1
fi
echo "Verified Backend running immutable image ID: $api_actual_image_id"

if ! curl -fsS http://127.0.0.1:9000/minio/health/live >/dev/null; then
  echo "MinIO is healthy inside Docker but its host loopback port is not reachable" >&2
  sudo docker ps -a
  exit 1
fi
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" run --rm --no-deps object-init

echo "Preparing the Data Centre overlay and shared PostgreSQL migrations..."
DC_ENV="$DATACENTRE/backend/.env"
mkdir -p "$DATACENTRE/backend"
FEDERATION_DATABASE_URL=""
# Pin the exact immutable GHCR manifest digests produced by the latest
# successful main-branch image workflows in their owning repositories.
TESTAGRAM_ALGORITHM_IMAGE="ghcr.io/trendyzima/testagram-feed@sha256:6db5714bf3c10d6fe5507904ad48cb52e25ddf8739f7e1bc243a01fac2bd0ed8"
# Federation NodeInfo 2.1 release built from reviewed source 78e83a411afc8b9f46c687875b3cfd6db6d071b6.
TESTAGRAM_FEDERATION_IMAGE="ghcr.io/trendyzima/testagram-federation@sha256:c3e4b34d1d1e5c77fcf9fae34a7eb5cfcc8f52b56325f05d14a9b45fc4799e38"
if [[ ! -f "$DC_ENV" ]]; then
  cat > "$DC_ENV" <<EOF
DATABASE_URL=postgresql://testagram_app:$TESTAGRAM_APP_PASSWORD@postgres:5432/testagram?sslmode=disable
DATABASE_ADMIN_URL=postgresql://testagram:$POSTGRES_PASSWORD@postgres:5432/testagram?sslmode=disable
TESTAGRAM_NETWORK=testagram-platform
TESTAGRAM_EGRESS_NETWORK=testagram-egress
TESTAGRAM_VIDEO_NETWORK=$TESTAGRAM_VIDEO_NETWORK
TESTAGRAM_ALGORITHM_IMAGE=$TESTAGRAM_ALGORITHM_IMAGE
TESTAGRAM_FEDERATION_IMAGE=$TESTAGRAM_FEDERATION_IMAGE
TESTAGRAM_MEDIA_IMAGE=$TESTAGRAM_MEDIA_IMAGE
TESTAGRAM_VIDEO_IMAGE=$TESTAGRAM_VIDEO_IMAGE
TESTAGRAM_VIDEO_WORKER_IMAGE=$TESTAGRAM_VIDEO_WORKER_IMAGE
ALGORITHM_INTERNAL_TOKEN=$ALGORITHM_INTERNAL_TOKEN
FEDERATION_INTERNAL_TOKEN=$FEDERATION_INTERNAL_TOKEN
FEDERATION_INGRESS_TOKEN=$FEDERATION_INGRESS_TOKEN
FEDERATION_BACKEND_INTERNAL_TOKEN=$FEDERATION_BACKEND_INTERNAL_TOKEN
FEDERATION_DATABASE_NAME=testagram_federation
FEDERATION_DATABASE_URL=$FEDERATION_DATABASE_URL
FEDERATION_INBOX_ACCEPT_ENABLED=false
FEDERATION_PUBLIC_BASE_URL=https://testagram.site
FEDERATION_INSTANCE_DOMAIN=testagram.site
FEDERATION_SERVICE_ACTOR_USERNAME=testagram
FEDERATION_DELIVERY_WORKER_ENABLED=false
FEDERATION_INBOX_WORKER_ENABLED=false
VIDEO_SIGNING_SECRET=$(openssl rand -hex 32)
VIDEO_ACCOUNT_QUOTA_BYTES=21474836480
VIDEO_MIN_FREE_BYTES=2147483648
NOTIFICATION_INTERNAL_TOKEN=$(openssl rand -hex 32)
PLATFORM_INTERNAL_TOKEN=$(openssl rand -hex 32)
TESTAGRAM_STORAGE_ROOT=$ROOT/storage
EOF
  chmod 600 "$DC_ENV"
fi
# Sync both independently generated credentials to the Data Centre overlay even when its .env already exists.
write_dc_env_value() {
  local key="$1" value="$2" escaped_value
  escaped_value="$(printf '%s' "$value" | sed 's/[\\&|]/\\&/g')"
  if grep -q "^${key}=" "$DC_ENV"; then
    sed -i "s|^${key}=.*|${key}=${escaped_value}|" "$DC_ENV"
  else
    printf '%s=%s\n' "$key" "$value" >> "$DC_ENV"
  fi
}

write_dc_env_value TESTAGRAM_VIDEO_NETWORK "$TESTAGRAM_VIDEO_NETWORK"
write_dc_env_value TESTAGRAM_MEDIA_IMAGE "$TESTAGRAM_MEDIA_IMAGE"
write_dc_env_value TESTAGRAM_VIDEO_IMAGE "$TESTAGRAM_VIDEO_IMAGE"
write_dc_env_value TESTAGRAM_VIDEO_WORKER_IMAGE "$TESTAGRAM_VIDEO_WORKER_IMAGE"

read_dc_env_value() {
  sed -n "s/^$1=//p" "$DC_ENV" | tail -n 1
}
# Rotate once during this rollout so no previously pasted or otherwise
# untrusted value can become the platform credential. After the marker is
# committed, preserve the VPS-owned 256-bit value across normal deployments.
# Never print or send the secret to GitHub Actions.
PLATFORM_TOKEN_SYNC_MARKER="$ROOT/.platform-token-sync-v1"
if [[ ! -s "$PLATFORM_TOKEN_SYNC_MARKER" ]]; then
  PLATFORM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
else
  PLATFORM_INTERNAL_TOKEN="$(read_dc_env_value PLATFORM_INTERNAL_TOKEN)"
  if [[ ! "$PLATFORM_INTERNAL_TOKEN" =~ ^[A-Fa-f0-9]{64}$ ]]; then
    PLATFORM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
  fi
fi
write_dc_env_value PLATFORM_INTERNAL_TOKEN "$PLATFORM_INTERNAL_TOKEN"
write_env_value PLATFORM_INTERNAL_TOKEN "$PLATFORM_INTERNAL_TOKEN"
chmod 600 "$DC_ENV" "$BASE_ENV"
if [[ "$(read_dc_env_value PLATFORM_INTERNAL_TOKEN)" != "$(read_env_value PLATFORM_INTERNAL_TOKEN)" ]]; then
  echo "::error::Backend and Data Centre platform credentials did not synchronize."
  exit 1
fi
printf '%s\n' v1 > "$PLATFORM_TOKEN_SYNC_MARKER"
chmod 600 "$PLATFORM_TOKEN_SYNC_MARKER"
write_dc_env_value VPS_MINIO_ENDPOINT "http://object-storage:9000"
write_dc_env_value VPS_MINIO_REGION "us-east-1"
write_dc_env_value VPS_MINIO_METADATA_BUCKET "$MINIO_METADATA_BUCKET"
write_dc_env_value VPS_MINIO_METADATA_ACCESS_KEY_ID "$MINIO_METADATA_ACCESS_KEY"
write_dc_env_value VPS_MINIO_METADATA_SECRET_ACCESS_KEY "$MINIO_METADATA_SECRET_KEY"
write_dc_env_value CLOUDFLARE_R2_METADATA_BUCKET "$DC_R2_METADATA_BUCKET"
write_dc_env_value B2_S3_IDENTITY_EVIDENCE_PRIVATE_BUCKET ""
write_dc_env_value B2_S3_IDENTITY_EVIDENCE_ACCESS_KEY_ID ""
write_dc_env_value B2_S3_IDENTITY_EVIDENCE_SECRET_ACCESS_KEY ""
write_dc_env_value DATA_CENTRE_MEDIA_ENABLED "$DC_MEDIA_PROFILE_ENABLED"
write_dc_env_value FRESH_MEDIA_ENABLED "$DC_FRESH_MEDIA_ENABLED"
# Federation owns a dedicated least-privilege PostgreSQL role in the
# Backend-owned Postgres server. Persist the generated password in the
# protected Data Centre env file so restarts retain the same DSN.
FEDERATION_DATABASE_NAME="$(read_dc_env_value FEDERATION_DATABASE_NAME)"
if [[ ! "$FEDERATION_DATABASE_NAME" =~ ^[A-Za-z0-9_]{1,63}$ ]]; then
  FEDERATION_DATABASE_NAME=testagram_federation
fi
FEDERATION_DATABASE_USER="$(read_dc_env_value FEDERATION_DATABASE_USER)"
if [[ ! "$FEDERATION_DATABASE_USER" =~ ^[A-Za-z_][A-Za-z0-9_]{0,62}$ || "$FEDERATION_DATABASE_USER" == "${POSTGRES_USER:-testagram}" ]]; then
  FEDERATION_DATABASE_USER=testagram_federation
fi
FEDERATION_DATABASE_PASSWORD="$(read_dc_env_value FEDERATION_DATABASE_PASSWORD)"
if [[ ! "$FEDERATION_DATABASE_PASSWORD" =~ ^[A-Fa-f0-9]{64}$ ]]; then
  FEDERATION_DATABASE_PASSWORD="$(openssl rand -hex 32)"
fi
FEDERATION_DATABASE_URL="postgresql://${FEDERATION_DATABASE_USER}:${FEDERATION_DATABASE_PASSWORD}@federation-db:5432/${FEDERATION_DATABASE_NAME}?sslmode=disable"
write_dc_env_value FEDERATION_DATABASE_NAME "$FEDERATION_DATABASE_NAME"
write_dc_env_value FEDERATION_DATABASE_USER "$FEDERATION_DATABASE_USER"
write_dc_env_value FEDERATION_DATABASE_PASSWORD "$FEDERATION_DATABASE_PASSWORD"
write_dc_env_value FEDERATION_DATABASE_URL "$FEDERATION_DATABASE_URL"
# Federation actor IDs and WebFinger documents must use the canonical apex.
write_dc_env_value FEDERATION_PUBLIC_BASE_URL "https://testagram.site"
write_dc_env_value FEDERATION_INSTANCE_DOMAIN "testagram.site"
# Backend and Data Centre user-facing services must validate against the same
# PostgreSQL identities/sessions and the same JWT signing secret.
shared_database_url="postgres://testagram_app:${TESTAGRAM_APP_PASSWORD}@postgres:5432/${POSTGRES_DB:-testagram}?sslmode=disable"
shared_admin_database_url="postgres://${POSTGRES_USER:-testagram}:${POSTGRES_PASSWORD}@postgres:5432/${POSTGRES_DB:-testagram}?sslmode=disable"
write_env_value DATABASE_URL "$shared_database_url"
write_dc_env_value DATABASE_URL "$shared_database_url"
write_dc_env_value DATABASE_ADMIN_URL "$shared_admin_database_url"
write_dc_env_value TESTAGRAM_AUTH_JWT_SECRET "$TESTAGRAM_AUTH_JWT_SECRET"
write_dc_env_value FEDERATION_INTERNAL_TOKEN "$FEDERATION_INTERNAL_TOKEN"
write_dc_env_value FEDERATION_INGRESS_TOKEN "$FEDERATION_INGRESS_TOKEN"
write_dc_env_value FEDERATION_BACKEND_INTERNAL_TOKEN "$FEDERATION_BACKEND_INTERNAL_TOKEN"
write_dc_env_value ALGORITHM_INTERNAL_TOKEN "$ALGORITHM_INTERNAL_TOKEN"
write_dc_env_value FEDERATION_DELIVERY_WORKER_ENABLED false
write_dc_env_value FEDERATION_INBOX_WORKER_ENABLED false
write_dc_env_value FEDERATION_INBOX_ACCEPT_ENABLED false
# Existing Data Centre .env files must receive the reviewed immutable image pins too.
write_dc_env_value TESTAGRAM_ALGORITHM_IMAGE "$TESTAGRAM_ALGORITHM_IMAGE"
write_dc_env_value TESTAGRAM_FEDERATION_IMAGE "$TESTAGRAM_FEDERATION_IMAGE"
# Provider credentials are not copied to the VPS unless the private
# media profile has been explicitly enabled for this deployment.
chmod 600 "$DC_ENV"
normalize_env_file "$DC_ENV"

set -a
# shellcheck disable=SC1090
source "$DC_ENV"
set +a
B2_S3_ENDPOINT="$DC_B2_S3_ENDPOINT"; B2_S3_REGION="$DC_B2_S3_REGION"; B2_S3_BUCKET="$DC_B2_S3_BUCKET"
B2_S3_ACCESS_KEY_ID="$DC_B2_S3_ACCESS_KEY_ID"; B2_S3_SECRET_ACCESS_KEY="$DC_B2_S3_SECRET_ACCESS_KEY"
CLOUDFLARE_R2_ENDPOINT="$DC_R2_ENDPOINT"; CLOUDFLARE_R2_REGION="$DC_R2_REGION"; CLOUDFLARE_R2_BUCKET="$DC_R2_BUCKET"
CLOUDFLARE_R2_ACCESS_KEY_ID="$DC_R2_ACCESS_KEY_ID"; CLOUDFLARE_R2_SECRET_ACCESS_KEY="$DC_R2_SECRET_ACCESS_KEY"; CLOUDFLARE_R2_METADATA_BUCKET="$DC_R2_METADATA_BUCKET"
DATA_CENTRE_MEDIA_ENABLED="$DC_MEDIA_PROFILE_ENABLED"; FRESH_MEDIA_ENABLED="$DC_FRESH_MEDIA_ENABLED"
export -n B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY CLOUDFLARE_R2_METADATA_BUCKET MINIO_METADATA_ACCESS_KEY MINIO_METADATA_SECRET_KEY

# DATA_CENTRE_MEDIA_ENABLED provisions ordinary B2/R2 media and metadata only.
# Identity-evidence storage is independently opt-in and never provisioned here.
media_enabled=false
if [[ "${DATA_CENTRE_MEDIA_ENABLED:-false}" == "true" ]]; then
  media_enabled=true
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_PRIVATE_BUCKET B2_S3_PUBLIC_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_PRIVATE_BUCKET CLOUDFLARE_R2_PUBLIC_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY; do
    value="${!key:-}"
    if [[ -n "$value" ]]; then write_dc_env_value "$key" "$value"; fi
  done
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY CLOUDFLARE_R2_METADATA_BUCKET VPS_MINIO_METADATA_BUCKET VPS_MINIO_METADATA_ACCESS_KEY_ID VPS_MINIO_METADATA_SECRET_ACCESS_KEY; do
    if [[ -z "${!key:-}" ]]; then
      echo "::error::DATA_CENTRE_MEDIA_ENABLED=true requires complete B2/R2/MinIO metadata configuration; missing $key (value redacted)."
      exit 1
    fi
  done
  # Backblaze B2 distinguishes the 12-character accountId from the
  # 25-character applicationKeyId used as the S3 access key ID. Reject an
  # account ID or truncated value before writing provider credentials to VPS.
  # Do not print the identifier or secret into Actions logs.
  [[ "$B2_S3_ACCESS_KEY_ID" =~ ^[A-Za-z0-9]{25}$ ]] || {
    echo "::error::B2_S3_ACCESS_KEY_ID is malformed or truncated; configure the complete Backblaze B2 application key ID (value redacted)."
    exit 1
  }
  [[ -n "$B2_S3_SECRET_ACCESS_KEY" && ${#B2_S3_SECRET_ACCESS_KEY} -ge 20 ]] || {
    echo "::error::B2_S3_SECRET_ACCESS_KEY is missing or too short (value redacted)."
    exit 1
  }
  [[ "$CLOUDFLARE_R2_METADATA_BUCKET" != "$CLOUDFLARE_R2_BUCKET" ]] || { echo "::error::R2 media and metadata buckets must be distinct."; exit 1; }
  [[ "$B2_S3_ENDPOINT" == https://* && "$CLOUDFLARE_R2_ENDPOINT" == https://* ]] || {
    echo "::error::B2 and R2 media endpoints must both use HTTPS."
    exit 1
  }
  ensure_random_secret FRESH_DATA_CENTRE_INTERNAL_TOKEN
  write_env_value DATA_CENTRE_MEDIA_API_URL "http://media:8096"
  write_env_value FRESH_DATA_CENTRE_INTERNAL_TOKEN "$FRESH_DATA_CENTRE_INTERNAL_TOKEN"
  write_dc_env_value FRESH_DATA_CENTRE_INTERNAL_TOKEN "$FRESH_DATA_CENTRE_INTERNAL_TOKEN"
  write_env_value IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN ""
  write_dc_env_value IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN ""
  MEDIA_DATABASE_NAME="$(read_dc_env_value MEDIA_DATABASE_NAME)"
  if [[ ! "$MEDIA_DATABASE_NAME" =~ ^[A-Za-z0-9_]{1,63}$ ]]; then
    MEDIA_DATABASE_NAME=testagram_media
  fi
  MEDIA_DATABASE_USER="$(read_dc_env_value MEDIA_DATABASE_USER)"
  if [[ ! "$MEDIA_DATABASE_USER" =~ ^[A-Za-z_][A-Za-z0-9_]{0,62}$ || "$MEDIA_DATABASE_USER" == "${POSTGRES_USER:-testagram}" ]]; then
    MEDIA_DATABASE_USER=testagram_media
  fi
  MEDIA_DATABASE_PASSWORD="$(read_dc_env_value MEDIA_DATABASE_PASSWORD)"
  if [[ ! "$MEDIA_DATABASE_PASSWORD" =~ ^[A-Fa-f0-9]{64}$ ]]; then
    MEDIA_DATABASE_PASSWORD="$(openssl rand -hex 32)"
  fi
  MEDIA_DATABASE_URL="postgresql://${MEDIA_DATABASE_USER}:${MEDIA_DATABASE_PASSWORD}@federation-db:5432/${MEDIA_DATABASE_NAME}?sslmode=disable"
  write_dc_env_value MEDIA_DATABASE_NAME "$MEDIA_DATABASE_NAME"
  write_dc_env_value MEDIA_DATABASE_USER "$MEDIA_DATABASE_USER"
  write_dc_env_value MEDIA_DATABASE_PASSWORD "$MEDIA_DATABASE_PASSWORD"
  write_dc_env_value MEDIA_DATABASE_URL "$MEDIA_DATABASE_URL"
  # The detached VPS script sources these files independently of the outer orchestrator.
  # Normalize both here as well; the existing .env may retain CRLF from manual edits.
  sed -i 's/\r$//' "$BASE_ENV" "$DC_ENV"
  chmod 600 "$BASE_ENV" "$DC_ENV"
  set -a
  # shellcheck disable=SC1090
  source "$BASE_ENV"
  # shellcheck disable=SC1090
  source "$DC_ENV"
  set +a
  # Provider credentials stay scoped to the Data Centre Compose env file.
  export -n B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY CLOUDFLARE_R2_METADATA_BUCKET MINIO_METADATA_ACCESS_KEY MINIO_METADATA_SECRET_KEY
  echo "Data Centre private media service enabled with B2/R2 and MinIO metadata configuration; FRESH_MEDIA_ENABLED=$FRESH_MEDIA_ENABLED (all values redacted)."
else
  # Explicitly remove stale Data Centre provider/client secrets when
  # the private media profile is switched off.
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_PRIVATE_BUCKET B2_S3_PUBLIC_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY B2_S3_IDENTITY_EVIDENCE_ACCESS_KEY_ID B2_S3_IDENTITY_EVIDENCE_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_PRIVATE_BUCKET CLOUDFLARE_R2_PUBLIC_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY; do
    write_dc_env_value "$key" ""
  done
  write_dc_env_value FRESH_DATA_CENTRE_INTERNAL_TOKEN ""
  write_dc_env_value IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN ""
  write_dc_env_value MEDIA_DATABASE_NAME ""
  write_dc_env_value MEDIA_DATABASE_USER ""
  write_dc_env_value MEDIA_DATABASE_PASSWORD ""
  write_dc_env_value MEDIA_DATABASE_URL ""
  write_env_value DATA_CENTRE_MEDIA_API_URL ""
  write_env_value FRESH_DATA_CENTRE_INTERNAL_TOKEN ""
  write_env_value IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN ""
  echo "Data Centre private media profile remains disabled; stale provider/client credentials cleared."
fi
printf '%s\n' "$media_enabled" > "$ROOT/media-enabled.txt"
# Persist the profile gate so later read-only Compose inspections and
# routine operator commands see the same enabled service set.
write_dc_env_value DATA_CENTRE_MEDIA_ENABLED "$media_enabled"
if [[ "$media_enabled" == true ]]; then
  write_dc_env_value COMPOSE_PROFILES media
else
  write_dc_env_value COMPOSE_PROFILES ""
fi
# Keep the independently approved Backend Fresh Media switch explicit.
write_env_value FRESH_MEDIA_ENABLED "$FRESH_MEDIA_ENABLED"
chmod 600 "$BASE_ENV"

overlay_status=not_started
if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" config -q; then
  if [[ "$media_enabled" == true ]]; then
    sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" config -q
  fi
  if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" run --rm migrate; then
    if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" pull algorithm federation-api video video-worker && sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" up -d --build --force-recreate algorithm federation-api platform worker video-worker; then
      overlay_status=core_services_running
      if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" up -d --build video notification; then
        if [[ "$media_enabled" == true ]]; then
          if sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" pull media && sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" up -d --force-recreate media; then
            overlay_status=all_data_centre_services_running
          else
            overlay_status=private_media_service_failed
          fi
        else
          sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" stop media >/dev/null 2>&1 || true
          overlay_status=all_data_centre_services_running
        fi
      else
        overlay_status=core_data_centre_services_failed
      fi
    else
      overlay_status=core_services_failed_check_logs
    fi
  else
    overlay_status=migrations_failed_check_logs
  fi
else
  overlay_status=compose_validation_failed
fi

case "$overlay_status" in
  core_services_running|all_data_centre_services_running)
    ;;
  *)
    echo "::error::Data Centre deployment did not reach an accepted core-services state: $overlay_status"
    exit 1
    ;;
esac

# The video worker's dependency-aware Docker healthcheck proves both
# PostgreSQL connectivity and writable access to the mounted media volume.
# Do not accept a merely running container: that would hide missing readiness
# checks and recreate the original permission regression.
video_worker_container="$(sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps -q video-worker)"
if [[ -z "$video_worker_container" ]]; then
  echo "::error::Data Centre video worker container is missing after deployment."
  exit 1
fi
# Docker's configured 15s start_period plus 30s probe interval means
# readiness is not necessarily available immediately after Compose returns.
# Allow two minutes for the first successful dependency-aware probe.
video_worker_health="missing"
for attempt in $(seq 1 60); do
  video_worker_health="$(sudo docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}missing{{end}}' "$video_worker_container")"
  [[ "$video_worker_health" == "healthy" ]] && break
  sleep 2
done
if [[ "$video_worker_health" != "healthy" ]]; then
  echo "::error::Data Centre video worker readiness healthcheck did not become healthy within 120 seconds (status: $video_worker_health)."
  sudo docker inspect --format '{{json .State.Health}}' "$video_worker_container" || true
  sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" logs --tail=120 video-worker || true
  exit 1
fi
echo "Verified Data Centre video worker readiness: PostgreSQL connected and mounted media root writable."

# The Federation container's healthcheck proves PostgreSQL and the private
# Backend dependency are ready. Then ask it over the private Backend network
# to report the four active worker/acceptance switches.
federation_ready=false
for attempt in $(seq 1 24); do
  if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" exec -T federation-api /federation-api --healthcheck; then
    federation_ready=true
    break
  fi
  sleep 5
done
if [[ "$federation_ready" != "true" ]]; then
  echo "::error::Federation API did not become ready with its database and private Backend dependency."
  sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" logs --tail=120 federation-api
  exit 1
fi
federation_worker_status="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T api wget -qO- --header="Authorization: Bearer $FEDERATION_INTERNAL_TOKEN" http://federation-api:8081/internal/v1/worker-status)"
if ! jq -e '.workers.delivery_worker == false and .workers.inbox_worker == false and .workers.inbox_accept == false' <<<"$federation_worker_status" >/dev/null; then
  echo "::error::Federation runtime did not report all three implemented worker/acceptance switches disabled."
  jq -c '{status, workers}' <<<"$federation_worker_status" || true
  exit 1
fi
echo "Verified authenticated Federation runtime status: delivery, inbox processing and inbound acceptance remain disabled pending locked G3 protocol acceptance."

verify_running_image() {
  local service="$1" expected="$2" container actual_ref actual_image_id actual_digests
  container="$(sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps -q "$service")"
  if [[ -z "$container" ]]; then
    echo "::error::Data Centre service $service has no running container"
    return 1
  fi
  actual_ref="$(sudo docker inspect --format '{{.Config.Image}}' "$container")"
  actual_image_id="$(sudo docker inspect --format '{{.Image}}' "$container")"
  actual_digests="$(sudo docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$actual_image_id")"
  if [[ "$actual_ref" != "$expected" ]] || ! grep -Fqx -- "$expected" <<<"$actual_digests"; then
    echo "::error::Data Centre service $service does not run the exact approved image digest."
    echo "Configured reference: $actual_ref"
    echo "Expected digest reference: $expected"
    return 1
  fi
  echo "Verified $service immutable image digest: ${expected##*@}"
}
cdn_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q media-cache)"
if [[ -z "$cdn_container" ]]; then echo "::error::Go CDN container is not running"; exit 1; fi
cdn_image="$(sudo docker inspect --format '{{.Config.Image}}' "$cdn_container")"
cdn_image_id="$(sudo docker inspect --format '{{.Image}}' "$cdn_container")"
cdn_digests="$(sudo docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$cdn_image_id")"
if [[ "$cdn_image" != "$TESTAGRAM_CDN_IMAGE" ]] || ! grep -Fqx -- "$TESTAGRAM_CDN_IMAGE" <<<"$cdn_digests"; then
  echo "::error::Go CDN is not running the exact approved immutable image digest."
  echo "Configured reference: $cdn_image"
  echo "Expected digest reference: $TESTAGRAM_CDN_IMAGE"
  exit 1
fi
echo "Verified Go CDN immutable image digest: ${TESTAGRAM_CDN_IMAGE##*@}"
verify_running_image algorithm "$TESTAGRAM_ALGORITHM_IMAGE"
verify_running_image federation-api "$TESTAGRAM_FEDERATION_IMAGE"
verify_running_image video "$TESTAGRAM_VIDEO_IMAGE"
verify_running_image video-worker "$TESTAGRAM_VIDEO_WORKER_IMAGE"
if [[ "$media_enabled" == true ]]; then
  verify_running_image media "$TESTAGRAM_MEDIA_IMAGE"
fi

# Prove Backend-to-Algorithm service DNS, the shared private token and the
# exact candidate JSON contract with a real authenticated request from api.
algorithm_ready=false
for attempt in $(seq 1 24); do
  if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" exec -T algorithm wget -qO- http://127.0.0.1:8092/readyz >/dev/null 2>&1; then
    algorithm_ready=true
    break
  fi
  sleep 5
done
if [[ "$algorithm_ready" != "true" ]]; then
  echo "::error::Algorithm ranker did not become ready."
  sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" logs --tail=100 algorithm
  exit 1
fi
algorithm_response="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T api wget -qO- --header="Authorization: Bearer $ALGORITHM_INTERNAL_TOKEN" --header="Content-Type: application/json" --header="Accept: application/json" --header="X-Testagram-API-Version: 1" --header="X-Request-ID: testagram-deploy-acceptance" --post-data='{"now":"2026-11-20T00:00:00Z","feedMode":"for_you","limit":1,"candidates":[{"id":"https://remote.example/objects/testagram-deploy-acceptance","authorId":"https://remote.example/users/testagram-deploy-acceptance","source":"activitypub","sourceIdentity":"https://remote.example/users/testagram-deploy-acceptance","visible":true,"createdAt":"2026-11-18T00:00:00Z"}]}' http://algorithm:8092/v1/feed/rank)"
if ! jq -e '.items | length == 1 and .[0].id == "https://remote.example/objects/testagram-deploy-acceptance"' <<<"$algorithm_response" >/dev/null; then
  echo "::error::Authenticated Backend-to-Algorithm ranking request did not return the expected remote candidate."
  jq -c '{error, items}' <<<"$algorithm_response" || true
  exit 1
fi
echo "Verified authenticated Backend-to-Algorithm request/response with ActivityPub candidate provenance."

# Verify the actual container Config.Env values without ever printing credentials.
verify_container_env() {
  local env_file="$1" compose_file="$2" service="$3" key="$4" expected="$5" container actual_env
  if [[ "$service" == "media" ]]; then
    container="$(sudo docker compose --profile media --env-file "$env_file" -f "$compose_file" ps -q "$service")"
  else
    container="$(sudo docker compose --env-file "$env_file" -f "$compose_file" ps -q "$service")"
  fi
  if [[ -z "$container" ]]; then
    echo "::error::Cannot verify $key: service $service has no running container."
    return 1
  fi
  actual_env="$(sudo docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$container")"
  if ! grep -Fqx -- "$key=$expected" <<< "$actual_env"; then
    echo "::error::Runtime environment mismatch for $service/$key (credential value redacted)."
    return 1
  fi
  echo "Verified runtime environment: $service/$key (value redacted)."
}
# Verify Caddy received the same edge credential installed in the Worker.
# This catches a stale container or Compose interpolation mismatch without
# ever printing the secret.
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" caddy EDGE_PROXY_SHARED_TOKEN "$EDGE_PROXY_SHARED_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api FEDERATION_BACKEND_INTERNAL_TOKEN "$FEDERATION_BACKEND_INTERNAL_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api FEDERATION_INTERNAL_TOKEN "$FEDERATION_INGRESS_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api CDN_ORIGIN_AUTH_TOKEN "$CDN_ORIGIN_AUTH_TOKEN"
if [[ -n "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN" ]]; then verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN"; fi
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api CDN_MEDIA_ASSERTION_SECRET "$CDN_MEDIA_ASSERTION_SECRET"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api CDN_PURGE_TOKEN "$CDN_PURGE_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api CDN_PURGE_URL "http://media-cache:8081/api/cache/purge"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" media-cache ORIGIN_AUTH_TOKEN "$CDN_ORIGIN_AUTH_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" media-cache PURGE_TOKEN "$CDN_PURGE_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" media-cache ORIGIN_URL "http://api:8080"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" federation-api BACKEND_INTERNAL_TOKEN "$FEDERATION_BACKEND_INTERNAL_TOKEN"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" federation-api FEDERATION_INGRESS_TOKEN "$FEDERATION_INGRESS_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_AUTH_JWT_SECRET "$TESTAGRAM_AUTH_JWT_SECRET"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_MAIL_ENCRYPTION_KEY "$TESTAGRAM_MAIL_ENCRYPTION_KEY"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" admin-console TESTAGRAM_MAIL_ENCRYPTION_KEY "$TESTAGRAM_MAIL_ENCRYPTION_KEY"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_MAIL_VERP_KEY "$TESTAGRAM_MAIL_VERP_KEY"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_DKIM_PRIVATE_KEY_FILE "/run/testagram-mail/dkim-private.pem"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_DKIM_SELECTOR "tg2026"
if sudo test -s "$MAIL_TLS_DIR/fullchain.pem" && sudo test -s "$MAIL_TLS_DIR/privkey.pem"; then
  verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_MAIL_TLS_CERT_FILE "/run/testagram-mail-tls/fullchain.pem"
  verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_MAIL_TLS_KEY_FILE "/run/testagram-mail-tls/privkey.pem"
  if ! sudo docker exec "$api_container" sh -ec 'test -r "$TESTAGRAM_MAIL_TLS_CERT_FILE" && test -r "$TESTAGRAM_MAIL_TLS_KEY_FILE"'; then
    echo "::error::API container cannot read the native feedback STARTTLS certificate/key."
    exit 1
  fi
fi
if ! sudo docker exec "$api_container" sh -ec 'test -r "$TESTAGRAM_DKIM_PRIVATE_KEY_FILE"'; then
  echo "::error::API container cannot read the VPS-owned DKIM private key."
  exit 1
fi
# Bounce ingress is HTTP-only on InstaBox. The legacy SMTP feedback listener is disabled;
# do not require a local TCP/25 greeting or a mail.testagram.site inbound TLS certificate.
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api DATABASE_URL "$shared_database_url"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" admin-console DATABASE_URL "$shared_database_url"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" video TESTAGRAM_AUTH_JWT_SECRET "$TESTAGRAM_AUTH_JWT_SECRET"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" notification TESTAGRAM_AUTH_JWT_SECRET "$TESTAGRAM_AUTH_JWT_SECRET"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" video DATABASE_URL "$shared_database_url"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" notification DATABASE_URL "$shared_database_url"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" video-worker DATABASE_URL "$shared_database_url"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" platform DATABASE_URL "$shared_database_url"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" worker DATABASE_URL "$shared_database_url"

if [[ "$media_enabled" == true ]]; then
  echo "Applying the additive media lifecycle migration to its dedicated database..."
  sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" run --rm media-migrate
  sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" up -d --build --force-recreate media
  media_container="$(sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps -q media)"
  if [[ -z "$media_container" ]]; then
    echo "::error::Data Centre media service did not create a container."
    exit 1
  fi
  media_ready=false
  for attempt in $(seq 1 36); do
    media_health="$(sudo docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$media_container" 2>/dev/null || echo missing)"
    if [[ "$media_health" == healthy ]]; then media_ready=true; break; fi
    if [[ "$media_health" == missing || "$media_health" == exited || "$media_health" == dead || "$media_health" == unhealthy ]]; then break; fi
    sleep 5
  done
  if [[ "$media_ready" != true ]]; then
    echo "::error::Data Centre media service did not become healthy."
    sudo docker logs --tail=100 "$media_container" 2>&1 || true
    exit 1
  fi
  # Restart Backend only after the private media service is ready so its
  # startup validation sees a complete URL/token pair and a reachable peer.
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d --force-recreate api
  api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
  api_ready=false
  for attempt in $(seq 1 60); do
    if sudo docker exec "$api_container" wget -q -O /dev/null http://127.0.0.1:8082/readyz; then api_ready=true; break; fi
    sleep 5
  done
  if [[ "$api_ready" != true ]]; then
    echo "::error::Backend did not become ready after Data Centre media wiring."
    sudo docker logs --tail=100 "$api_container" 2>&1 || true
    exit 1
  fi
  verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api DATA_CENTRE_MEDIA_API_URL "http://media:8096"
  verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api FRESH_DATA_CENTRE_INTERNAL_TOKEN "$FRESH_DATA_CENTRE_INTERNAL_TOKEN"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media MEDIA_INTERNAL_TOKEN "$FRESH_DATA_CENTRE_INTERNAL_TOKEN"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media MEDIA_DATABASE_URL "$MEDIA_DATABASE_URL"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media B2_S3_ENDPOINT "$B2_S3_ENDPOINT"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media B2_S3_REGION "$B2_S3_REGION"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media B2_S3_BUCKET "$B2_S3_BUCKET"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media B2_S3_ACCESS_KEY_ID "$B2_S3_ACCESS_KEY_ID"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media B2_S3_SECRET_ACCESS_KEY "$B2_S3_SECRET_ACCESS_KEY"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_ENDPOINT "$CLOUDFLARE_R2_ENDPOINT"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_REGION "$CLOUDFLARE_R2_REGION"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_BUCKET "$CLOUDFLARE_R2_BUCKET"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_ACCESS_KEY_ID "$CLOUDFLARE_R2_ACCESS_KEY_ID"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_SECRET_ACCESS_KEY "$CLOUDFLARE_R2_SECRET_ACCESS_KEY"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media VPS_MINIO_ENDPOINT "http://object-storage:9000"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media VPS_MINIO_METADATA_BUCKET "$MINIO_METADATA_BUCKET"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media VPS_MINIO_METADATA_ACCESS_KEY_ID "$MINIO_METADATA_ACCESS_KEY"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media VPS_MINIO_METADATA_SECRET_ACCESS_KEY "$MINIO_METADATA_SECRET_KEY"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_METADATA_BUCKET "$DC_R2_METADATA_BUCKET"
  sudo docker exec "$api_container" wget -q -O /dev/null http://media:8096/readyz
  echo "Verified Backend-to-Data-Centre private media readiness for ordinary media; identity-evidence storage is disabled and not provisioned."
fi

# Exercise both credential directions against the live private service endpoints.
# Valid Backend -> Federation requests deliberately use an empty payload, so the
# handler authenticates and then rejects the payload before any outbox write.
api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
federation_container="$(sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps -q federation-api)"
if [[ -z "$api_container" || -z "$federation_container" ]]; then
  echo "::error::Federation authentication smoke tests require both live containers."
  exit 1
fi
expect_http_status() {
  local container="$1" expected="$2" description="$3" command="$4" output
  output="$(sudo docker exec "$container" sh -ec "$command" 2>&1 || true)"
  if ! grep -Eq "HTTP/1\\.[01] $expected([[:space:]]|$)|HTTP/2 $expected([[:space:]]|$)" <<< "$output"; then
    echo "::error::service auth smoke failed for $description; expected HTTP $expected (response redacted)."
    return 1
  fi
  echo "Verified service authentication: $description returned HTTP $expected."
}
platform_container="$(sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps -q platform)"
if [[ -z "$platform_container" ]]; then
  echo "::error::Data Centre platform API container was not created."
  exit 1
fi
platform_health=""
for attempt in $(seq 1 36); do
  platform_health="$(sudo docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$platform_container" 2>/dev/null || echo missing)"
  [[ "$platform_health" == healthy ]] && break
  [[ "$platform_health" == unhealthy || "$platform_health" == exited || "$platform_health" == dead || "$platform_health" == missing ]] && break
  sleep 5
done
if [[ "$platform_health" != healthy ]]; then
  echo "::error::Data Centre platform API did not become healthy."
  sudo docker logs --tail=100 "$platform_container" 2>&1 || true
  exit 1
fi
# The Backend API was initially started before the Data Centre overlay
# environment was prepared. Recreate it now so it loads the synchronized token
# and the private platform hostname, then require a healthy runtime before probes.
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d --no-deps --force-recreate api
api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
if [[ -z "$api_container" ]]; then
  echo "::error::Backend API container disappeared before platform acceptance."
  exit 1
fi
platform_backend_health=""
for attempt in $(seq 1 60); do
  platform_backend_health="$(sudo docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$api_container" 2>/dev/null || true)"
  [[ "$platform_backend_health" == healthy ]] && break
  [[ "$platform_backend_health" == unhealthy ]] && break
  sleep 2
done
if [[ "$platform_backend_health" != healthy ]]; then
  echo "::error::Backend API did not become healthy with the synchronized platform credential."
  sudo docker logs --tail=100 "$api_container" 2>&1 || true
  exit 1
fi
# Verify the real Backend -> Data Centre platform API path with the
# synchronized runtime credential. The accepted event is a non-sensitive
# deployment acceptance marker; the negative probe proves bad credentials fail.
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api PLATFORM_INTERNAL_TOKEN "$PLATFORM_INTERNAL_TOKEN"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" platform PLATFORM_INTERNAL_TOKEN "$PLATFORM_INTERNAL_TOKEN"
expect_http_status "$api_container" 204 "Backend platform token accepted by Data Centre event ledger" 'wget -S -O /dev/null --header="Authorization: Bearer $PLATFORM_INTERNAL_TOKEN" --header="Content-Type: application/json" --post-data="{\"event_name\":\"deployment.platform.acceptance\",\"properties\":{\"source\":\"instabox-deploy\",\"direction\":\"backend_to_data_centre\"}}" http://platform:8095/v1/events'
expect_http_status "$api_container" 401 "invalid platform token rejected by Data Centre" 'wget -S -O /dev/null --header="Authorization: Bearer invalid-platform-token" --header="Content-Type: application/json" --post-data="{\"event_name\":\"deployment.platform.negative_probe\",\"properties\":{}}" http://platform:8095/v1/events'
expect_http_status "$api_container" 400 "Backend ingress token accepted by Federation" 'wget -S -O /dev/null --header="Authorization: Bearer $FEDERATION_INTERNAL_TOKEN" --header="Content-Type: application/json" --post-data="{}" http://federation-api:8081/internal/v1/activities'
expect_http_status "$api_container" 401 "Backend read token rejected by Federation ingress" 'wget -S -O /dev/null --header="Authorization: Bearer $FEDERATION_BACKEND_INTERNAL_TOKEN" --header="Content-Type: application/json" --post-data="{}" http://federation-api:8081/internal/v1/activities'
expect_http_status "$api_container" 200 "Federation read token accepted by Backend" 'wget -S -O /dev/null --header="Authorization: Bearer $FEDERATION_BACKEND_INTERNAL_TOKEN" --header="X-Testagram-API-Version: 1" http://127.0.0.1:8082/internal/v1/federation/readyz'
expect_http_status "$api_container" 401 "Federation ingress token rejected by Backend read endpoint" 'wget -S -O /dev/null --header="Authorization: Bearer $FEDERATION_INTERNAL_TOKEN" --header="X-Testagram-API-Version: 1" http://127.0.0.1:8082/internal/v1/federation/readyz'

echo "Data Centre overlay status: $overlay_status"
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps
sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps || true
printf '%s\n' "$overlay_status" > "$ROOT/overlay-status.txt"
# Native mail is independent of core platform deployment. Keep its outbox
# fail-closed unless SMTP egress identity, MX STARTTLS, DNS and bounce ingress
# all pass in this deployment.
MAIL_BOUNCE_READY=false
if [[ "$MAIL_EGRESS_READY" == "true" && "$MAIL_DNS_READY" == "true" ]]; then
  if TESTAGRAM_MAIL_BOUNCE_INGRESS_KEY="$TESTAGRAM_MAIL_BOUNCE_INGRESS_KEY" \
    CLOUDFLARE_API_TOKEN="$CLOUDFLARE_API_TOKEN" CLOUDFLARE_WORKERS_DEPLOY_TOKEN="$CLOUDFLARE_WORKERS_DEPLOY_TOKEN" \
    CLOUDFLARE_ACCOUNT_ID="$CLOUDFLARE_ACCOUNT_ID" \
    bash "$BACKEND/scripts/deploy-cloudflare-bounce-worker.sh" "$BACKEND/cloudflare/email-bounce-worker"; then
    MAIL_BOUNCE_READY=true
  else
    echo "::warning::Bounce ingress deployment/health acceptance failed. Native mail remains disabled; core deployment continues."
  fi
else
  echo "Skipping native mail activation because SMTP egress or DNS acceptance is incomplete."
fi

if [[ "$MAIL_EGRESS_READY" == "true" && "$MAIL_DNS_READY" == "true" && "$MAIL_BOUNCE_READY" == "true" ]]; then
  write_env_value TESTAGRAM_MAIL_DELIVERY_ENABLED true
  TESTAGRAM_MAIL_DELIVERY_ENABLED=true
  export TESTAGRAM_MAIL_DELIVERY_ENABLED
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d --no-deps --force-recreate api
  api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
  if [[ -z "$api_container" ]]; then
    echo "::error::API container disappeared while enabling native mail delivery."
    exit 1
  fi
  api_health=""
  for attempt in $(seq 1 60); do
    api_health="$(sudo docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$api_container" 2>/dev/null || true)"
    [[ "$api_health" == "healthy" ]] && break
    [[ "$api_health" == "unhealthy" ]] && break
    sleep 2
  done
  if [[ "$api_health" != "healthy" ]]; then
    echo "::error::API did not become healthy after enabling native mail delivery; the outbox gate may remain closed in the running container."
    sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=120 api
    exit 1
  fi
  api_actual_image_id="$(sudo docker inspect --format '{{.Image}}' "$api_container")"
  if [[ "$api_actual_image_id" != "$api_expected_image_id" ]]; then
    echo "::error::API image changed unexpectedly while enabling native mail delivery."
    exit 1
  fi
  # Verify the environment inside PID 1's container namespace, not just the
  # host .env file or Compose interpolation. The outbox reads this at startup.
  if ! sudo docker exec "$api_container" sh -ec 'test "$(printenv TESTAGRAM_MAIL_DELIVERY_ENABLED)" = true'; then
    echo "::error::Running API container does not have TESTAGRAM_MAIL_DELIVERY_ENABLED=true; refusing to report native mail as enabled."
    sudo docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$api_container" | grep '^TESTAGRAM_MAIL_DELIVERY_ENABLED=' || true
    sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=120 api
    exit 1
  fi
  echo "Verified the running API process environment has TESTAGRAM_MAIL_DELIVERY_ENABLED=true."
  echo "Native mail outbox delivery enabled only after verified SMTP egress, DNS and Cloudflare bounce ingress acceptance."
else
  write_env_value TESTAGRAM_MAIL_DELIVERY_ENABLED false
  echo "::warning::Core services deployed; native mail outbox remains paused pending complete SMTP and bounce acceptance."
fi
echo "DEPLOY_EXIT=0"
REMOTE_SCRIPT
chmod 700 "$ROOT/deploy.sh"
nohup bash "$ROOT/deploy.sh" > "$ROOT/deploy.log" 2>&1 < /dev/null &
echo $! > "$ROOT/deploy.pid"
echo "REMOTE_DEPLOY_STARTED"
REMOTE_OUTER
# Embed the already-validated digest before passing the command to InstaBox.
REMOTE_COMMAND="${REMOTE_COMMAND//__TESTAGRAM_WEB_IMAGE_PLACEHOLDER__/$TESTAGRAM_WEB_IMAGE}"
if ! grep -Fq "export TESTAGRAM_WEB_IMAGE=\"$TESTAGRAM_WEB_IMAGE\"" <<<"$REMOTE_COMMAND" ||
   ! grep -Fq 'DEPLOY_WEB_IMAGE="${TESTAGRAM_WEB_IMAGE:?TESTAGRAM_WEB_IMAGE was not forwarded into detached deployment}"' <<<"$REMOTE_COMMAND"; then
  echo "::error::Validated Flutter digest was not explicitly exported to the detached remote deployment process."
  exit 1
fi

if [[ "${DATA_CENTRE_MEDIA_ENABLED:-false}" == "true" ]]; then
  b2_endpoint="${B2_S3_ENDPOINT:-}" b2_region="${B2_S3_REGION:-}" b2_bucket="${B2_S3_BUCKET:-}"
  b2_private="${B2_S3_PRIVATE_BUCKET:-}" b2_public="${B2_S3_PUBLIC_BUCKET:-}"
  b2_access="$B2_S3_ACCESS_KEY_ID" b2_secret="$B2_S3_SECRET_ACCESS_KEY"
  r2_endpoint="${CLOUDFLARE_R2_ENDPOINT:-}" r2_region="${CLOUDFLARE_R2_REGION:-}" r2_bucket="${CLOUDFLARE_R2_BUCKET:-}"
  r2_private="${CLOUDFLARE_R2_PRIVATE_BUCKET:-}" r2_public="${CLOUDFLARE_R2_PUBLIC_BUCKET:-}"
  r2_access="$CLOUDFLARE_R2_ACCESS_KEY_ID" r2_secret="$CLOUDFLARE_R2_SECRET_ACCESS_KEY"
else
  b2_endpoint="" b2_region="" b2_bucket="" b2_private="" b2_public="" b2_access="" b2_secret=""
  r2_endpoint="" r2_region="" r2_bucket="" r2_private="" r2_public="" r2_access="" r2_secret=""
fi

remote_command_bytes="$(LC_ALL=C printf '%s' "$REMOTE_COMMAND" | wc -c | tr -d '[:space:]')"
if [[ ! "$remote_command_bytes" =~ ^[0-9]+$ ]] || (( remote_command_bytes > 1048576 )); then
  echo "::error::Remote deployment script exceeds the InstaBox exec stdin limit (bytes=$remote_command_bytes; max=1048576)."
  exit 1
fi
payload="$(jq -nc \
  --arg cmd "bash -s" \
  --arg stdin "$REMOTE_COMMAND" \
  --arg web_image "$TESTAGRAM_WEB_IMAGE" \
  --arg expected_backend_revision "${EXPECTED_BACKEND_REVISION:-}" \
  --arg cloudflare_dns_token "${CLOUDFLARE_API_TOKEN:-}" \
  --arg cloudflare_worker_token "${CLOUDFLARE_WORKERS_DEPLOY_TOKEN:-}" \
  --arg cloudflare_account_id "${CLOUDFLARE_ACCOUNT_ID:-}" \
  --arg auth_jwt_secret "${TESTAGRAM_AUTH_JWT_SECRET:-}" \
  --arg auth_public_base_url "$AUTH_PUBLIC_BASE_URL" \
  --arg federation_token "$FEDERATION_BACKEND_INTERNAL_TOKEN" \
  --arg edge_proxy_token "$TESTAGRAM_EDGE_PROXY_SHARED_TOKEN" \
  --arg edge_recovery_readiness_token "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN" \
  --arg media_enabled "$DATA_CENTRE_MEDIA_ENABLED" \
  --arg media_replication_enabled "$MEDIA_REPLICATION_ENABLED" \
  --arg fresh_media_enabled "$FRESH_MEDIA_ENABLED" \
  --arg identity_review_webauthn_enabled "$TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED" \
  --arg staff_webauthn_enrollment_enabled "$TESTAGRAM_STAFF_WEBAUTHN_ENROLLMENT_ENABLED" \
  --arg webauthn_readiness_token "${TESTAGRAM_WEBAUTHN_READINESS_TOKEN:-}" \
  --arg webauthn_rpid "${TESTAGRAM_WEBAUTHN_RPID:-}" \
  --arg webauthn_origins "${TESTAGRAM_WEBAUTHN_ORIGINS:-}" \
  --arg identity_migration_confirmation "${CONFIRM_NATIVE_IDENTITY_MIGRATIONS:-}" \
  --arg rich_profile_migration_confirmation "${CONFIRM_RICH_PROFILE_MIGRATION:-}" \
  --arg terms_version "$TESTAGRAM_TERMS_VERSION" \
  --arg privacy_version "$TESTAGRAM_PRIVACY_VERSION" \
  --arg moderation_token "${MEDIA_MODERATION_TOKEN:-}" \
  --arg mpesa_env "${MPESA_ENV:-}" --arg mpesa_shortcode "${MPESA_SHORTCODE:-}" \
  --arg mpesa_passkey "${MPESA_PASSKEY:-}" --arg mpesa_consumer_key "${MPESA_CONSUMER_KEY:-}" \
  --arg mpesa_consumer_secret "${MPESA_CONSUMER_SECRET:-}" --arg mpesa_callback "${MPESA_CALLBACK_URL:-}" \
  --arg admin_service_key "${ADMIN_SERVICE_AUTH_KEY:-}" \
  --arg b2_endpoint "$b2_endpoint" --arg b2_region "$b2_region" --arg b2_bucket "$b2_bucket" \
  --arg b2_private "$b2_private" --arg b2_public "$b2_public" \
  --arg b2_access "$b2_access" --arg b2_secret "$b2_secret" \
  --arg r2_endpoint "$r2_endpoint" --arg r2_region "$r2_region" --arg r2_bucket "$r2_bucket" \
  --arg r2_private "$r2_private" --arg r2_public "$r2_public" \
  --arg r2_access "$r2_access" --arg r2_secret "$r2_secret" \
  --arg r2_metadata_bucket "${CLOUDFLARE_R2_METADATA_BUCKET:-}" \
  --arg mail_static_ipv4 "${TESTAGRAM_MAIL_STATIC_EGRESS_IPV4:-}" \
  '{cmd:$cmd,stdin:$stdin,envs:{TESTAGRAM_MAIL_STATIC_EGRESS_IPV4:$mail_static_ipv4,TESTAGRAM_WEB_IMAGE:$web_image,EXPECTED_BACKEND_REVISION:$expected_backend_revision,CLOUDFLARE_API_TOKEN:$cloudflare_dns_token,CLOUDFLARE_WORKERS_DEPLOY_TOKEN:$cloudflare_worker_token,CLOUDFLARE_ACCOUNT_ID:$cloudflare_account_id,TESTAGRAM_AUTH_JWT_SECRET:$auth_jwt_secret,AUTH_PUBLIC_BASE_URL:$auth_public_base_url,FEDERATION_BACKEND_INTERNAL_TOKEN:$federation_token,EDGE_PROXY_SHARED_TOKEN:$edge_proxy_token,TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN:$edge_recovery_readiness_token,DATA_CENTRE_MEDIA_ENABLED:$media_enabled,MEDIA_REPLICATION_ENABLED:$media_replication_enabled,FRESH_MEDIA_ENABLED:$fresh_media_enabled,TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED:$identity_review_webauthn_enabled,TESTAGRAM_STAFF_WEBAUTHN_ENROLLMENT_ENABLED:$staff_webauthn_enrollment_enabled,TESTAGRAM_WEBAUTHN_READINESS_TOKEN:$webauthn_readiness_token,TESTAGRAM_WEBAUTHN_RPID:$webauthn_rpid,TESTAGRAM_WEBAUTHN_ORIGINS:$webauthn_origins,CONFIRM_NATIVE_IDENTITY_MIGRATIONS:$identity_migration_confirmation,CONFIRM_RICH_PROFILE_MIGRATION:$rich_profile_migration_confirmation,TESTAGRAM_TERMS_VERSION:$terms_version,TESTAGRAM_PRIVACY_VERSION:$privacy_version,MEDIA_MODERATION_TOKEN:$moderation_token,MPESA_ENV:$mpesa_env,MPESA_SHORTCODE:$mpesa_shortcode,MPESA_PASSKEY:$mpesa_passkey,MPESA_CONSUMER_KEY:$mpesa_consumer_key,MPESA_CONSUMER_SECRET:$mpesa_consumer_secret,MPESA_CALLBACK_URL:$mpesa_callback,ADMIN_SERVICE_AUTH_KEY:$admin_service_key,B2_S3_ENDPOINT:$b2_endpoint,B2_S3_REGION:$b2_region,B2_S3_BUCKET:$b2_bucket,B2_S3_PRIVATE_BUCKET:$b2_private,B2_S3_PUBLIC_BUCKET:$b2_public,B2_S3_ACCESS_KEY_ID:$b2_access,B2_S3_SECRET_ACCESS_KEY:$b2_secret,CLOUDFLARE_R2_ENDPOINT:$r2_endpoint,CLOUDFLARE_R2_REGION:$r2_region,CLOUDFLARE_R2_BUCKET:$r2_bucket,CLOUDFLARE_R2_PRIVATE_BUCKET:$r2_private,CLOUDFLARE_R2_PUBLIC_BUCKET:$r2_public,CLOUDFLARE_R2_METADATA_BUCKET:$r2_metadata_bucket,CLOUDFLARE_R2_ACCESS_KEY_ID:$r2_access,CLOUDFLARE_R2_SECRET_ACCESS_KEY:$r2_secret},timeoutSeconds:90}')"
response_file="$(mktemp)"
if ! printf '%s' "$payload" | python3 "$SCRIPT_DIR/instabox-exec.py" "$MACHINE_ID" 120 > "$response_file"; then
  echo "::error::InstaBox rejected or could not complete remote deployment exec; execution outcome may be unknown. Do not retry automatically."
  jq -c 'if type == "object" then {error_code:(.error.code // .error_code // .code // null),message:(.error.message // .message // null),request_id:(.error.requestId // .request_id // .requestId // null)} else {message:(tostring[0:1000])} end' "$response_file" 2>/dev/null || echo "Provider returned a non-JSON error body; response omitted."
  rm -f "$response_file"
  exit 1
fi
response="$(cat "$response_file")"
rm -f "$response_file"
code="$(jq -r '.exitCode // 1' <<<"$response")"
if [[ "$code" != "0" ]]; then
  echo "::error::Could not start remote deployment command."
  jq -r '.stderr, .stdout' <<<"$response"
  exit 1
fi
echo "Remote deployment started."
 "$env_file"; then
    if [[ ! -e "$backup_file" ]]; then cp -a "$env_file" "$backup_file"; fi
    sed -i -E '/^(Pulling|Pulled|Creating|Created|Starting|Started|Recreating|Recreated|Stopping|Stopped|Removing|Removed|Downloading|Extracting|Waiting|Verifying Checksum|Download complete|Pull complete|Already exists)$/d' "$env_file"
    echo "Removed standalone Docker Compose progress noise from $env_file (original preserved at $backup_file)."
  fi

  # Do not source arbitrary output or malformed lines from a VPS environment
  # file. Fail with a line number before executing anything unexpected.
  line_number=0
  while IFS= read -r line || [[ -n "$line" ]]; do
    line_number=$((line_number + 1))
    [[ -z "$line" || "$line" =~ ^[[:space:]]*# ]] && continue
    if [[ ! "$line" =~ ^[A-Za-z_][A-Za-z0-9_]*= ]]; then
      echo "::error::Unsafe/malformed environment entry in $env_file at line $line_number; refusing to source it."
      return 1
    fi
  done < "$env_file"
}
if [[ ! -f "$BASE_ENV" ]]; then
  POSTGRES_PASSWORD="$(openssl rand -hex 32)"
  TESTAGRAM_APP_PASSWORD="$(openssl rand -hex 32)"
  MINIO_ROOT_PASSWORD="$(openssl rand -hex 32)"
  MINIO_MEDIA_SECRET_KEY="$(openssl rand -hex 32)"
  VPS_INTERNAL_TOKEN="$(openssl rand -hex 32)"
  VPS_NODE_BOOTSTRAP_TOKEN="$(openssl rand -hex 32)"
  ALGORITHM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
  FEDERATION_INGRESS_TOKEN="$(openssl rand -hex 32)"
  FEDERATION_INTERNAL_TOKEN="$FEDERATION_INGRESS_TOKEN"
  FEDERATION_BACKEND_INTERNAL_TOKEN="${FEDERATION_BACKEND_INTERNAL_TOKEN:-$(openssl rand -hex 32)}"
  ADMIN_SESSION_KEY="$(openssl rand -hex 32)"
  GRAFANA_ADMIN_PASSWORD="$(openssl rand -hex 24)"
  cat > "$BASE_ENV" <<EOF
POSTGRES_DB=testagram
POSTGRES_USER=testagram
POSTGRES_PASSWORD=$POSTGRES_PASSWORD
TESTAGRAM_APP_PASSWORD=$TESTAGRAM_APP_PASSWORD
DB_MAX_CONNS=20
VPS_INTERNAL_TOKEN=$VPS_INTERNAL_TOKEN
VPS_NODE_BOOTSTRAP_TOKEN=$VPS_NODE_BOOTSTRAP_TOKEN
VPS_ALLOWED_WORKLOAD_IMAGES=
TESTAGRAM_BASE_DOMAIN=
TESTAGRAM_DOMAIN=
TESTAGRAM_PUBLIC_ORIGIN_IP=
TESTAGRAM_DOMAIN_TARGETS=
MINIO_ROOT_USER=testagram-admin
MINIO_ROOT_PASSWORD=$MINIO_ROOT_PASSWORD
MINIO_BUCKET=testagram-private-media
PUBLIC_MEDIA_BUCKET=testagram-public-media
MINIO_MEDIA_ACCESS_KEY=testagram-media-api
MINIO_MEDIA_SECRET_KEY=$MINIO_MEDIA_SECRET_KEY
VIRTUAL_STORAGE_ENABLED=true
MEDIA_REPLICATION_ENABLED=false
TESTAGRAM_TERMS_VERSION=${TESTAGRAM_TERMS_VERSION:-2026-11-28}
TESTAGRAM_PRIVACY_VERSION=${TESTAGRAM_PRIVACY_VERSION:-2026-11-28}
CLOUDFLARE_R2_ENDPOINT=
CLOUDFLARE_R2_REGION=auto
CLOUDFLARE_R2_BUCKET=
CLOUDFLARE_R2_PRIVATE_BUCKET=
CLOUDFLARE_R2_PUBLIC_BUCKET=
CLOUDFLARE_R2_ACCESS_KEY_ID=
CLOUDFLARE_R2_SECRET_ACCESS_KEY=
B2_S3_ENDPOINT=
B2_S3_REGION=
B2_S3_BUCKET=
B2_S3_PRIVATE_BUCKET=
B2_S3_PUBLIC_BUCKET=
B2_S3_ACCESS_KEY_ID=
B2_S3_SECRET_ACCESS_KEY=
TESTAGRAM_AUTH_JWT_SECRET=${TESTAGRAM_AUTH_JWT_SECRET:-}
AUTH_PUBLIC_BASE_URL=$AUTH_PUBLIC_BASE_URL
TESTAGRAM_MAIL_ENCRYPTION_KEY=
ALGORITHM_URL=http://algorithm:8092
ALGORITHM_INTERNAL_TOKEN=$ALGORITHM_INTERNAL_TOKEN
FEDERATION_INTERNAL_URL=http://federation:8081
FEDERATION_INGRESS_TOKEN=$FEDERATION_INGRESS_TOKEN
FEDERATION_INTERNAL_TOKEN=$FEDERATION_INTERNAL_TOKEN
FEDERATION_BACKEND_INTERNAL_TOKEN=$FEDERATION_BACKEND_INTERNAL_TOKEN
MEDIA_S3_ENDPOINT=
MEDIA_S3_SIGNING_HOST=
MEDIA_S3_ACCESS_KEY=
MEDIA_S3_SECRET_KEY=
MEDIA_S3_REGION=us-east-1
MEDIA_PRIVATE_BUCKET=testagram-private-media
MEDIA_PUBLIC_BUCKET=testagram-public-media
MINIO_PUBLIC_ENDPOINT=http://object-storage:9000
MEDIA_PUBLIC_BASE_URL=https://media.testagram.site/testagram-public-media
MINIO_REGION=us-east-1
ALLOWED_ORIGINS=https://testagram.site,https://www.testagram.site
API_DOMAIN=api.testagram.site
MEDIA_DOMAIN=media.testagram.site
ACME_EMAIL=ops@testagram.site
ADMIN_DOMAIN=ops.testagram.site
ADMIN_PUBLIC_URL=https://ops.testagram.site
ADMIN_SESSION_KEY=$ADMIN_SESSION_KEY
ADMIN_COOKIE_SECURE=true
GRAFANA_URL=http://127.0.0.1:3000
GRAFANA_ADMIN_USER=testagram-ops
GRAFANA_ADMIN_PASSWORD=$GRAFANA_ADMIN_PASSWORD
ALERTMANAGER_WEBHOOK_URL=
MEDIA_USER_QUOTA_BYTES=2147483648
MEDIA_MODERATION_TOKEN=
EOF
  chmod 600 "$BASE_ENV"
fi
normalize_env_file "$BASE_ENV"
chmod 600 "$BASE_ENV"

# Keep the two Federation directions independently keyed, including on existing VPS installs.
read_env_value() { sed -n "s/^$1=//p" "$BASE_ENV" | tail -n 1; }
# Escape provider-secret metacharacters before using sed to update .env values.
write_env_value() {
  local key="$1" value="$2" escaped_value
  # GitHub Actions variables/secrets can contain CRLF copied from terminals.
  # A literal carriage return in .env breaks shell parsing and aborts deployment.
  # .env values are single-line by contract, so strip both line-ending bytes
  # before escaping and writing them; never let a value inject another setting.
  # Treat deployment values as single-line shell/.env data. GitHub Actions
  # secrets and variables are occasionally pasted with surrounding whitespace;
  # retaining it creates invalid assignments when this file is sourced (for
  # example, TESTAGRAM_WEBAUTHN_RPID= ops.testagram.site executes the hostname).
  # Trim only the edges; preserve internal characters and never log the value.
  value="$(printf '%s' "$value" | tr -d '\r\n' | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')"
  escaped_value="$(printf '%s' "$value" | sed 's/[\\&|]/\\&/g')"
  if grep -q "^${key}=" "$BASE_ENV"; then
    sed -i "s|^${key}=.*|${key}=${escaped_value}|" "$BASE_ENV"
  else
    printf '%s=%s\n' "$key" "$value" >> "$BASE_ENV"
  fi
}
# Generate Testagram-owned DKIM material on the VPS. The private key never
# enters GitHub Actions, the .env file, or a third-party mail provider.
MAIL_KEY_DIR="$ROOT/mail-keys"
sudo mkdir -p "$MAIL_KEY_DIR"
sudo chmod 700 "$MAIL_KEY_DIR"
if ! sudo test -s "$MAIL_KEY_DIR/dkim-private.pem"; then
  sudo openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$MAIL_KEY_DIR/dkim-private.pem"
fi
# The Go image runs as uid/gid 100; grant only that runtime identity access.
sudo chown 100:100 "$MAIL_KEY_DIR" "$MAIL_KEY_DIR/dkim-private.pem"
sudo chmod 700 "$MAIL_KEY_DIR"
sudo chmod 600 "$MAIL_KEY_DIR/dkim-private.pem"
MAIL_TLS_DIR="$ROOT/mail-tls"
sudo mkdir -p "$MAIL_TLS_DIR"
sudo chown 100:100 "$MAIL_TLS_DIR"
sudo chmod 700 "$MAIL_TLS_DIR"
if sudo test -s "$MAIL_TLS_DIR/fullchain.pem" && sudo test -s "$MAIL_TLS_DIR/privkey.pem"; then
  sudo chown 100:100 "$MAIL_TLS_DIR/fullchain.pem" "$MAIL_TLS_DIR/privkey.pem"
  sudo chmod 600 "$MAIL_TLS_DIR/fullchain.pem" "$MAIL_TLS_DIR/privkey.pem"
  write_env_value TESTAGRAM_MAIL_TLS_CERT_FILE "/run/testagram-mail-tls/fullchain.pem"
  write_env_value TESTAGRAM_MAIL_TLS_KEY_FILE "/run/testagram-mail-tls/privkey.pem"
else
  write_env_value TESTAGRAM_MAIL_TLS_CERT_FILE ""
  write_env_value TESTAGRAM_MAIL_TLS_KEY_FILE ""
  echo "Inbound SMTP STARTTLS is disabled until a valid mail.testagram.site certificate is installed in $MAIL_TLS_DIR."
fi
write_env_value TESTAGRAM_DKIM_PRIVATE_KEY_FILE "/run/testagram-mail/dkim-private.pem"
write_env_value TESTAGRAM_DKIM_SELECTOR "tg2026"
write_env_value TESTAGRAM_MAIL_BOUNCE_LISTEN_ADDR ""
DKIM_PUBLIC_KEY="$(sudo openssl pkey -in "$MAIL_KEY_DIR/dkim-private.pem" -pubout -outform DER | base64 -w0)"
MAIL_DNS_READY=false
if [[ "$MAIL_EGRESS_READY" == "true" ]]; then
  if TESTAGRAM_MAIL_EGRESS_IPV4="$TESTAGRAM_MAIL_EGRESS_IPV4" DKIM_PUBLIC_KEY="$DKIM_PUBLIC_KEY" CLOUDFLARE_API_TOKEN="$CLOUDFLARE_API_TOKEN" bash "$BACKEND/scripts/reconcile-instabox-native-mail-dns.sh"; then
    MAIL_DNS_READY=true
    echo "Native mail DNS identity reconciled against the verified InstaBox egress address."
  else
    echo "::warning::Native mail DNS reconciliation failed. Core deployment continues with native mail disabled."
  fi
else
  echo "Skipping native mail DNS changes because public SMTP egress identity has not been accepted."
fi
# The edge proxy token must match the Cloudflare API Worker credential. Never
# generate a replacement here: a mismatch would make the canonical API route fail closed.
write_env_value EDGE_PROXY_SHARED_TOKEN "$EDGE_PROXY_SHARED_TOKEN"
write_env_value TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN"
if [[ -n "$DEPLOY_WEB_IMAGE" ]]; then write_env_value TESTAGRAM_WEB_IMAGE "$DEPLOY_WEB_IMAGE"; fi
# Preserve Data Centre-only provider inputs before the Backend .env is scrubbed.
DC_B2_S3_ENDPOINT="${B2_S3_ENDPOINT:-}"
DC_B2_S3_REGION="${B2_S3_REGION:-}"
DC_B2_S3_BUCKET="${B2_S3_BUCKET:-}"
DC_B2_S3_ACCESS_KEY_ID="${B2_S3_ACCESS_KEY_ID:-}"
DC_B2_S3_SECRET_ACCESS_KEY="${B2_S3_SECRET_ACCESS_KEY:-}"
DC_B2_S3_ACCESS_KEY_ID="$(printf '%s' "$DC_B2_S3_ACCESS_KEY_ID" | tr -d '\r\n[:space:]')"
DC_B2_S3_SECRET_ACCESS_KEY="$(printf '%s' "$DC_B2_S3_SECRET_ACCESS_KEY" | tr -d '\r\n[:space:]')"
DC_R2_ENDPOINT="${CLOUDFLARE_R2_ENDPOINT:-}"
DC_R2_REGION="${CLOUDFLARE_R2_REGION:-auto}"
DC_R2_BUCKET="${CLOUDFLARE_R2_BUCKET:-}"
DC_R2_ACCESS_KEY_ID="${CLOUDFLARE_R2_ACCESS_KEY_ID:-}"
DC_R2_SECRET_ACCESS_KEY="${CLOUDFLARE_R2_SECRET_ACCESS_KEY:-}"
DC_R2_METADATA_BUCKET="${CLOUDFLARE_R2_METADATA_BUCKET:-}"
DC_MEDIA_PROFILE_ENABLED="${DATA_CENTRE_MEDIA_ENABLED:-false}"
DC_FRESH_MEDIA_ENABLED="${FRESH_MEDIA_ENABLED:-false}"
ensure_random_secret() {
  local key="$1" value
  value="$(read_env_value "$key")"
  if [[ "$value" == REPLACE_WITH_* || ! "$value" =~ ^[A-Za-z0-9_-]{32,}$ ]]; then
    value="$(openssl rand -hex 32)"
    write_env_value "$key" "$value"
  fi
  printf -v "$key" '%s' "$value"
}
ensure_random_secret FEDERATION_INGRESS_TOKEN
# Native mail secrets are generated and persisted on InstaBox; no SMTP-provider credentials are used.
# The existing encryption key protects queued payloads and is HKDF-separated for inbound bounce HMAC; VERP signs bounce tokens.
# Keep VERP stable until every outstanding return-path token has expired.
ensure_hex_secret() {
  local key="$1" value
  value="$(read_env_value "$key")"
  if [[ ! "$value" =~ ^[A-Fa-f0-9]{64}$ ]]; then
    value="$(openssl rand -hex 32)"
    write_env_value "$key" "$value"
  fi
  printf -v "$key" '%s' "$value"
}
ensure_hex_secret TESTAGRAM_MAIL_ENCRYPTION_KEY
ensure_hex_secret TESTAGRAM_MAIL_VERP_KEY
TESTAGRAM_MAIL_BOUNCE_INGRESS_KEY="$(python3 - "$TESTAGRAM_MAIL_ENCRYPTION_KEY" <<'PY'
import hashlib, hmac, sys
master = bytes.fromhex(sys.argv[1])
salt = b"Testagram native mail key separation v1"
info = b"bounce-ingress-hmac-sha256"
prk = hmac.new(salt, master, hashlib.sha256).digest()
okm = hmac.new(prk, info + b"\x01", hashlib.sha256).digest()
print(okm.hex())
PY
)"
# Purge obsolete external mail-provider credentials from older VPS .env files.
sed -i '/^MAILJET_/d; /^AUTH_FROM_EMAIL=/d; /^TESTAGRAM_MAIL_FROM=/d' "$BASE_ENV"
# Identity-application evidence is owned by the private Data Centre media service.
# Backend-local object storage is not an evidence fallback. This restriction
# applies only to evidence-based identity applications; it does not gate the
# independent native /api/auth/signup + email verification account flow.
write_env_value AUTH_PUBLIC_BASE_URL "$AUTH_PUBLIC_BASE_URL"
for key in TESTAGRAM_AUTH_JWT_SECRET TESTAGRAM_WEBAUTHN_READINESS_TOKEN TESTAGRAM_WEBAUTHN_RPID TESTAGRAM_WEBAUTHN_ORIGINS; do
  value="${!key:-}"
  if [[ -n "$value" ]]; then write_env_value "$key" "$value"; fi
done
# Remove obsolete Cloudflare Email Sending credentials from the VPS environment.
write_env_value CLOUDFLARE_EMAIL_ACCOUNT_ID ""
write_env_value CLOUDFLARE_EMAIL_API_TOKEN ""
write_env_value VIRTUAL_STORAGE_ENABLED true
# Remove the retired R2 identity bucket setting from older VPS environments.
write_env_value CLOUDFLARE_R2_IDENTITY_EVIDENCE_PRIVATE_BUCKET ""
write_env_value IDENTITY_EVIDENCE_PRIVATE_BUCKET ""
write_env_value B2_S3_IDENTITY_EVIDENCE_PRIVATE_BUCKET ""
write_env_value CLOUDFLARE_R2_METADATA_BUCKET "$DC_R2_METADATA_BUCKET"
write_env_value TESTAGRAM_TERMS_VERSION "$TESTAGRAM_TERMS_VERSION"
write_env_value TESTAGRAM_PRIVACY_VERSION "$TESTAGRAM_PRIVACY_VERSION"
write_env_value TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED "$TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED"
write_env_value TESTAGRAM_STAFF_WEBAUTHN_ENROLLMENT_ENABLED "$TESTAGRAM_STAFF_WEBAUTHN_ENROLLMENT_ENABLED"
if [[ -z "$(read_env_value MEDIA_REPLICATION_ENABLED)" ]]; then write_env_value MEDIA_REPLICATION_ENABLED false; fi
# The Backend three-provider replicator has its own explicit activation
# switch; credentials are copied only when that switch is true.
write_env_value MEDIA_REPLICATION_ENABLED "$MEDIA_REPLICATION_ENABLED"
if [[ "$(read_env_value MEDIA_REPLICATION_ENABLED)" == "true" ]]; then
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_PRIVATE_BUCKET B2_S3_PUBLIC_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_PRIVATE_BUCKET CLOUDFLARE_R2_PUBLIC_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY; do
    value="${!key:-}"
    if [[ -n "$value" ]]; then write_env_value "$key" "$value"; fi
  done
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_PRIVATE_BUCKET B2_S3_PUBLIC_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_PRIVATE_BUCKET CLOUDFLARE_R2_PUBLIC_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY; do
    if [[ -z "$(read_env_value "$key")" ]]; then
      echo "::error::MEDIA_REPLICATION_ENABLED=true requires complete B2/R2 settings; missing $key (value redacted)."
      exit 1
    fi
  done
  [[ "$(read_env_value B2_S3_ENDPOINT)" == https://* && "$(read_env_value CLOUDFLARE_R2_ENDPOINT)" == https://* ]] || {
    echo "::error::B2 and R2 replication endpoints must use HTTPS."
    exit 1
  }
  [[ "$(read_env_value B2_S3_PRIVATE_BUCKET)" != "$(read_env_value B2_S3_PUBLIC_BUCKET)" ]] || {
    echo "::error::B2 private and public buckets must be distinct."
    exit 1
  }
  [[ "$(read_env_value CLOUDFLARE_R2_PRIVATE_BUCKET)" != "$(read_env_value CLOUDFLARE_R2_PUBLIC_BUCKET)" ]] || {
    echo "::error::R2 private and public buckets must be distinct."
    exit 1
  }
else
  # Do not leave old provider credentials mounted in the Backend
  # container after replication is disabled.
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_PRIVATE_BUCKET B2_S3_PUBLIC_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_PRIVATE_BUCKET CLOUDFLARE_R2_PUBLIC_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY; do
    write_env_value "$key" ""
  done
fi
ensure_random_secret CDN_ORIGIN_AUTH_TOKEN
ensure_random_secret CDN_MEDIA_ASSERTION_SECRET
ensure_random_secret CDN_PURGE_TOKEN
MINIO_METADATA_ACCESS_KEY="$(read_env_value MINIO_METADATA_ACCESS_KEY)"
if [[ ! "$MINIO_METADATA_ACCESS_KEY" =~ ^[A-Za-z0-9_-]{3,20}$ ]]; then
  MINIO_METADATA_ACCESS_KEY=testagram-metadata
  write_env_value MINIO_METADATA_ACCESS_KEY "$MINIO_METADATA_ACCESS_KEY"
fi
ensure_random_secret MINIO_METADATA_SECRET_KEY
MINIO_METADATA_BUCKET="$(read_env_value MINIO_METADATA_BUCKET)"
if [[ -z "$MINIO_METADATA_BUCKET" ]]; then
  MINIO_METADATA_BUCKET=testagram-media-metadata
  write_env_value MINIO_METADATA_BUCKET "$MINIO_METADATA_BUCKET"
fi
if [[ -n "$DC_R2_BUCKET" && "$DC_R2_METADATA_BUCKET" == "$DC_R2_BUCKET" ]]; then
  echo "::error::R2 media and metadata buckets must be distinct."
  exit 1
fi
if [[ "$CDN_ORIGIN_AUTH_TOKEN" == "$CDN_MEDIA_ASSERTION_SECRET" || "$CDN_ORIGIN_AUTH_TOKEN" == "$CDN_PURGE_TOKEN" || "$CDN_MEDIA_ASSERTION_SECRET" == "$CDN_PURGE_TOKEN" ]]; then echo "CDN origin, viewer-assertion and purge credentials must be distinct" >&2; exit 1; fi
# The repository secret is the source of truth for standard Backend -> Federation reads.
if [[ -n "${FEDERATION_BACKEND_INTERNAL_TOKEN:-}" ]]; then
  write_env_value FEDERATION_BACKEND_INTERNAL_TOKEN "$FEDERATION_BACKEND_INTERNAL_TOKEN"
fi
ensure_random_secret FEDERATION_BACKEND_INTERNAL_TOKEN
if [[ "$FEDERATION_INGRESS_TOKEN" == "$FEDERATION_BACKEND_INTERNAL_TOKEN" ]]; then
  echo "::error::FEDERATION_BACKEND_INTERNAL_TOKEN must be distinct from FEDERATION_INGRESS_TOKEN."
  exit 1
fi
FEDERATION_INTERNAL_TOKEN="$FEDERATION_INGRESS_TOKEN"
write_env_value FEDERATION_INTERNAL_TOKEN "$FEDERATION_INTERNAL_TOKEN"
TESTAGRAM_CDN_IMAGE="$(resolve_cdn_image ghcr.io/trendyzima/testagram-edge)"
write_env_value TESTAGRAM_CDN_IMAGE "$TESTAGRAM_CDN_IMAGE"
# Preserve the exact immutable image selected by the protected deployment
# workflow. For a recovery run without an override, retain only the previously
# pinned digest from .env; never replace it with a baked-in historical image.
TESTAGRAM_WEB_IMAGE="${DEPLOY_WEB_IMAGE:-}"
if [[ ! "$TESTAGRAM_WEB_IMAGE" =~ ^ghcr\.io/trendyzima/testagram-web@sha256:[a-f0-9]{64}$ ]]; then
  echo "::error::Flutter web release must be supplied as an immutable GHCR digest."
  exit 1
fi
write_env_value TESTAGRAM_WEB_IMAGE "$TESTAGRAM_WEB_IMAGE"
if [[ -z "$(read_env_value CDN_MEDIA_BASE_URL)" ]]; then write_env_value CDN_MEDIA_BASE_URL "https://media.testagram.site"; fi
CDN_MEDIA_BASE_URL="$(read_env_value CDN_MEDIA_BASE_URL)"
if [[ "$CDN_MEDIA_BASE_URL" != https://* ]]; then
  echo "::error::CDN_MEDIA_BASE_URL must be HTTPS; refusing an insecure public media origin."
  exit 1
fi
sed -i '/^TESTAGRAM_AUTH_PROVIDER=/d' "$BASE_ENV"
TESTAGRAM_APP_PASSWORD="$(read_env_value TESTAGRAM_APP_PASSWORD)"
if [[ ! "$TESTAGRAM_APP_PASSWORD" =~ ^[A-Fa-f0-9]{64}$ ]]; then
  TESTAGRAM_APP_PASSWORD="$(openssl rand -hex 32)"
  write_env_value TESTAGRAM_APP_PASSWORD "$TESTAGRAM_APP_PASSWORD"
fi
set -a
# shellcheck disable=SC1090
source "$BASE_ENV"
set +a
# Restore the Data Centre-only provider inputs in memory after reading Backend .env.
B2_S3_ENDPOINT="$DC_B2_S3_ENDPOINT"; B2_S3_REGION="$DC_B2_S3_REGION"; B2_S3_BUCKET="$DC_B2_S3_BUCKET"
B2_S3_ACCESS_KEY_ID="$DC_B2_S3_ACCESS_KEY_ID"; B2_S3_SECRET_ACCESS_KEY="$DC_B2_S3_SECRET_ACCESS_KEY"
CLOUDFLARE_R2_ENDPOINT="$DC_R2_ENDPOINT"; CLOUDFLARE_R2_REGION="$DC_R2_REGION"; CLOUDFLARE_R2_BUCKET="$DC_R2_BUCKET"
CLOUDFLARE_R2_ACCESS_KEY_ID="$DC_R2_ACCESS_KEY_ID"; CLOUDFLARE_R2_SECRET_ACCESS_KEY="$DC_R2_SECRET_ACCESS_KEY"; CLOUDFLARE_R2_METADATA_BUCKET="$DC_R2_METADATA_BUCKET"
DATA_CENTRE_MEDIA_ENABLED="$DC_MEDIA_PROFILE_ENABLED"; FRESH_MEDIA_ENABLED="$DC_FRESH_MEDIA_ENABLED"
export -n B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY CLOUDFLARE_R2_METADATA_BUCKET MINIO_METADATA_ACCESS_KEY MINIO_METADATA_SECRET_KEY

# Staff identity review and account authentication are Testagram-native. No external identity-provider credentials are required.
# No third-party AI vendor is part of Testagram deployment. The Backend
# retains its own fail-closed publishing behavior when moderation is unavailable.
echo "No external AI moderation provider is configured; protected publishing remains fail-closed."

# Pull the Flutter web release and immediately pin its resolved registry digest.
# The GHCR package must be public or the host must have a read-only registry login.
web_image_ref="$(read_env_value TESTAGRAM_WEB_IMAGE)"
if [[ -z "$web_image_ref" ]]; then
  echo "::error::TESTAGRAM_WEB_IMAGE is missing from the protected deployment environment."
  exit 1
fi
sudo docker pull --platform linux/amd64 "$web_image_ref"
web_image_digest="$(sudo docker image inspect --format='{{index .RepoDigests 0}}' "$web_image_ref")"
if [[ "$web_image_digest" != "$web_image_ref" || ! "$web_image_digest" =~ ^ghcr\.io/trendyzima/testagram-web@sha256:[a-f0-9]{64}$ ]]; then
  echo "::error::Flutter web image did not resolve to the exact reviewed immutable GHCR digest."
  exit 1
fi
write_env_value TESTAGRAM_WEB_IMAGE "$web_image_digest"
TESTAGRAM_WEB_IMAGE="$web_image_digest"
export TESTAGRAM_WEB_IMAGE
# Fail closed: the API may start before the Cloudflare bounce Worker is ready,
# but the outbox sender must remain paused until the inbound route is verified.
write_env_value TESTAGRAM_MAIL_DELIVERY_ENABLED false
TESTAGRAM_MAIL_DELIVERY_ENABLED=false
export TESTAGRAM_MAIL_DELIVERY_ENABLED

echo "Starting PostgreSQL, MinIO, Flutter web and the native Go API with outbound mail paused..."
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" config -q
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" run --rm --no-deps caddy caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile
host_arch="$(uname -m)"; case "$host_arch" in x86_64|amd64) ;; *) echo "InstaBox host architecture $host_arch is not supported by the pinned linux/amd64 CDN image" >&2; exit 1 ;; esac; sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d postgres
# A successful "docker compose up -d" only means the container was started;
# PostgreSQL may still be initializing or replaying WAL. Do not invoke the
# migration preflight until the database is accepting authenticated queries.
postgres_ready=false
for attempt in $(seq 1 60); do
  if sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T postgres \
    sh -ec 'pg_isready -U "$POSTGRES_USER" -d "$POSTGRES_DB"' >/dev/null 2>&1; then
    postgres_ready=true
    break
  fi
  sleep 2
done
if [[ "$postgres_ready" != "true" ]]; then
  echo "::error::PostgreSQL did not become ready within 120 seconds; migrations and application rollout are blocked."
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps postgres
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=120 postgres
  exit 1
fi
echo "PostgreSQL is accepting authenticated connections; checking the least-privilege Backend runtime role."
runtime_role_ready="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T postgres psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atqc "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='testagram_app' AND rolcanlogin AND NOT rolsuper AND NOT rolbypassrls AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolinherit) AND NOT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind IN ('r','p') AND c.relrowsecurity AND n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg_toast%' AND n.nspname NOT LIKE 'pg_temp_%' AND NOT EXISTS (SELECT 1 FROM pg_policies p WHERE p.schemaname=n.nspname AND p.tablename=c.relname AND p.roles @> ARRAY['testagram_app']::name[]))")"
if [[ "$runtime_role_ready" != "t" ]]; then
  echo "::error::The existing PostgreSQL volume is missing the verified testagram_app runtime role or one or more Backend RLS policies. Run deploy/self-hosted/apply-runtime-migrations.sh with its backup and explicit confirmation before restarting services."
  exit 1
fi
app_login_ready="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T postgres env PGPASSWORD="$TESTAGRAM_APP_PASSWORD" psql -h 127.0.0.1 -U testagram_app -d "$POSTGRES_DB" -Atqc "SELECT 1")"
if [[ "$app_login_ready" != "1" ]]; then
  echo "::error::testagram_app cannot authenticate with TESTAGRAM_APP_PASSWORD. Run the backup-first runtime migration to synchronize the role secret before deployment."
  exit 1
fi
echo "Least-privilege testagram_app login and RLS policy coverage verified."
# Existing PostgreSQL volumes do not replay initdb mounts. The shared
# preflight skips a complete schema, otherwise it fails closed unless the
# workflow carries explicit approval. The helper takes and fully restore-tests
# a backup before applying any additive identity migrations.
sudo env \
  CONFIRM_NATIVE_IDENTITY_MIGRATIONS="${CONFIRM_NATIVE_IDENTITY_MIGRATIONS:-}" \
  COMPOSE_FILE="$BASE_COMPOSE" ENV_FILE="$BASE_ENV" BACKUP_DIR="$ROOT/backups" \
  bash "$BACKEND/deploy/self-hosted/apply-native-identity-migrations.sh"
# Rich profile columns are additive and independently gated. Existing PostgreSQL
# volumes do not replay initdb mounts, so apply only after a verified backup.
sudo env \
  CONFIRM_RICH_PROFILE_MIGRATION="${CONFIRM_RICH_PROFILE_MIGRATION:-}" \
  COMPOSE_FILE="$BASE_COMPOSE" ENV_FILE="$BASE_ENV" BACKUP_DIR="$ROOT/backups" \
  bash "$BACKEND/deploy/self-hosted/apply-rich-profile-migration.sh"
# Build the Backend once, capture its immutable local image ID, and deploy that exact image.
sudo env TESTAGRAM_BUILD_REVISION="$TESTAGRAM_BUILD_REVISION" docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" build api admin-console
api_image_ref="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" config --format json | jq -r '.services.api.image // empty')"
if [[ -z "$api_image_ref" ]]; then
  echo "::error::Backend Compose service has no explicit image reference; refusing an unverifiable deployment."
  exit 1
fi
api_expected_image_id="$(sudo docker image inspect --format '{{.Id}}' "$api_image_ref" 2>/dev/null || true)"
if [[ ! "$api_expected_image_id" =~ ^sha256:[a-f0-9]{64}$ ]]; then
  echo "::error::Backend build did not produce a verifiable immutable image ID for $api_image_ref."
  exit 1
fi
api_image_revision="$(sudo docker image inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$api_image_ref")"
if [[ "$api_image_revision" != "$TESTAGRAM_BACKEND_REVISION" ]]; then
  echo "::error::Backend image label revision $api_image_revision does not match source $TESTAGRAM_BACKEND_REVISION."
  exit 1
fi
echo "Built Backend image $api_image_ref with immutable ID $api_expected_image_id and source revision $api_image_revision."
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d --force-recreate object-storage object-init api admin-console flutter-web caddy
api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
if [[ -z "$api_container" ]]; then
  echo "::error::Backend API container was not created after deployment."
  exit 1
fi
api_actual_image_id="$(sudo docker inspect --format '{{.Image}}' "$api_container")"
if [[ "$api_actual_image_id" != "$api_expected_image_id" ]]; then
  echo "::error::Running Backend container does not match the image built for this release."
  echo "Expected image ID: $api_expected_image_id"
  echo "Running image ID: $api_actual_image_id"
  exit 1
fi
echo "Verified running Backend immutable image ID: $api_actual_image_id."

# Verify the application binary itself reports the exact source revision that
# this deployment checked out and supplied as a Docker build argument.
api_probe_dir="$(mktemp -d)"
if ! curl --silent --show-error --fail --connect-timeout 5 --max-time 15 \
  -D "$api_probe_dir/headers" -o "$api_probe_dir/body" \
  http://127.0.0.1:8080/healthz; then
  echo "::error::The deployed Backend revision endpoint is not reachable."
  rm -rf "$api_probe_dir"
  exit 1
fi
if ! jq -e --arg revision "$TESTAGRAM_BACKEND_REVISION" \
  '.ok == true and .service == "testagram-api" and .revision == $revision' \
  "$api_probe_dir/body" >/dev/null || \
  ! grep -Eiq "^x-testagram-revision:[[:space:]]*$TESTAGRAM_BACKEND_REVISION[[:space:]]*$" "$api_probe_dir/headers"; then
  echo "::error::Running Backend binary revision does not match the checked-out release source."
  cat "$api_probe_dir/body"
  rm -rf "$api_probe_dir"
  exit 1
fi
rm -rf "$api_probe_dir"
echo "Backend release provenance: revision=$TESTAGRAM_BACKEND_REVISION image_id=$api_actual_image_id"

echo "Verifying the self-hosted Flutter web origin..."
web_ready=false
for attempt in $(seq 1 24); do
  if sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T flutter-web wget -q -O - http://127.0.0.1:8080/healthz | grep -Fq '"service":"testagram-web"'; then
    web_ready=true
    break
  fi
  sleep 5
done
if [[ "$web_ready" != "true" ]]; then
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=100 flutter-web caddy
  exit 1
fi
web_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q flutter-web)"
web_actual_ref="$(sudo docker inspect --format '{{.Config.Image}}' "$web_container")"
web_actual_image_id="$(sudo docker inspect --format '{{.Image}}' "$web_container")"
web_actual_digests="$(sudo docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$web_actual_image_id")"
if [[ "$web_actual_ref" != "$TESTAGRAM_WEB_IMAGE" ]] || ! grep -Fqx -- "$TESTAGRAM_WEB_IMAGE" <<<"$web_actual_digests"; then
  echo "::error::Flutter web container is not running the exact reviewed image digest."
  echo "Configured reference: $web_actual_ref"
  echo "Expected digest reference: $TESTAGRAM_WEB_IMAGE"
  exit 1
fi
echo "Verified Flutter web immutable image digest: ${TESTAGRAM_WEB_IMAGE##*@}"

echo "Pulling the immutable Go CDN image and starting the private Backend-origin edge..."
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" pull media-cache
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d --force-recreate media-cache
cdn_ready=false
for attempt in $(seq 1 36); do
  if sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T media-cache /app/healthcheck; then
    cdn_ready=true
    break
  fi
  sleep 5
done
if [[ "$cdn_ready" != "true" ]]; then
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=100 media-cache api
  exit 1
fi

echo "Waiting for Backend readiness..."
backend_ready=false
for attempt in $(seq 1 60); do
  if sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T api wget -q -O /dev/null http://127.0.0.1:8082/readyz; then
    backend_ready=true
    break
  fi
  sleep 5
done
if [[ "$backend_ready" != "true" ]]; then
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=100 postgres api object-storage object-init
  exit 1
fi

api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
api_actual_image_id="$(sudo docker inspect --format '{{.Image}}' "$api_container")"
if [[ "$api_actual_image_id" != "$api_expected_image_id" ]]; then
  echo "::error::Backend container is not running the exact image built for this deployment."
  echo "Expected Backend image ID: $api_expected_image_id"
  echo "Running Backend image ID: $api_actual_image_id"
  exit 1
fi
echo "Verified Backend running immutable image ID: $api_actual_image_id"

if ! curl -fsS http://127.0.0.1:9000/minio/health/live >/dev/null; then
  echo "MinIO is healthy inside Docker but its host loopback port is not reachable" >&2
  sudo docker ps -a
  exit 1
fi
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" run --rm --no-deps object-init

echo "Preparing the Data Centre overlay and shared PostgreSQL migrations..."
DC_ENV="$DATACENTRE/backend/.env"
mkdir -p "$DATACENTRE/backend"
FEDERATION_DATABASE_URL=""
# Pin the exact immutable GHCR manifest digests produced by the latest
# successful main-branch image workflows in their owning repositories.
TESTAGRAM_ALGORITHM_IMAGE="ghcr.io/trendyzima/testagram-feed@sha256:6db5714bf3c10d6fe5507904ad48cb52e25ddf8739f7e1bc243a01fac2bd0ed8"
# Federation NodeInfo 2.1 release built from reviewed source 78e83a411afc8b9f46c687875b3cfd6db6d071b6.
TESTAGRAM_FEDERATION_IMAGE="ghcr.io/trendyzima/testagram-federation@sha256:c3e4b34d1d1e5c77fcf9fae34a7eb5cfcc8f52b56325f05d14a9b45fc4799e38"
if [[ ! -f "$DC_ENV" ]]; then
  cat > "$DC_ENV" <<EOF
DATABASE_URL=postgresql://testagram_app:$TESTAGRAM_APP_PASSWORD@postgres:5432/testagram?sslmode=disable
DATABASE_ADMIN_URL=postgresql://testagram:$POSTGRES_PASSWORD@postgres:5432/testagram?sslmode=disable
TESTAGRAM_NETWORK=testagram-platform
TESTAGRAM_EGRESS_NETWORK=testagram-egress
TESTAGRAM_VIDEO_NETWORK=$TESTAGRAM_VIDEO_NETWORK
TESTAGRAM_ALGORITHM_IMAGE=$TESTAGRAM_ALGORITHM_IMAGE
TESTAGRAM_FEDERATION_IMAGE=$TESTAGRAM_FEDERATION_IMAGE
TESTAGRAM_MEDIA_IMAGE=$TESTAGRAM_MEDIA_IMAGE
TESTAGRAM_VIDEO_IMAGE=$TESTAGRAM_VIDEO_IMAGE
TESTAGRAM_VIDEO_WORKER_IMAGE=$TESTAGRAM_VIDEO_WORKER_IMAGE
ALGORITHM_INTERNAL_TOKEN=$ALGORITHM_INTERNAL_TOKEN
FEDERATION_INTERNAL_TOKEN=$FEDERATION_INTERNAL_TOKEN
FEDERATION_INGRESS_TOKEN=$FEDERATION_INGRESS_TOKEN
FEDERATION_BACKEND_INTERNAL_TOKEN=$FEDERATION_BACKEND_INTERNAL_TOKEN
FEDERATION_DATABASE_NAME=testagram_federation
FEDERATION_DATABASE_URL=$FEDERATION_DATABASE_URL
FEDERATION_INBOX_ACCEPT_ENABLED=false
FEDERATION_PUBLIC_BASE_URL=https://testagram.site
FEDERATION_INSTANCE_DOMAIN=testagram.site
FEDERATION_SERVICE_ACTOR_USERNAME=testagram
FEDERATION_DELIVERY_WORKER_ENABLED=false
FEDERATION_INBOX_WORKER_ENABLED=false
VIDEO_SIGNING_SECRET=$(openssl rand -hex 32)
VIDEO_ACCOUNT_QUOTA_BYTES=21474836480
VIDEO_MIN_FREE_BYTES=2147483648
NOTIFICATION_INTERNAL_TOKEN=$(openssl rand -hex 32)
PLATFORM_INTERNAL_TOKEN=$(openssl rand -hex 32)
TESTAGRAM_STORAGE_ROOT=$ROOT/storage
EOF
  chmod 600 "$DC_ENV"
fi
# Sync both independently generated credentials to the Data Centre overlay even when its .env already exists.
write_dc_env_value() {
  local key="$1" value="$2" escaped_value
  escaped_value="$(printf '%s' "$value" | sed 's/[\\&|]/\\&/g')"
  if grep -q "^${key}=" "$DC_ENV"; then
    sed -i "s|^${key}=.*|${key}=${escaped_value}|" "$DC_ENV"
  else
    printf '%s=%s\n' "$key" "$value" >> "$DC_ENV"
  fi
}

write_dc_env_value TESTAGRAM_VIDEO_NETWORK "$TESTAGRAM_VIDEO_NETWORK"
write_dc_env_value TESTAGRAM_MEDIA_IMAGE "$TESTAGRAM_MEDIA_IMAGE"
write_dc_env_value TESTAGRAM_VIDEO_IMAGE "$TESTAGRAM_VIDEO_IMAGE"
write_dc_env_value TESTAGRAM_VIDEO_WORKER_IMAGE "$TESTAGRAM_VIDEO_WORKER_IMAGE"

read_dc_env_value() {
  sed -n "s/^$1=//p" "$DC_ENV" | tail -n 1
}
# Rotate once during this rollout so no previously pasted or otherwise
# untrusted value can become the platform credential. After the marker is
# committed, preserve the VPS-owned 256-bit value across normal deployments.
# Never print or send the secret to GitHub Actions.
PLATFORM_TOKEN_SYNC_MARKER="$ROOT/.platform-token-sync-v1"
if [[ ! -s "$PLATFORM_TOKEN_SYNC_MARKER" ]]; then
  PLATFORM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
else
  PLATFORM_INTERNAL_TOKEN="$(read_dc_env_value PLATFORM_INTERNAL_TOKEN)"
  if [[ ! "$PLATFORM_INTERNAL_TOKEN" =~ ^[A-Fa-f0-9]{64}$ ]]; then
    PLATFORM_INTERNAL_TOKEN="$(openssl rand -hex 32)"
  fi
fi
write_dc_env_value PLATFORM_INTERNAL_TOKEN "$PLATFORM_INTERNAL_TOKEN"
write_env_value PLATFORM_INTERNAL_TOKEN "$PLATFORM_INTERNAL_TOKEN"
chmod 600 "$DC_ENV" "$BASE_ENV"
if [[ "$(read_dc_env_value PLATFORM_INTERNAL_TOKEN)" != "$(read_env_value PLATFORM_INTERNAL_TOKEN)" ]]; then
  echo "::error::Backend and Data Centre platform credentials did not synchronize."
  exit 1
fi
printf '%s\n' v1 > "$PLATFORM_TOKEN_SYNC_MARKER"
chmod 600 "$PLATFORM_TOKEN_SYNC_MARKER"
write_dc_env_value VPS_MINIO_ENDPOINT "http://object-storage:9000"
write_dc_env_value VPS_MINIO_REGION "us-east-1"
write_dc_env_value VPS_MINIO_METADATA_BUCKET "$MINIO_METADATA_BUCKET"
write_dc_env_value VPS_MINIO_METADATA_ACCESS_KEY_ID "$MINIO_METADATA_ACCESS_KEY"
write_dc_env_value VPS_MINIO_METADATA_SECRET_ACCESS_KEY "$MINIO_METADATA_SECRET_KEY"
write_dc_env_value CLOUDFLARE_R2_METADATA_BUCKET "$DC_R2_METADATA_BUCKET"
write_dc_env_value B2_S3_IDENTITY_EVIDENCE_PRIVATE_BUCKET ""
write_dc_env_value B2_S3_IDENTITY_EVIDENCE_ACCESS_KEY_ID ""
write_dc_env_value B2_S3_IDENTITY_EVIDENCE_SECRET_ACCESS_KEY ""
write_dc_env_value DATA_CENTRE_MEDIA_ENABLED "$DC_MEDIA_PROFILE_ENABLED"
write_dc_env_value FRESH_MEDIA_ENABLED "$DC_FRESH_MEDIA_ENABLED"
# Federation owns a dedicated least-privilege PostgreSQL role in the
# Backend-owned Postgres server. Persist the generated password in the
# protected Data Centre env file so restarts retain the same DSN.
FEDERATION_DATABASE_NAME="$(read_dc_env_value FEDERATION_DATABASE_NAME)"
if [[ ! "$FEDERATION_DATABASE_NAME" =~ ^[A-Za-z0-9_]{1,63}$ ]]; then
  FEDERATION_DATABASE_NAME=testagram_federation
fi
FEDERATION_DATABASE_USER="$(read_dc_env_value FEDERATION_DATABASE_USER)"
if [[ ! "$FEDERATION_DATABASE_USER" =~ ^[A-Za-z_][A-Za-z0-9_]{0,62}$ || "$FEDERATION_DATABASE_USER" == "${POSTGRES_USER:-testagram}" ]]; then
  FEDERATION_DATABASE_USER=testagram_federation
fi
FEDERATION_DATABASE_PASSWORD="$(read_dc_env_value FEDERATION_DATABASE_PASSWORD)"
if [[ ! "$FEDERATION_DATABASE_PASSWORD" =~ ^[A-Fa-f0-9]{64}$ ]]; then
  FEDERATION_DATABASE_PASSWORD="$(openssl rand -hex 32)"
fi
FEDERATION_DATABASE_URL="postgresql://${FEDERATION_DATABASE_USER}:${FEDERATION_DATABASE_PASSWORD}@federation-db:5432/${FEDERATION_DATABASE_NAME}?sslmode=disable"
write_dc_env_value FEDERATION_DATABASE_NAME "$FEDERATION_DATABASE_NAME"
write_dc_env_value FEDERATION_DATABASE_USER "$FEDERATION_DATABASE_USER"
write_dc_env_value FEDERATION_DATABASE_PASSWORD "$FEDERATION_DATABASE_PASSWORD"
write_dc_env_value FEDERATION_DATABASE_URL "$FEDERATION_DATABASE_URL"
# Federation actor IDs and WebFinger documents must use the canonical apex.
write_dc_env_value FEDERATION_PUBLIC_BASE_URL "https://testagram.site"
write_dc_env_value FEDERATION_INSTANCE_DOMAIN "testagram.site"
# Backend and Data Centre user-facing services must validate against the same
# PostgreSQL identities/sessions and the same JWT signing secret.
shared_database_url="postgres://testagram_app:${TESTAGRAM_APP_PASSWORD}@postgres:5432/${POSTGRES_DB:-testagram}?sslmode=disable"
shared_admin_database_url="postgres://${POSTGRES_USER:-testagram}:${POSTGRES_PASSWORD}@postgres:5432/${POSTGRES_DB:-testagram}?sslmode=disable"
write_env_value DATABASE_URL "$shared_database_url"
write_dc_env_value DATABASE_URL "$shared_database_url"
write_dc_env_value DATABASE_ADMIN_URL "$shared_admin_database_url"
write_dc_env_value TESTAGRAM_AUTH_JWT_SECRET "$TESTAGRAM_AUTH_JWT_SECRET"
write_dc_env_value FEDERATION_INTERNAL_TOKEN "$FEDERATION_INTERNAL_TOKEN"
write_dc_env_value FEDERATION_INGRESS_TOKEN "$FEDERATION_INGRESS_TOKEN"
write_dc_env_value FEDERATION_BACKEND_INTERNAL_TOKEN "$FEDERATION_BACKEND_INTERNAL_TOKEN"
write_dc_env_value ALGORITHM_INTERNAL_TOKEN "$ALGORITHM_INTERNAL_TOKEN"
write_dc_env_value FEDERATION_DELIVERY_WORKER_ENABLED false
write_dc_env_value FEDERATION_INBOX_WORKER_ENABLED false
write_dc_env_value FEDERATION_INBOX_ACCEPT_ENABLED false
# Existing Data Centre .env files must receive the reviewed immutable image pins too.
write_dc_env_value TESTAGRAM_ALGORITHM_IMAGE "$TESTAGRAM_ALGORITHM_IMAGE"
write_dc_env_value TESTAGRAM_FEDERATION_IMAGE "$TESTAGRAM_FEDERATION_IMAGE"
# Provider credentials are not copied to the VPS unless the private
# media profile has been explicitly enabled for this deployment.
chmod 600 "$DC_ENV"
normalize_env_file "$DC_ENV"

set -a
# shellcheck disable=SC1090
source "$DC_ENV"
set +a
B2_S3_ENDPOINT="$DC_B2_S3_ENDPOINT"; B2_S3_REGION="$DC_B2_S3_REGION"; B2_S3_BUCKET="$DC_B2_S3_BUCKET"
B2_S3_ACCESS_KEY_ID="$DC_B2_S3_ACCESS_KEY_ID"; B2_S3_SECRET_ACCESS_KEY="$DC_B2_S3_SECRET_ACCESS_KEY"
CLOUDFLARE_R2_ENDPOINT="$DC_R2_ENDPOINT"; CLOUDFLARE_R2_REGION="$DC_R2_REGION"; CLOUDFLARE_R2_BUCKET="$DC_R2_BUCKET"
CLOUDFLARE_R2_ACCESS_KEY_ID="$DC_R2_ACCESS_KEY_ID"; CLOUDFLARE_R2_SECRET_ACCESS_KEY="$DC_R2_SECRET_ACCESS_KEY"; CLOUDFLARE_R2_METADATA_BUCKET="$DC_R2_METADATA_BUCKET"
DATA_CENTRE_MEDIA_ENABLED="$DC_MEDIA_PROFILE_ENABLED"; FRESH_MEDIA_ENABLED="$DC_FRESH_MEDIA_ENABLED"
export -n B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY CLOUDFLARE_R2_METADATA_BUCKET MINIO_METADATA_ACCESS_KEY MINIO_METADATA_SECRET_KEY

# DATA_CENTRE_MEDIA_ENABLED provisions ordinary B2/R2 media and metadata only.
# Identity-evidence storage is independently opt-in and never provisioned here.
media_enabled=false
if [[ "${DATA_CENTRE_MEDIA_ENABLED:-false}" == "true" ]]; then
  media_enabled=true
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_PRIVATE_BUCKET B2_S3_PUBLIC_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_PRIVATE_BUCKET CLOUDFLARE_R2_PUBLIC_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY; do
    value="${!key:-}"
    if [[ -n "$value" ]]; then write_dc_env_value "$key" "$value"; fi
  done
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY CLOUDFLARE_R2_METADATA_BUCKET VPS_MINIO_METADATA_BUCKET VPS_MINIO_METADATA_ACCESS_KEY_ID VPS_MINIO_METADATA_SECRET_ACCESS_KEY; do
    if [[ -z "${!key:-}" ]]; then
      echo "::error::DATA_CENTRE_MEDIA_ENABLED=true requires complete B2/R2/MinIO metadata configuration; missing $key (value redacted)."
      exit 1
    fi
  done
  # Backblaze B2 distinguishes the 12-character accountId from the
  # 25-character applicationKeyId used as the S3 access key ID. Reject an
  # account ID or truncated value before writing provider credentials to VPS.
  # Do not print the identifier or secret into Actions logs.
  [[ "$B2_S3_ACCESS_KEY_ID" =~ ^[A-Za-z0-9]{25}$ ]] || {
    echo "::error::B2_S3_ACCESS_KEY_ID is malformed or truncated; configure the complete Backblaze B2 application key ID (value redacted)."
    exit 1
  }
  [[ -n "$B2_S3_SECRET_ACCESS_KEY" && ${#B2_S3_SECRET_ACCESS_KEY} -ge 20 ]] || {
    echo "::error::B2_S3_SECRET_ACCESS_KEY is missing or too short (value redacted)."
    exit 1
  }
  [[ "$CLOUDFLARE_R2_METADATA_BUCKET" != "$CLOUDFLARE_R2_BUCKET" ]] || { echo "::error::R2 media and metadata buckets must be distinct."; exit 1; }
  [[ "$B2_S3_ENDPOINT" == https://* && "$CLOUDFLARE_R2_ENDPOINT" == https://* ]] || {
    echo "::error::B2 and R2 media endpoints must both use HTTPS."
    exit 1
  }
  ensure_random_secret FRESH_DATA_CENTRE_INTERNAL_TOKEN
  write_env_value DATA_CENTRE_MEDIA_API_URL "http://media:8096"
  write_env_value FRESH_DATA_CENTRE_INTERNAL_TOKEN "$FRESH_DATA_CENTRE_INTERNAL_TOKEN"
  write_dc_env_value FRESH_DATA_CENTRE_INTERNAL_TOKEN "$FRESH_DATA_CENTRE_INTERNAL_TOKEN"
  write_env_value IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN ""
  write_dc_env_value IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN ""
  MEDIA_DATABASE_NAME="$(read_dc_env_value MEDIA_DATABASE_NAME)"
  if [[ ! "$MEDIA_DATABASE_NAME" =~ ^[A-Za-z0-9_]{1,63}$ ]]; then
    MEDIA_DATABASE_NAME=testagram_media
  fi
  MEDIA_DATABASE_USER="$(read_dc_env_value MEDIA_DATABASE_USER)"
  if [[ ! "$MEDIA_DATABASE_USER" =~ ^[A-Za-z_][A-Za-z0-9_]{0,62}$ || "$MEDIA_DATABASE_USER" == "${POSTGRES_USER:-testagram}" ]]; then
    MEDIA_DATABASE_USER=testagram_media
  fi
  MEDIA_DATABASE_PASSWORD="$(read_dc_env_value MEDIA_DATABASE_PASSWORD)"
  if [[ ! "$MEDIA_DATABASE_PASSWORD" =~ ^[A-Fa-f0-9]{64}$ ]]; then
    MEDIA_DATABASE_PASSWORD="$(openssl rand -hex 32)"
  fi
  MEDIA_DATABASE_URL="postgresql://${MEDIA_DATABASE_USER}:${MEDIA_DATABASE_PASSWORD}@federation-db:5432/${MEDIA_DATABASE_NAME}?sslmode=disable"
  write_dc_env_value MEDIA_DATABASE_NAME "$MEDIA_DATABASE_NAME"
  write_dc_env_value MEDIA_DATABASE_USER "$MEDIA_DATABASE_USER"
  write_dc_env_value MEDIA_DATABASE_PASSWORD "$MEDIA_DATABASE_PASSWORD"
  write_dc_env_value MEDIA_DATABASE_URL "$MEDIA_DATABASE_URL"
  # The detached VPS script sources these files independently of the outer orchestrator.
  # Normalize both here as well; the existing .env may retain CRLF from manual edits.
  sed -i 's/\r$//' "$BASE_ENV" "$DC_ENV"
  chmod 600 "$BASE_ENV" "$DC_ENV"
  set -a
  # shellcheck disable=SC1090
  source "$BASE_ENV"
  # shellcheck disable=SC1090
  source "$DC_ENV"
  set +a
  # Provider credentials stay scoped to the Data Centre Compose env file.
  export -n B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY CLOUDFLARE_R2_METADATA_BUCKET MINIO_METADATA_ACCESS_KEY MINIO_METADATA_SECRET_KEY
  echo "Data Centre private media service enabled with B2/R2 and MinIO metadata configuration; FRESH_MEDIA_ENABLED=$FRESH_MEDIA_ENABLED (all values redacted)."
else
  # Explicitly remove stale Data Centre provider/client secrets when
  # the private media profile is switched off.
  for key in B2_S3_ENDPOINT B2_S3_REGION B2_S3_BUCKET B2_S3_PRIVATE_BUCKET B2_S3_PUBLIC_BUCKET B2_S3_ACCESS_KEY_ID B2_S3_SECRET_ACCESS_KEY B2_S3_IDENTITY_EVIDENCE_ACCESS_KEY_ID B2_S3_IDENTITY_EVIDENCE_SECRET_ACCESS_KEY CLOUDFLARE_R2_ENDPOINT CLOUDFLARE_R2_REGION CLOUDFLARE_R2_BUCKET CLOUDFLARE_R2_PRIVATE_BUCKET CLOUDFLARE_R2_PUBLIC_BUCKET CLOUDFLARE_R2_ACCESS_KEY_ID CLOUDFLARE_R2_SECRET_ACCESS_KEY; do
    write_dc_env_value "$key" ""
  done
  write_dc_env_value FRESH_DATA_CENTRE_INTERNAL_TOKEN ""
  write_dc_env_value IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN ""
  write_dc_env_value MEDIA_DATABASE_NAME ""
  write_dc_env_value MEDIA_DATABASE_USER ""
  write_dc_env_value MEDIA_DATABASE_PASSWORD ""
  write_dc_env_value MEDIA_DATABASE_URL ""
  write_env_value DATA_CENTRE_MEDIA_API_URL ""
  write_env_value FRESH_DATA_CENTRE_INTERNAL_TOKEN ""
  write_env_value IDENTITY_EVIDENCE_DATA_CENTRE_INTERNAL_TOKEN ""
  echo "Data Centre private media profile remains disabled; stale provider/client credentials cleared."
fi
printf '%s\n' "$media_enabled" > "$ROOT/media-enabled.txt"
# Persist the profile gate so later read-only Compose inspections and
# routine operator commands see the same enabled service set.
write_dc_env_value DATA_CENTRE_MEDIA_ENABLED "$media_enabled"
if [[ "$media_enabled" == true ]]; then
  write_dc_env_value COMPOSE_PROFILES media
else
  write_dc_env_value COMPOSE_PROFILES ""
fi
# Keep the independently approved Backend Fresh Media switch explicit.
write_env_value FRESH_MEDIA_ENABLED "$FRESH_MEDIA_ENABLED"
chmod 600 "$BASE_ENV"

overlay_status=not_started
if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" config -q; then
  if [[ "$media_enabled" == true ]]; then
    sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" config -q
  fi
  if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" run --rm migrate; then
    if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" pull algorithm federation-api video video-worker && sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" up -d --build --force-recreate algorithm federation-api platform worker video-worker; then
      overlay_status=core_services_running
      if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" up -d --build video notification; then
        if [[ "$media_enabled" == true ]]; then
          if sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" pull media && sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" up -d --force-recreate media; then
            overlay_status=all_data_centre_services_running
          else
            overlay_status=private_media_service_failed
          fi
        else
          sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" stop media >/dev/null 2>&1 || true
          overlay_status=all_data_centre_services_running
        fi
      else
        overlay_status=core_data_centre_services_failed
      fi
    else
      overlay_status=core_services_failed_check_logs
    fi
  else
    overlay_status=migrations_failed_check_logs
  fi
else
  overlay_status=compose_validation_failed
fi

case "$overlay_status" in
  core_services_running|all_data_centre_services_running)
    ;;
  *)
    echo "::error::Data Centre deployment did not reach an accepted core-services state: $overlay_status"
    exit 1
    ;;
esac

# The video worker's dependency-aware Docker healthcheck proves both
# PostgreSQL connectivity and writable access to the mounted media volume.
# Do not accept a merely running container: that would hide missing readiness
# checks and recreate the original permission regression.
video_worker_container="$(sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps -q video-worker)"
if [[ -z "$video_worker_container" ]]; then
  echo "::error::Data Centre video worker container is missing after deployment."
  exit 1
fi
# Docker's configured 15s start_period plus 30s probe interval means
# readiness is not necessarily available immediately after Compose returns.
# Allow two minutes for the first successful dependency-aware probe.
video_worker_health="missing"
for attempt in $(seq 1 60); do
  video_worker_health="$(sudo docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}missing{{end}}' "$video_worker_container")"
  [[ "$video_worker_health" == "healthy" ]] && break
  sleep 2
done
if [[ "$video_worker_health" != "healthy" ]]; then
  echo "::error::Data Centre video worker readiness healthcheck did not become healthy within 120 seconds (status: $video_worker_health)."
  sudo docker inspect --format '{{json .State.Health}}' "$video_worker_container" || true
  sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" logs --tail=120 video-worker || true
  exit 1
fi
echo "Verified Data Centre video worker readiness: PostgreSQL connected and mounted media root writable."

# The Federation container's healthcheck proves PostgreSQL and the private
# Backend dependency are ready. Then ask it over the private Backend network
# to report the four active worker/acceptance switches.
federation_ready=false
for attempt in $(seq 1 24); do
  if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" exec -T federation-api /federation-api --healthcheck; then
    federation_ready=true
    break
  fi
  sleep 5
done
if [[ "$federation_ready" != "true" ]]; then
  echo "::error::Federation API did not become ready with its database and private Backend dependency."
  sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" logs --tail=120 federation-api
  exit 1
fi
federation_worker_status="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T api wget -qO- --header="Authorization: Bearer $FEDERATION_INTERNAL_TOKEN" http://federation-api:8081/internal/v1/worker-status)"
if ! jq -e '.workers.delivery_worker == false and .workers.inbox_worker == false and .workers.inbox_accept == false' <<<"$federation_worker_status" >/dev/null; then
  echo "::error::Federation runtime did not report all three implemented worker/acceptance switches disabled."
  jq -c '{status, workers}' <<<"$federation_worker_status" || true
  exit 1
fi
echo "Verified authenticated Federation runtime status: delivery, inbox processing and inbound acceptance remain disabled pending locked G3 protocol acceptance."

verify_running_image() {
  local service="$1" expected="$2" container actual_ref actual_image_id actual_digests
  container="$(sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps -q "$service")"
  if [[ -z "$container" ]]; then
    echo "::error::Data Centre service $service has no running container"
    return 1
  fi
  actual_ref="$(sudo docker inspect --format '{{.Config.Image}}' "$container")"
  actual_image_id="$(sudo docker inspect --format '{{.Image}}' "$container")"
  actual_digests="$(sudo docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$actual_image_id")"
  if [[ "$actual_ref" != "$expected" ]] || ! grep -Fqx -- "$expected" <<<"$actual_digests"; then
    echo "::error::Data Centre service $service does not run the exact approved image digest."
    echo "Configured reference: $actual_ref"
    echo "Expected digest reference: $expected"
    return 1
  fi
  echo "Verified $service immutable image digest: ${expected##*@}"
}
cdn_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q media-cache)"
if [[ -z "$cdn_container" ]]; then echo "::error::Go CDN container is not running"; exit 1; fi
cdn_image="$(sudo docker inspect --format '{{.Config.Image}}' "$cdn_container")"
cdn_image_id="$(sudo docker inspect --format '{{.Image}}' "$cdn_container")"
cdn_digests="$(sudo docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$cdn_image_id")"
if [[ "$cdn_image" != "$TESTAGRAM_CDN_IMAGE" ]] || ! grep -Fqx -- "$TESTAGRAM_CDN_IMAGE" <<<"$cdn_digests"; then
  echo "::error::Go CDN is not running the exact approved immutable image digest."
  echo "Configured reference: $cdn_image"
  echo "Expected digest reference: $TESTAGRAM_CDN_IMAGE"
  exit 1
fi
echo "Verified Go CDN immutable image digest: ${TESTAGRAM_CDN_IMAGE##*@}"
verify_running_image algorithm "$TESTAGRAM_ALGORITHM_IMAGE"
verify_running_image federation-api "$TESTAGRAM_FEDERATION_IMAGE"
verify_running_image video "$TESTAGRAM_VIDEO_IMAGE"
verify_running_image video-worker "$TESTAGRAM_VIDEO_WORKER_IMAGE"
if [[ "$media_enabled" == true ]]; then
  verify_running_image media "$TESTAGRAM_MEDIA_IMAGE"
fi

# Prove Backend-to-Algorithm service DNS, the shared private token and the
# exact candidate JSON contract with a real authenticated request from api.
algorithm_ready=false
for attempt in $(seq 1 24); do
  if sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" exec -T algorithm wget -qO- http://127.0.0.1:8092/readyz >/dev/null 2>&1; then
    algorithm_ready=true
    break
  fi
  sleep 5
done
if [[ "$algorithm_ready" != "true" ]]; then
  echo "::error::Algorithm ranker did not become ready."
  sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" logs --tail=100 algorithm
  exit 1
fi
algorithm_response="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" exec -T api wget -qO- --header="Authorization: Bearer $ALGORITHM_INTERNAL_TOKEN" --header="Content-Type: application/json" --header="Accept: application/json" --header="X-Testagram-API-Version: 1" --header="X-Request-ID: testagram-deploy-acceptance" --post-data='{"now":"2026-11-20T00:00:00Z","feedMode":"for_you","limit":1,"candidates":[{"id":"https://remote.example/objects/testagram-deploy-acceptance","authorId":"https://remote.example/users/testagram-deploy-acceptance","source":"activitypub","sourceIdentity":"https://remote.example/users/testagram-deploy-acceptance","visible":true,"createdAt":"2026-11-18T00:00:00Z"}]}' http://algorithm:8092/v1/feed/rank)"
if ! jq -e '.items | length == 1 and .[0].id == "https://remote.example/objects/testagram-deploy-acceptance"' <<<"$algorithm_response" >/dev/null; then
  echo "::error::Authenticated Backend-to-Algorithm ranking request did not return the expected remote candidate."
  jq -c '{error, items}' <<<"$algorithm_response" || true
  exit 1
fi
echo "Verified authenticated Backend-to-Algorithm request/response with ActivityPub candidate provenance."

# Verify the actual container Config.Env values without ever printing credentials.
verify_container_env() {
  local env_file="$1" compose_file="$2" service="$3" key="$4" expected="$5" container actual_env
  if [[ "$service" == "media" ]]; then
    container="$(sudo docker compose --profile media --env-file "$env_file" -f "$compose_file" ps -q "$service")"
  else
    container="$(sudo docker compose --env-file "$env_file" -f "$compose_file" ps -q "$service")"
  fi
  if [[ -z "$container" ]]; then
    echo "::error::Cannot verify $key: service $service has no running container."
    return 1
  fi
  actual_env="$(sudo docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$container")"
  if ! grep -Fqx -- "$key=$expected" <<< "$actual_env"; then
    echo "::error::Runtime environment mismatch for $service/$key (credential value redacted)."
    return 1
  fi
  echo "Verified runtime environment: $service/$key (value redacted)."
}
# Verify Caddy received the same edge credential installed in the Worker.
# This catches a stale container or Compose interpolation mismatch without
# ever printing the secret.
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" caddy EDGE_PROXY_SHARED_TOKEN "$EDGE_PROXY_SHARED_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api FEDERATION_BACKEND_INTERNAL_TOKEN "$FEDERATION_BACKEND_INTERNAL_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api FEDERATION_INTERNAL_TOKEN "$FEDERATION_INGRESS_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api CDN_ORIGIN_AUTH_TOKEN "$CDN_ORIGIN_AUTH_TOKEN"
if [[ -n "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN" ]]; then verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN"; fi
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api CDN_MEDIA_ASSERTION_SECRET "$CDN_MEDIA_ASSERTION_SECRET"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api CDN_PURGE_TOKEN "$CDN_PURGE_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api CDN_PURGE_URL "http://media-cache:8081/api/cache/purge"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" media-cache ORIGIN_AUTH_TOKEN "$CDN_ORIGIN_AUTH_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" media-cache PURGE_TOKEN "$CDN_PURGE_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" media-cache ORIGIN_URL "http://api:8080"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" federation-api BACKEND_INTERNAL_TOKEN "$FEDERATION_BACKEND_INTERNAL_TOKEN"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" federation-api FEDERATION_INGRESS_TOKEN "$FEDERATION_INGRESS_TOKEN"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_AUTH_JWT_SECRET "$TESTAGRAM_AUTH_JWT_SECRET"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_MAIL_ENCRYPTION_KEY "$TESTAGRAM_MAIL_ENCRYPTION_KEY"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" admin-console TESTAGRAM_MAIL_ENCRYPTION_KEY "$TESTAGRAM_MAIL_ENCRYPTION_KEY"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_MAIL_VERP_KEY "$TESTAGRAM_MAIL_VERP_KEY"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_DKIM_PRIVATE_KEY_FILE "/run/testagram-mail/dkim-private.pem"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_DKIM_SELECTOR "tg2026"
if sudo test -s "$MAIL_TLS_DIR/fullchain.pem" && sudo test -s "$MAIL_TLS_DIR/privkey.pem"; then
  verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_MAIL_TLS_CERT_FILE "/run/testagram-mail-tls/fullchain.pem"
  verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api TESTAGRAM_MAIL_TLS_KEY_FILE "/run/testagram-mail-tls/privkey.pem"
  if ! sudo docker exec "$api_container" sh -ec 'test -r "$TESTAGRAM_MAIL_TLS_CERT_FILE" && test -r "$TESTAGRAM_MAIL_TLS_KEY_FILE"'; then
    echo "::error::API container cannot read the native feedback STARTTLS certificate/key."
    exit 1
  fi
fi
if ! sudo docker exec "$api_container" sh -ec 'test -r "$TESTAGRAM_DKIM_PRIVATE_KEY_FILE"'; then
  echo "::error::API container cannot read the VPS-owned DKIM private key."
  exit 1
fi
# Bounce ingress is HTTP-only on InstaBox. The legacy SMTP feedback listener is disabled;
# do not require a local TCP/25 greeting or a mail.testagram.site inbound TLS certificate.
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api DATABASE_URL "$shared_database_url"
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" admin-console DATABASE_URL "$shared_database_url"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" video TESTAGRAM_AUTH_JWT_SECRET "$TESTAGRAM_AUTH_JWT_SECRET"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" notification TESTAGRAM_AUTH_JWT_SECRET "$TESTAGRAM_AUTH_JWT_SECRET"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" video DATABASE_URL "$shared_database_url"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" notification DATABASE_URL "$shared_database_url"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" video-worker DATABASE_URL "$shared_database_url"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" platform DATABASE_URL "$shared_database_url"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" worker DATABASE_URL "$shared_database_url"

if [[ "$media_enabled" == true ]]; then
  echo "Applying the additive media lifecycle migration to its dedicated database..."
  sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" run --rm media-migrate
  sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" up -d --build --force-recreate media
  media_container="$(sudo docker compose --profile media --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps -q media)"
  if [[ -z "$media_container" ]]; then
    echo "::error::Data Centre media service did not create a container."
    exit 1
  fi
  media_ready=false
  for attempt in $(seq 1 36); do
    media_health="$(sudo docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$media_container" 2>/dev/null || echo missing)"
    if [[ "$media_health" == healthy ]]; then media_ready=true; break; fi
    if [[ "$media_health" == missing || "$media_health" == exited || "$media_health" == dead || "$media_health" == unhealthy ]]; then break; fi
    sleep 5
  done
  if [[ "$media_ready" != true ]]; then
    echo "::error::Data Centre media service did not become healthy."
    sudo docker logs --tail=100 "$media_container" 2>&1 || true
    exit 1
  fi
  # Restart Backend only after the private media service is ready so its
  # startup validation sees a complete URL/token pair and a reachable peer.
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d --force-recreate api
  api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
  api_ready=false
  for attempt in $(seq 1 60); do
    if sudo docker exec "$api_container" wget -q -O /dev/null http://127.0.0.1:8082/readyz; then api_ready=true; break; fi
    sleep 5
  done
  if [[ "$api_ready" != true ]]; then
    echo "::error::Backend did not become ready after Data Centre media wiring."
    sudo docker logs --tail=100 "$api_container" 2>&1 || true
    exit 1
  fi
  verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api DATA_CENTRE_MEDIA_API_URL "http://media:8096"
  verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api FRESH_DATA_CENTRE_INTERNAL_TOKEN "$FRESH_DATA_CENTRE_INTERNAL_TOKEN"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media MEDIA_INTERNAL_TOKEN "$FRESH_DATA_CENTRE_INTERNAL_TOKEN"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media MEDIA_DATABASE_URL "$MEDIA_DATABASE_URL"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media B2_S3_ENDPOINT "$B2_S3_ENDPOINT"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media B2_S3_REGION "$B2_S3_REGION"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media B2_S3_BUCKET "$B2_S3_BUCKET"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media B2_S3_ACCESS_KEY_ID "$B2_S3_ACCESS_KEY_ID"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media B2_S3_SECRET_ACCESS_KEY "$B2_S3_SECRET_ACCESS_KEY"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_ENDPOINT "$CLOUDFLARE_R2_ENDPOINT"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_REGION "$CLOUDFLARE_R2_REGION"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_BUCKET "$CLOUDFLARE_R2_BUCKET"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_ACCESS_KEY_ID "$CLOUDFLARE_R2_ACCESS_KEY_ID"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_SECRET_ACCESS_KEY "$CLOUDFLARE_R2_SECRET_ACCESS_KEY"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media VPS_MINIO_ENDPOINT "http://object-storage:9000"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media VPS_MINIO_METADATA_BUCKET "$MINIO_METADATA_BUCKET"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media VPS_MINIO_METADATA_ACCESS_KEY_ID "$MINIO_METADATA_ACCESS_KEY"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media VPS_MINIO_METADATA_SECRET_ACCESS_KEY "$MINIO_METADATA_SECRET_KEY"
  verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" media CLOUDFLARE_R2_METADATA_BUCKET "$DC_R2_METADATA_BUCKET"
  sudo docker exec "$api_container" wget -q -O /dev/null http://media:8096/readyz
  echo "Verified Backend-to-Data-Centre private media readiness for ordinary media; identity-evidence storage is disabled and not provisioned."
fi

# Exercise both credential directions against the live private service endpoints.
# Valid Backend -> Federation requests deliberately use an empty payload, so the
# handler authenticates and then rejects the payload before any outbox write.
api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
federation_container="$(sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps -q federation-api)"
if [[ -z "$api_container" || -z "$federation_container" ]]; then
  echo "::error::Federation authentication smoke tests require both live containers."
  exit 1
fi
expect_http_status() {
  local container="$1" expected="$2" description="$3" command="$4" output
  output="$(sudo docker exec "$container" sh -ec "$command" 2>&1 || true)"
  if ! grep -Eq "HTTP/1\\.[01] $expected([[:space:]]|$)|HTTP/2 $expected([[:space:]]|$)" <<< "$output"; then
    echo "::error::service auth smoke failed for $description; expected HTTP $expected (response redacted)."
    return 1
  fi
  echo "Verified service authentication: $description returned HTTP $expected."
}
platform_container="$(sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps -q platform)"
if [[ -z "$platform_container" ]]; then
  echo "::error::Data Centre platform API container was not created."
  exit 1
fi
platform_health=""
for attempt in $(seq 1 36); do
  platform_health="$(sudo docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$platform_container" 2>/dev/null || echo missing)"
  [[ "$platform_health" == healthy ]] && break
  [[ "$platform_health" == unhealthy || "$platform_health" == exited || "$platform_health" == dead || "$platform_health" == missing ]] && break
  sleep 5
done
if [[ "$platform_health" != healthy ]]; then
  echo "::error::Data Centre platform API did not become healthy."
  sudo docker logs --tail=100 "$platform_container" 2>&1 || true
  exit 1
fi
# The Backend API was initially started before the Data Centre overlay
# environment was prepared. Recreate it now so it loads the synchronized token
# and the private platform hostname, then require a healthy runtime before probes.
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d --no-deps --force-recreate api
api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
if [[ -z "$api_container" ]]; then
  echo "::error::Backend API container disappeared before platform acceptance."
  exit 1
fi
platform_backend_health=""
for attempt in $(seq 1 60); do
  platform_backend_health="$(sudo docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$api_container" 2>/dev/null || true)"
  [[ "$platform_backend_health" == healthy ]] && break
  [[ "$platform_backend_health" == unhealthy ]] && break
  sleep 2
done
if [[ "$platform_backend_health" != healthy ]]; then
  echo "::error::Backend API did not become healthy with the synchronized platform credential."
  sudo docker logs --tail=100 "$api_container" 2>&1 || true
  exit 1
fi
# Verify the real Backend -> Data Centre platform API path with the
# synchronized runtime credential. The accepted event is a non-sensitive
# deployment acceptance marker; the negative probe proves bad credentials fail.
verify_container_env "$BASE_ENV" "$BASE_COMPOSE" api PLATFORM_INTERNAL_TOKEN "$PLATFORM_INTERNAL_TOKEN"
verify_container_env "$DC_ENV" "$DATACENTRE/backend/docker-compose.yml" platform PLATFORM_INTERNAL_TOKEN "$PLATFORM_INTERNAL_TOKEN"
expect_http_status "$api_container" 204 "Backend platform token accepted by Data Centre event ledger" 'wget -S -O /dev/null --header="Authorization: Bearer $PLATFORM_INTERNAL_TOKEN" --header="Content-Type: application/json" --post-data="{\"event_name\":\"deployment.platform.acceptance\",\"properties\":{\"source\":\"instabox-deploy\",\"direction\":\"backend_to_data_centre\"}}" http://platform:8095/v1/events'
expect_http_status "$api_container" 401 "invalid platform token rejected by Data Centre" 'wget -S -O /dev/null --header="Authorization: Bearer invalid-platform-token" --header="Content-Type: application/json" --post-data="{\"event_name\":\"deployment.platform.negative_probe\",\"properties\":{}}" http://platform:8095/v1/events'
expect_http_status "$api_container" 400 "Backend ingress token accepted by Federation" 'wget -S -O /dev/null --header="Authorization: Bearer $FEDERATION_INTERNAL_TOKEN" --header="Content-Type: application/json" --post-data="{}" http://federation-api:8081/internal/v1/activities'
expect_http_status "$api_container" 401 "Backend read token rejected by Federation ingress" 'wget -S -O /dev/null --header="Authorization: Bearer $FEDERATION_BACKEND_INTERNAL_TOKEN" --header="Content-Type: application/json" --post-data="{}" http://federation-api:8081/internal/v1/activities'
expect_http_status "$api_container" 200 "Federation read token accepted by Backend" 'wget -S -O /dev/null --header="Authorization: Bearer $FEDERATION_BACKEND_INTERNAL_TOKEN" --header="X-Testagram-API-Version: 1" http://127.0.0.1:8082/internal/v1/federation/readyz'
expect_http_status "$api_container" 401 "Federation ingress token rejected by Backend read endpoint" 'wget -S -O /dev/null --header="Authorization: Bearer $FEDERATION_INTERNAL_TOKEN" --header="X-Testagram-API-Version: 1" http://127.0.0.1:8082/internal/v1/federation/readyz'

echo "Data Centre overlay status: $overlay_status"
sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps
sudo docker compose --env-file "$DC_ENV" -f "$DATACENTRE/backend/docker-compose.yml" ps || true
printf '%s\n' "$overlay_status" > "$ROOT/overlay-status.txt"
# Native mail is independent of core platform deployment. Keep its outbox
# fail-closed unless SMTP egress identity, MX STARTTLS, DNS and bounce ingress
# all pass in this deployment.
MAIL_BOUNCE_READY=false
if [[ "$MAIL_EGRESS_READY" == "true" && "$MAIL_DNS_READY" == "true" ]]; then
  if TESTAGRAM_MAIL_BOUNCE_INGRESS_KEY="$TESTAGRAM_MAIL_BOUNCE_INGRESS_KEY" \
    CLOUDFLARE_API_TOKEN="$CLOUDFLARE_API_TOKEN" CLOUDFLARE_WORKERS_DEPLOY_TOKEN="$CLOUDFLARE_WORKERS_DEPLOY_TOKEN" \
    CLOUDFLARE_ACCOUNT_ID="$CLOUDFLARE_ACCOUNT_ID" \
    bash "$BACKEND/scripts/deploy-cloudflare-bounce-worker.sh" "$BACKEND/cloudflare/email-bounce-worker"; then
    MAIL_BOUNCE_READY=true
  else
    echo "::warning::Bounce ingress deployment/health acceptance failed. Native mail remains disabled; core deployment continues."
  fi
else
  echo "Skipping native mail activation because SMTP egress or DNS acceptance is incomplete."
fi

if [[ "$MAIL_EGRESS_READY" == "true" && "$MAIL_DNS_READY" == "true" && "$MAIL_BOUNCE_READY" == "true" ]]; then
  write_env_value TESTAGRAM_MAIL_DELIVERY_ENABLED true
  TESTAGRAM_MAIL_DELIVERY_ENABLED=true
  export TESTAGRAM_MAIL_DELIVERY_ENABLED
  sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" up -d --no-deps --force-recreate api
  api_container="$(sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" ps -q api)"
  if [[ -z "$api_container" ]]; then
    echo "::error::API container disappeared while enabling native mail delivery."
    exit 1
  fi
  api_health=""
  for attempt in $(seq 1 60); do
    api_health="$(sudo docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$api_container" 2>/dev/null || true)"
    [[ "$api_health" == "healthy" ]] && break
    [[ "$api_health" == "unhealthy" ]] && break
    sleep 2
  done
  if [[ "$api_health" != "healthy" ]]; then
    echo "::error::API did not become healthy after enabling native mail delivery; the outbox gate may remain closed in the running container."
    sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=120 api
    exit 1
  fi
  api_actual_image_id="$(sudo docker inspect --format '{{.Image}}' "$api_container")"
  if [[ "$api_actual_image_id" != "$api_expected_image_id" ]]; then
    echo "::error::API image changed unexpectedly while enabling native mail delivery."
    exit 1
  fi
  # Verify the environment inside PID 1's container namespace, not just the
  # host .env file or Compose interpolation. The outbox reads this at startup.
  if ! sudo docker exec "$api_container" sh -ec 'test "$(printenv TESTAGRAM_MAIL_DELIVERY_ENABLED)" = true'; then
    echo "::error::Running API container does not have TESTAGRAM_MAIL_DELIVERY_ENABLED=true; refusing to report native mail as enabled."
    sudo docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$api_container" | grep '^TESTAGRAM_MAIL_DELIVERY_ENABLED=' || true
    sudo docker compose --env-file "$BASE_ENV" -f "$BASE_COMPOSE" logs --tail=120 api
    exit 1
  fi
  echo "Verified the running API process environment has TESTAGRAM_MAIL_DELIVERY_ENABLED=true."
  echo "Native mail outbox delivery enabled only after verified SMTP egress, DNS and Cloudflare bounce ingress acceptance."
else
  write_env_value TESTAGRAM_MAIL_DELIVERY_ENABLED false
  echo "::warning::Core services deployed; native mail outbox remains paused pending complete SMTP and bounce acceptance."
fi
echo "DEPLOY_EXIT=0"
REMOTE_SCRIPT
chmod 700 "$ROOT/deploy.sh"
nohup bash "$ROOT/deploy.sh" > "$ROOT/deploy.log" 2>&1 < /dev/null &
echo $! > "$ROOT/deploy.pid"
echo "REMOTE_DEPLOY_STARTED"
REMOTE_OUTER
# Embed the already-validated digest before passing the command to InstaBox.
REMOTE_COMMAND="${REMOTE_COMMAND//__TESTAGRAM_WEB_IMAGE_PLACEHOLDER__/$TESTAGRAM_WEB_IMAGE}"
if ! grep -Fq "export TESTAGRAM_WEB_IMAGE=\"$TESTAGRAM_WEB_IMAGE\"" <<<"$REMOTE_COMMAND" ||
   ! grep -Fq 'DEPLOY_WEB_IMAGE="${TESTAGRAM_WEB_IMAGE:?TESTAGRAM_WEB_IMAGE was not forwarded into detached deployment}"' <<<"$REMOTE_COMMAND"; then
  echo "::error::Validated Flutter digest was not explicitly exported to the detached remote deployment process."
  exit 1
fi

if [[ "${DATA_CENTRE_MEDIA_ENABLED:-false}" == "true" ]]; then
  b2_endpoint="${B2_S3_ENDPOINT:-}" b2_region="${B2_S3_REGION:-}" b2_bucket="${B2_S3_BUCKET:-}"
  b2_private="${B2_S3_PRIVATE_BUCKET:-}" b2_public="${B2_S3_PUBLIC_BUCKET:-}"
  b2_access="$B2_S3_ACCESS_KEY_ID" b2_secret="$B2_S3_SECRET_ACCESS_KEY"
  r2_endpoint="${CLOUDFLARE_R2_ENDPOINT:-}" r2_region="${CLOUDFLARE_R2_REGION:-}" r2_bucket="${CLOUDFLARE_R2_BUCKET:-}"
  r2_private="${CLOUDFLARE_R2_PRIVATE_BUCKET:-}" r2_public="${CLOUDFLARE_R2_PUBLIC_BUCKET:-}"
  r2_access="$CLOUDFLARE_R2_ACCESS_KEY_ID" r2_secret="$CLOUDFLARE_R2_SECRET_ACCESS_KEY"
else
  b2_endpoint="" b2_region="" b2_bucket="" b2_private="" b2_public="" b2_access="" b2_secret=""
  r2_endpoint="" r2_region="" r2_bucket="" r2_private="" r2_public="" r2_access="" r2_secret=""
fi

remote_command_bytes="$(LC_ALL=C printf '%s' "$REMOTE_COMMAND" | wc -c | tr -d '[:space:]')"
if [[ ! "$remote_command_bytes" =~ ^[0-9]+$ ]] || (( remote_command_bytes > 1048576 )); then
  echo "::error::Remote deployment script exceeds the InstaBox exec stdin limit (bytes=$remote_command_bytes; max=1048576)."
  exit 1
fi
payload="$(jq -nc \
  --arg cmd "bash -s" \
  --arg stdin "$REMOTE_COMMAND" \
  --arg web_image "$TESTAGRAM_WEB_IMAGE" \
  --arg expected_backend_revision "${EXPECTED_BACKEND_REVISION:-}" \
  --arg cloudflare_dns_token "${CLOUDFLARE_API_TOKEN:-}" \
  --arg cloudflare_worker_token "${CLOUDFLARE_WORKERS_DEPLOY_TOKEN:-}" \
  --arg cloudflare_account_id "${CLOUDFLARE_ACCOUNT_ID:-}" \
  --arg auth_jwt_secret "${TESTAGRAM_AUTH_JWT_SECRET:-}" \
  --arg auth_public_base_url "$AUTH_PUBLIC_BASE_URL" \
  --arg federation_token "$FEDERATION_BACKEND_INTERNAL_TOKEN" \
  --arg edge_proxy_token "$TESTAGRAM_EDGE_PROXY_SHARED_TOKEN" \
  --arg edge_recovery_readiness_token "$TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN" \
  --arg media_enabled "$DATA_CENTRE_MEDIA_ENABLED" \
  --arg media_replication_enabled "$MEDIA_REPLICATION_ENABLED" \
  --arg fresh_media_enabled "$FRESH_MEDIA_ENABLED" \
  --arg identity_review_webauthn_enabled "$TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED" \
  --arg staff_webauthn_enrollment_enabled "$TESTAGRAM_STAFF_WEBAUTHN_ENROLLMENT_ENABLED" \
  --arg webauthn_readiness_token "${TESTAGRAM_WEBAUTHN_READINESS_TOKEN:-}" \
  --arg webauthn_rpid "${TESTAGRAM_WEBAUTHN_RPID:-}" \
  --arg webauthn_origins "${TESTAGRAM_WEBAUTHN_ORIGINS:-}" \
  --arg identity_migration_confirmation "${CONFIRM_NATIVE_IDENTITY_MIGRATIONS:-}" \
  --arg rich_profile_migration_confirmation "${CONFIRM_RICH_PROFILE_MIGRATION:-}" \
  --arg terms_version "$TESTAGRAM_TERMS_VERSION" \
  --arg privacy_version "$TESTAGRAM_PRIVACY_VERSION" \
  --arg moderation_token "${MEDIA_MODERATION_TOKEN:-}" \
  --arg mpesa_env "${MPESA_ENV:-}" --arg mpesa_shortcode "${MPESA_SHORTCODE:-}" \
  --arg mpesa_passkey "${MPESA_PASSKEY:-}" --arg mpesa_consumer_key "${MPESA_CONSUMER_KEY:-}" \
  --arg mpesa_consumer_secret "${MPESA_CONSUMER_SECRET:-}" --arg mpesa_callback "${MPESA_CALLBACK_URL:-}" \
  --arg admin_service_key "${ADMIN_SERVICE_AUTH_KEY:-}" \
  --arg b2_endpoint "$b2_endpoint" --arg b2_region "$b2_region" --arg b2_bucket "$b2_bucket" \
  --arg b2_private "$b2_private" --arg b2_public "$b2_public" \
  --arg b2_access "$b2_access" --arg b2_secret "$b2_secret" \
  --arg r2_endpoint "$r2_endpoint" --arg r2_region "$r2_region" --arg r2_bucket "$r2_bucket" \
  --arg r2_private "$r2_private" --arg r2_public "$r2_public" \
  --arg r2_access "$r2_access" --arg r2_secret "$r2_secret" \
  --arg r2_metadata_bucket "${CLOUDFLARE_R2_METADATA_BUCKET:-}" \
  --arg mail_static_ipv4 "${TESTAGRAM_MAIL_STATIC_EGRESS_IPV4:-}" \
  '{cmd:$cmd,stdin:$stdin,envs:{TESTAGRAM_MAIL_STATIC_EGRESS_IPV4:$mail_static_ipv4,TESTAGRAM_WEB_IMAGE:$web_image,EXPECTED_BACKEND_REVISION:$expected_backend_revision,CLOUDFLARE_API_TOKEN:$cloudflare_dns_token,CLOUDFLARE_WORKERS_DEPLOY_TOKEN:$cloudflare_worker_token,CLOUDFLARE_ACCOUNT_ID:$cloudflare_account_id,TESTAGRAM_AUTH_JWT_SECRET:$auth_jwt_secret,AUTH_PUBLIC_BASE_URL:$auth_public_base_url,FEDERATION_BACKEND_INTERNAL_TOKEN:$federation_token,EDGE_PROXY_SHARED_TOKEN:$edge_proxy_token,TESTAGRAM_EDGE_RECOVERY_READINESS_TOKEN:$edge_recovery_readiness_token,DATA_CENTRE_MEDIA_ENABLED:$media_enabled,MEDIA_REPLICATION_ENABLED:$media_replication_enabled,FRESH_MEDIA_ENABLED:$fresh_media_enabled,TESTAGRAM_IDENTITY_REVIEW_WEBAUTHN_ENABLED:$identity_review_webauthn_enabled,TESTAGRAM_STAFF_WEBAUTHN_ENROLLMENT_ENABLED:$staff_webauthn_enrollment_enabled,TESTAGRAM_WEBAUTHN_READINESS_TOKEN:$webauthn_readiness_token,TESTAGRAM_WEBAUTHN_RPID:$webauthn_rpid,TESTAGRAM_WEBAUTHN_ORIGINS:$webauthn_origins,CONFIRM_NATIVE_IDENTITY_MIGRATIONS:$identity_migration_confirmation,CONFIRM_RICH_PROFILE_MIGRATION:$rich_profile_migration_confirmation,TESTAGRAM_TERMS_VERSION:$terms_version,TESTAGRAM_PRIVACY_VERSION:$privacy_version,MEDIA_MODERATION_TOKEN:$moderation_token,MPESA_ENV:$mpesa_env,MPESA_SHORTCODE:$mpesa_shortcode,MPESA_PASSKEY:$mpesa_passkey,MPESA_CONSUMER_KEY:$mpesa_consumer_key,MPESA_CONSUMER_SECRET:$mpesa_consumer_secret,MPESA_CALLBACK_URL:$mpesa_callback,ADMIN_SERVICE_AUTH_KEY:$admin_service_key,B2_S3_ENDPOINT:$b2_endpoint,B2_S3_REGION:$b2_region,B2_S3_BUCKET:$b2_bucket,B2_S3_PRIVATE_BUCKET:$b2_private,B2_S3_PUBLIC_BUCKET:$b2_public,B2_S3_ACCESS_KEY_ID:$b2_access,B2_S3_SECRET_ACCESS_KEY:$b2_secret,CLOUDFLARE_R2_ENDPOINT:$r2_endpoint,CLOUDFLARE_R2_REGION:$r2_region,CLOUDFLARE_R2_BUCKET:$r2_bucket,CLOUDFLARE_R2_PRIVATE_BUCKET:$r2_private,CLOUDFLARE_R2_PUBLIC_BUCKET:$r2_public,CLOUDFLARE_R2_METADATA_BUCKET:$r2_metadata_bucket,CLOUDFLARE_R2_ACCESS_KEY_ID:$r2_access,CLOUDFLARE_R2_SECRET_ACCESS_KEY:$r2_secret},timeoutSeconds:90}')"
response_file="$(mktemp)"
if ! printf '%s' "$payload" | python3 "$SCRIPT_DIR/instabox-exec.py" "$MACHINE_ID" 120 > "$response_file"; then
  echo "::error::InstaBox rejected or could not complete remote deployment exec; execution outcome may be unknown. Do not retry automatically."
  jq -c 'if type == "object" then {error_code:(.error.code // .error_code // .code // null),message:(.error.message // .message // null),request_id:(.error.requestId // .request_id // .requestId // null)} else {message:(tostring[0:1000])} end' "$response_file" 2>/dev/null || echo "Provider returned a non-JSON error body; response omitted."
  rm -f "$response_file"
  exit 1
fi
response="$(cat "$response_file")"
rm -f "$response_file"
code="$(jq -r '.exitCode // 1' <<<"$response")"
if [[ "$code" != "0" ]]; then
  echo "::error::Could not start remote deployment command."
  jq -r '.stderr, .stdout' <<<"$response"
  exit 1
fi
echo "Remote deployment started."
