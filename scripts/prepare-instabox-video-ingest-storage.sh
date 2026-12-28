#!/usr/bin/env bash
set -euo pipefail

# Prepare only the new bounded worker spool on the persistent /data volume.
# Run as root immediately before deployment; this script does not deploy anything.
DATA_ROOT="/data"
WORKER_ROOT="/data/blueski-video-ingest"
SPOOL_DIR="/data/blueski-video-ingest/spool"
OWNER_UID="10001"
OWNER_GID="10001"
MIN_FREE_KIB="262144"

if [[ "${EUID}" -ne 0 ]]; then
  echo "Run this preflight as root." >&2
  exit 2
fi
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
  owner="$(stat -c '%u:%g' "$WORKER_ROOT")"
  if [[ "$owner" != "$OWNER_UID:$OWNER_GID" ]]; then
    [[ -z "$(find "$WORKER_ROOT" -mindepth 1 -maxdepth 1 -print -quit)" ]] || {
      echo "Existing worker root is non-empty with unexpected ownership; refusing to change it." >&2
      exit 7
    }
    chown "$OWNER_UID:$OWNER_GID" "$WORKER_ROOT"
  fi
  chmod 0700 "$WORKER_ROOT"
else
  install -d -o "$OWNER_UID" -g "$OWNER_GID" -m 0700 "$WORKER_ROOT"
fi
if [[ -e "$SPOOL_DIR" ]]; then
  [[ -d "$SPOOL_DIR" ]] || { echo "Spool path is not a directory." >&2; exit 8; }
  owner="$(stat -c '%u:%g' "$SPOOL_DIR")"
  if [[ "$owner" != "$OWNER_UID:$OWNER_GID" ]]; then
    [[ -z "$(find "$SPOOL_DIR" -mindepth 1 -maxdepth 1 -print -quit)" ]] || {
      echo "Existing spool is non-empty with unexpected ownership; refusing to change it." >&2
      exit 9
    }
    chown "$OWNER_UID:$OWNER_GID" "$SPOOL_DIR"
  fi
  chmod 0700 "$SPOOL_DIR"
else
  install -d -o "$OWNER_UID" -g "$OWNER_GID" -m 0700 "$SPOOL_DIR"
fi
[[ "$(stat -c '%a:%u:%g' "$SPOOL_DIR")" == "700:$OWNER_UID:$OWNER_GID" ]] || {
  echo "Spool ownership or permissions are not secure." >&2
  exit 10
}
echo "PASS: persistent /data spool directory exists with mode 0700 and UID/GID 10001."
