#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 2 ]]; then
  echo "usage: $0 IMAGE EXPECTED_DIGEST" >&2
  exit 2
fi

image="$1"
expected="$2"
if ! [[ "$expected" =~ ^sha256:[a-f0-9]{64}$ ]]; then
  echo "Expected digest must be a sha256 digest: $expected" >&2
  exit 2
fi

# Capture the complete inspect output before parsing it. Piping imagetools
# directly into awk that exits after the first Digest line can close the
# reader early and make Buildx fail with SIGPIPE/exit 255 under pipefail.
inspect_output="$(docker buildx imagetools inspect "$image")"
actual="$(awk '
  $1 == "Digest:" && !found {
    print $2
    found = 1
  }
  END {
    if (!found) exit 1
  }
' <<<"$inspect_output")"

if [[ "$actual" != "$expected" ]]; then
  echo "Commit-specific image tag digest mismatch: $image" >&2
  echo "Expected: $expected" >&2
  echo "Actual:   $actual" >&2
  exit 1
fi

echo "PASS: $image resolves to $actual"
