#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
verifier="$repo_root/scripts/verify-ghcr-image-digest.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

cat > "$tmp/docker" <<'DOCKER'
#!/usr/bin/env bash
set -euo pipefail
case "${FAKE_DOCKER_MODE:-valid}" in
  valid)
    printf '%s\n' \
      'Name: ghcr.io/example/image:sha-test' \
      'Digest: sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' \
      'Manifest: application/vnd.oci.image.index.v1+json' \
      'Platform: linux/amd64'
    ;;
  missing)
    printf '%s\n' 'Name: ghcr.io/example/image:sha-test' 'Manifest: no digest line'
    ;;
  error)
    exit 255
    ;;
  *)
    echo "unknown fake docker mode" >&2
    exit 2
    ;;
esac
DOCKER
chmod +x "$tmp/docker"

expected="sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
PATH="$tmp:$PATH" FAKE_DOCKER_MODE=valid bash "$verifier" ghcr.io/example/image:sha-test "$expected" >/dev/null

expect_failure() {
  if "$@"; then
    echo "Expected command to fail: $*" >&2
    exit 1
  fi
}

expect_failure env PATH="$tmp:$PATH" FAKE_DOCKER_MODE=valid bash "$verifier" ghcr.io/example/image:sha-test "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
expect_failure env PATH="$tmp:$PATH" FAKE_DOCKER_MODE=missing bash "$verifier" ghcr.io/example/image:sha-test "$expected"
expect_failure env PATH="$tmp:$PATH" FAKE_DOCKER_MODE=error bash "$verifier" ghcr.io/example/image:sha-test "$expected"

echo "PASS: GHCR digest verifier handles complete inspect output, mismatches, missing digests and registry errors"
