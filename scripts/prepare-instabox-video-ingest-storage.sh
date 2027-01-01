#!/usr/bin/env bash
set -euo pipefail

# Prepare only the bounded worker spool on the existing persistent /data mount.
# InstaBox exec is unprivileged: never chown existing VPS paths.
DATA_ROOT="/data"
WORKER_ROOT="/data/blueski-video-ingest"
SPOOL_DIR="/data/blueski-video-ingest/spool"
FEDERATION_ROOT="/data/blueski-federation-relay"
FEDERATION_SPOOL_DIR="/data/blueski-federation-relay/spool"
JOURNAL_ROOT="/data/blueski-d1-journal"
BLOGGER_PUBLISH_ROOT="/data/blueski-blogger-publish"
BLOGGER_PUBLISH_STATE_DIR="/data/blueski-blogger-publish/state"
OWNER_UID="$(id -u)"
OWNER_GID="$(id -g)"
MIN_FREE_KIB="262144"

if ! mountpoint -q "$DATA_ROOT"; then
  echo "/data is not a mounted persistent filesystem; refusing to create spool." >&2
  exit 3
fi
for path in "$WORKER_ROOT" "$SPOOL_DIR" "$FEDERATION_ROOT" "$FEDERATION_SPOOL_DIR" "$JOURNAL_ROOT" "$BLOGGER_PUBLISH_ROOT" "$BLOGGER_PUBLISH_STATE_DIR"; do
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
  echo "Video spool ownership or permissions are not secure." >&2
  exit 11
}
if [[ -e "$FEDERATION_ROOT" ]]; then
  [[ -d "$FEDERATION_ROOT" ]] || { echo "Federation relay root is not a directory." >&2; exit 12; }
  [[ "$(stat -c '%u:%g' "$FEDERATION_ROOT")" == "$OWNER_UID:$OWNER_GID" ]] || {
    echo "Existing federation relay root has unexpected ownership; refusing to alter it." >&2
    exit 13
  }
  chmod 0700 "$FEDERATION_ROOT"
else
  install -d -m 0700 "$FEDERATION_ROOT"
fi
if [[ -e "$FEDERATION_SPOOL_DIR" ]]; then
  [[ -d "$FEDERATION_SPOOL_DIR" ]] || { echo "Federation relay spool path is not a directory." >&2; exit 14; }
  [[ "$(stat -c '%u:%g' "$FEDERATION_SPOOL_DIR")" == "$OWNER_UID:$OWNER_GID" ]] || {
    [[ -z "$(find "$FEDERATION_SPOOL_DIR" -mindepth 1 -maxdepth 1 -print -quit)" ]] || {
      echo "Existing federation relay spool is non-empty with unexpected ownership; refusing to alter it." >&2
      exit 15
    }
    echo "Existing empty federation relay spool has unexpected ownership; refusing chown from unprivileged execution." >&2
    exit 16
  }
  chmod 0700 "$FEDERATION_SPOOL_DIR"
else
  install -d -m 0700 "$FEDERATION_SPOOL_DIR"
fi
[[ "$(stat -c '%a:%u:%g' "$FEDERATION_SPOOL_DIR")" == "700:$OWNER_UID:$OWNER_GID" ]] || {
  echo "Federation relay spool ownership or permissions are not secure." >&2
  exit 17
}
if [[ -e "$JOURNAL_ROOT" ]]; then
  [[ -d "$JOURNAL_ROOT" ]] || { echo "D1 journal root is not a directory." >&2; exit 18; }
  [[ "$(stat -c '%u:%g' "$JOURNAL_ROOT")" == "$OWNER_UID:$OWNER_GID" ]] || {
    echo "Existing D1 journal root has unexpected ownership; refusing to alter durable state." >&2
    exit 19
  }
  chmod 0700 "$JOURNAL_ROOT"
else
  install -d -m 0700 "$JOURNAL_ROOT"
fi
[[ "$(stat -c '%a:%u:%g' "$JOURNAL_ROOT")" == "700:$OWNER_UID:$OWNER_GID" ]] || {
  echo "D1 journal state directory ownership or permissions are not secure." >&2
  exit 20
}
if [[ -e "$BLOGGER_PUBLISH_ROOT" ]]; then
  [[ -d "$BLOGGER_PUBLISH_ROOT" ]] || { echo "Blogger publishing state root is not a directory." >&2; exit 21; }
  [[ "$(stat -c '%u:%g' "$BLOGGER_PUBLISH_ROOT")" == "$OWNER_UID:$OWNER_GID" ]] || {
    echo "Existing Blogger publishing state root has unexpected ownership; refusing to alter durable idempotency evidence." >&2
    exit 22
  }
  chmod 0700 "$BLOGGER_PUBLISH_ROOT"
else
  install -d -m 0700 "$BLOGGER_PUBLISH_ROOT"
fi
if [[ -e "$BLOGGER_PUBLISH_STATE_DIR" ]]; then
  [[ -d "$BLOGGER_PUBLISH_STATE_DIR" ]] || { echo "Blogger publishing state path is not a directory." >&2; exit 23; }
  [[ "$(stat -c '%u:%g' "$BLOGGER_PUBLISH_STATE_DIR")" == "$OWNER_UID:$OWNER_GID" ]] || {
    echo "Existing Blogger publishing state has unexpected ownership; refusing to alter durable idempotency evidence." >&2
    exit 24
  }
  chmod 0700 "$BLOGGER_PUBLISH_STATE_DIR"
else
  install -d -m 0700 "$BLOGGER_PUBLISH_STATE_DIR"
fi
[[ "$(stat -c '%a:%u:%g' "$BLOGGER_PUBLISH_STATE_DIR")" == "700:$OWNER_UID:$OWNER_GID" ]] || {
  echo "Blogger publishing state ownership or permissions are not secure." >&2
  exit 25
}
printf 'PASS: persistent /data mount verified; isolated video/federation spools and separate D1 journal state directory prepared; '
stat -c 'owner=%u:%g mode=%a path=%n' "$WORKER_ROOT" "$SPOOL_DIR" "$FEDERATION_ROOT" "$FEDERATION_SPOOL_DIR" "$JOURNAL_ROOT" "$BLOGGER_PUBLISH_ROOT" "$BLOGGER_PUBLISH_STATE_DIR"
df -h "$DATA_ROOT" | tail -n 1
