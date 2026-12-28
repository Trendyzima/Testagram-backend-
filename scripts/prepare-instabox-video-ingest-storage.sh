#!/usr/bin/env bash
set -euo pipefail

# Prepare only the dedicated temporary video and federation spool directories.
# InstaBox exec is unprivileged: never chown or remove existing VPS data.
DATA_ROOT="/data"
WORKER_ROOT="/data/blueski-video-ingest"
SPOOL_DIR="/data/blueski-video-ingest/spool"
RELAY_ROOT="/data/blueski-federation-relay"
RELAY_SPOOL_DIR="/data/blueski-federation-relay/spool"
OWNER_UID="$(id -u)"
OWNER_GID="$(id -g)"
MIN_FREE_KIB="262144"

if ! mountpoint -q "$DATA_ROOT"; then
  echo "/data is not a mounted persistent filesystem; refusing to create spool." >&2
  exit 3
fi
for path in "$WORKER_ROOT" "$SPOOL_DIR" "$RELAY_ROOT" "$RELAY_SPOOL_DIR"; do
  if [[ -L "$path" ]]; then
    echo "Refusing symlinked spool path: $path" >&2
    exit 4
  fi
done
available_kib="$(df -Pk "$DATA_ROOT" | awk 'NR==2 {print $4}')"
if [[ ! "$available_kib" =~ ^[0-9]+$ ]] || (( available_kib < MIN_FREE_KIB )); then
  echo "Insufficient free space on /data; require at least 256 MiB." >&2
  exit 5
fi
ensure_owned_dir() {
  local path="$1"
  local label="$2"
  if [[ -e "$path" ]]; then
    [[ -d "$path" ]] || { echo "$label is not a directory." >&2; return 1; }
    [[ "$(stat -c '%u:%g' "$path")" == "$OWNER_UID:$OWNER_GID" ]] || {
      echo "$label is not owned by the InstaBox execution user; refusing to chown or alter it." >&2
      return 1
    }
    chmod 0700 "$path"
  else
    install -d -m 0700 "$path"
  fi
}
ensure_owned_dir "$WORKER_ROOT" "Video-ingest root"
ensure_owned_dir "$SPOOL_DIR" "Video-ingest spool"
ensure_owned_dir "$RELAY_ROOT" "Federation-relay root"
ensure_owned_dir "$RELAY_SPOOL_DIR" "Federation-relay spool"
for path in "$WORKER_ROOT" "$SPOOL_DIR" "$RELAY_ROOT" "$RELAY_SPOOL_DIR"; do
  [[ "$(stat -c '%a:%u:%g' "$path")" == "700:$OWNER_UID:$OWNER_GID" ]] || {
    echo "Directory ownership or permissions are not secure: $path" >&2
    exit 11
  }
done
printf 'PASS: persistent /data mount verified; dedicated spool prepared; '
stat -c 'owner=%u:%g mode=%a path=%n' "$WORKER_ROOT" "$SPOOL_DIR" "$RELAY_ROOT" "$RELAY_SPOOL_DIR"
df -h "$DATA_ROOT" | tail -n 1
