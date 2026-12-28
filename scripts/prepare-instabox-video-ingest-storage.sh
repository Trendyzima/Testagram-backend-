#!/usr/bin/env bash
set -euo pipefail

# Prepare only the bounded worker spool on the existing persistent /data mount.
# InstaBox exec is unprivileged: never chown existing VPS paths.
DATA_ROOT="/data"
WORKER_ROOT="/data/blueski-video-ingest"
SPOOL_DIR="/data/blueski-video-ingest/spool"
OWNER_UID="$(id -u)"
OWNER_GID="$(id -g)"
MIN_FREE_KIB="262144"

if ! mountpoint -q "$DATA_ROOT"; then
  echo "/data is not a mounted persistent filesystem; refusing to create spool." >&2
  exit 3
fi
for path in "$WORKER_ROOT" "$SPOOL_DIR"; do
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
if [[ -e "$WORKER_ROOT" ]]; then
  [[ -d "$WORKER_ROOT" ]] || { echo "Worker storage root is not a directory." >&2; exit 6; }
  [[ "$(stat -c '%u:%g' "$WORKER_ROOT")" == "$OWNER_UID:$OWNER_GID" ]] || {
    echo "Existing worker root is not owned by the InstaBox execution user; refusing to alter it." >&2
    exit 7
  }
  chmod 0700 "$WORKER_ROOT"
else
  install -d -m 0700 "$WORKER_ROOT"
fi
if [[ -e "$SPOOL_DIR" ]]; then
  [[ -d "$SPOOL_DIR" ]] || { echo "Spool path is not a directory." >&2; exit 8; }
  [[ "$(stat -c '%u:%g' "$SPOOL_DIR")" == "$OWNER_UID:$OWNER_GID" ]] || {
    [[ -z "$(find "$SPOOL_DIR" -mindepth 1 -maxdepth 1 -print -quit)" ]] || {
      echo "Existing spool is non-empty with unexpected ownership; refusing to alter it." >&2
      exit 9
    }
    echo "Existing empty spool has unexpected ownership; refusing chown from unprivileged execution." >&2
    exit 10
  }
  chmod 0700 "$SPOOL_DIR"
else
  install -d -m 0700 "$SPOOL_DIR"
fi
[[ "$(stat -c '%a:%u:%g' "$SPOOL_DIR")" == "700:$OWNER_UID:$OWNER_GID" ]] || {
  echo "Spool ownership or permissions are not secure." >&2
  exit 11
}
printf 'PASS: persistent /data mount verified; dedicated spool prepared; '
stat -c 'owner=%u:%g mode=%a path=%n' "$WORKER_ROOT" "$SPOOL_DIR"
df -h "$DATA_ROOT" | tail -n 1
