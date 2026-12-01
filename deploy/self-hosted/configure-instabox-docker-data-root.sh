#!/usr/bin/env bash
# Move Docker's complete state directory to InstaBox's persistent /data disk.
# The old directory is retained for rollback; this script never prunes data.
set -Eeuo pipefail
umask 077

CONFIRMATION='MOVE-TESTAGRAM-DOCKER-DATA-TO-PERSISTENT-DISK'
if [[ "$(id -u)" -ne 0 ]]; then
  echo "Run this script as root (for example: sudo bash $0)." >&2
  exit 2
fi

command -v docker >/dev/null 2>&1 || { echo "Docker is required." >&2; exit 1; }
command -v systemctl >/dev/null 2>&1 || { echo "systemd is required to manage Docker safely." >&2; exit 1; }
command -v python3 >/dev/null 2>&1 || { echo "Python 3 is required to preserve daemon.json settings." >&2; exit 1; }
mountpoint -q /data || { echo "/data is not a mounted persistent disk; refusing migration." >&2; exit 1; }

source_root="$(docker info --format '{{.DockerRootDir}}')"
[[ "$source_root" == /* && -d "$source_root" ]] || { echo "Docker returned an invalid data root." >&2; exit 1; }
source_root="$(realpath "$source_root")"
target_root=/data/docker
if [[ "$source_root" == "$target_root" ]]; then
  echo "Docker already stores all images, containers and named volumes on /data/docker."
  exit 0
fi
if [[ "$source_root" == "$target_root"/* || "$target_root" == "$source_root"/* ]]; then
  echo "Source and target Docker data roots overlap; refusing migration." >&2
  exit 1
fi
if [[ "${1:-}" != "--confirm" && "${TESTAGRAM_CONFIRM_DOCKER_DATA_ROOT_MIGRATION:-}" != "$CONFIRMATION" ]]; then
  echo "Pass --confirm or set TESTAGRAM_CONFIRM_DOCKER_DATA_ROOT_MIGRATION=$CONFIRMATION to authorize the Docker downtime and copy." >&2
  exit 1
fi
if [[ -e "$target_root" ]] && [[ -n "$(find "$target_root" -mindepth 1 -maxdepth 1 -print -quit 2>/dev/null)" ]]; then
  echo "$target_root already contains data and is not the active Docker root; refusing to overwrite it." >&2
  exit 1
fi

source_bytes="$(du -s --block-size=1 "$source_root" | awk '{print $1}')"
free_bytes="$(df -PB1 /data | awk 'NR==2 {print $4}')"
required_bytes=$((source_bytes + source_bytes / 5 + 1073741824))
if [[ ! "$source_bytes" =~ ^[0-9]+$ || ! "$free_bytes" =~ ^[0-9]+$ || "$free_bytes" -lt "$required_bytes" ]]; then
  echo "Insufficient /data space: source=${source_bytes:-unknown}B free=${free_bytes:-unknown}B required=${required_bytes:-unknown}B." >&2
  exit 1
fi

mkdir -p /etc/docker "$target_root"
chmod 0711 /data/docker
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
daemon_file=/etc/docker/daemon.json
backup_file="/etc/docker/daemon.json.pre-testagram-$stamp"
if [[ -f "$daemon_file" ]]; then
  cp -a "$daemon_file" "$backup_file"
  python3 - "$daemon_file" "$target_root" <<'PY'
import json, os, sys, tempfile
path, root = sys.argv[1:]
with open(path, encoding="utf-8") as f:
    config = json.load(f)
if not isinstance(config, dict):
    raise SystemExit("Docker daemon.json must contain a JSON object")
config["data-root"] = root
fd, tmp = tempfile.mkstemp(prefix="daemon.json.", dir=os.path.dirname(path), text=True)
try:
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        json.dump(config, f, indent=2, sort_keys=True)
        f.write("\n")
        f.flush()
        os.fsync(f.fileno())
    os.chmod(tmp, 0o600)
    os.replace(tmp, path)
finally:
    if os.path.exists(tmp): os.unlink(tmp)
PY
else
  printf '{\n  "data-root": "%s"\n}\n' "$target_root" > "$daemon_file"
  chmod 0600 "$daemon_file"
  backup_file=''
fi

rollback_config() {
  if [[ -n "$backup_file" && -f "$backup_file" ]]; then
    cp -a "$backup_file" "$daemon_file"
  else
    rm -f "$daemon_file"
  fi
  systemctl start containerd.service >/dev/null 2>&1 || true
  systemctl restart docker.service || true
  systemctl start docker.socket >/dev/null 2>&1 || true
}

# Capture exact IDs and named volumes before stopping Docker. We verify both
# after the switch; if either differs, restore the old daemon configuration.
container_ids="$(docker ps -aq | sort)"
volume_names="$(docker volume ls -q | sort)"
systemctl stop docker.socket >/dev/null 2>&1 || true
systemctl stop docker.service
if ! systemctl stop containerd.service; then
  systemctl start docker.service || true
  systemctl start docker.socket >/dev/null 2>&1 || true
  echo "Could not stop containerd cleanly; original Docker root remains active." >&2
  exit 1
fi
if ! cp -a "$source_root/." "$target_root/"; then
  systemctl start containerd.service || true
  systemctl start docker.service || true
  systemctl start docker.socket || true
  echo "Copy failed. Original Docker root remains intact at $source_root." >&2
  exit 1
fi
if ! systemctl start containerd.service || ! systemctl start docker.service; then
  rollback_config
  echo "Docker failed to start on the persistent disk. Original data remains at $source_root; daemon configuration rolled back." >&2
  exit 1
fi

systemctl start docker.socket >/dev/null 2>&1 || true
actual_root="$(docker info --format '{{.DockerRootDir}}')"
actual_containers="$(docker ps -aq | sort)"
actual_volumes="$(docker volume ls -q | sort)"
if [[ "$actual_root" != "$target_root" || "$actual_containers" != "$container_ids" || "$actual_volumes" != "$volume_names" ]]; then
  systemctl stop docker || true
  rollback_config
  echo "Post-migration Docker verification failed; daemon configuration rolled back. Both data directories were retained." >&2
  exit 1
fi

echo "PASS: Docker now stores containers, images and named volumes on the persistent /data disk."
echo "Original Docker root retained at: $source_root"
echo "Daemon config backup: ${backup_file:-none (new config)}"
echo "Do not delete the old Docker root until application health and PostgreSQL restore checks pass."
