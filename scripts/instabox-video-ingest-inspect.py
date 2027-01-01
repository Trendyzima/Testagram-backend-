#!/usr/bin/env python3
"""Read-only InstaBox API inspection for the bounded Blogger video-ingest worker.

The only remote execution payload is a fixed, non-mutating diagnostic command.
This script never wakes, starts, stops, deploys, pulls, prunes or changes a machine.
"""
from __future__ import annotations

import json
import os
import re
import sys
import urllib.error
import urllib.request

API = "https://api.instabox.sh"
MACHINE_ID = re.compile(r"^m_[a-z2-7]{26}$")
REMOTE_INSPECTION = r"""set +e
printf '%s\n' '=== HOST ==='
hostname
date -u +'%Y-%m-%dT%H:%M:%SZ'
uname -srmo
uptime
printf '%s\n' '=== CAPACITY AND /data ==='
df -hT / /data /data/blueski-video-ingest/spool 2>&1
free -h 2>&1
if test -d /data; then
  du -x -h --max-depth=1 /data 2>&1 | head -n 40
  printf '%s\n' '=== /data TOP-LEVEL ENTRIES (METADATA ONLY) ==='
  find /data -mindepth 1 -maxdepth 1 -printf 'entry_type=%y owner=%u:%g mode=%m bytes=%s path=%p\n' 2>/dev/null | head -n 100
  find /data -mindepth 1 -maxdepth 2 -type d -printf 'data_dir=%u:%g mode=%m path=%p\n' 2>/dev/null | head -n 80
else
  printf '%s\n' 'data_mount=absent'
fi
printf '%s\n' '=== WORKSPACE REPOSITORY MIRRORS (READ ONLY METADATA) ==='
if test -d /data/workspace; then
  find /data/workspace -mindepth 2 -maxdepth 6 -name .git -print 2>/dev/null | head -n 40 | while IFS= read -r git_marker; do
    repo_path="${git_marker%/.git}"
    printf 'repo_path=%s\n' "$repo_path"
    git -C "$repo_path" rev-parse --show-toplevel 2>/dev/null | sed 's#^#repo_root=#'
    git -C "$repo_path" branch --show-current 2>/dev/null | sed 's#^#branch=#'
    git -C "$repo_path" rev-parse --short HEAD 2>/dev/null | sed 's#^#head=#'
    git -C "$repo_path" remote 2>/dev/null | while IFS= read -r remote_name; do
      remote_url="$(git -C "$repo_path" remote get-url "$remote_name" 2>/dev/null)"
      safe_url="$(printf '%s' "$remote_url" | sed -E 's#https?://[^/@]+@#https://[REDACTED]@#g; s#[?#].*$##')"
      printf 'remote=%s url=%s\n' "$remote_name" "$safe_url"
    done
  done
else
  printf '%s\n' 'workspace_directory=absent'
fi
printf '%s\n' '=== PROCESSES (NO COMMAND-LINE ARGUMENTS) ==='
ps -eo pid,ppid,user,stat,comm --sort=pid | head -n 100
printf '%s\n' '=== PORT 3000 LISTENER ==='
ss -ltnp 'sport = :3000' 2>&1
printf '%s\n' '=== DOCKER ==='
docker version --format 'server={{.Server.Version}}' 2>&1
docker ps -a --no-trunc --format 'container={{.Names}} image={{.Image}} status={{.Status}} ports={{.Ports}}' 2>&1
docker images --no-trunc --format 'image={{.Repository}} tag={{.Tag}} id={{.ID}} size={{.Size}}' 2>&1 | head -n 40
docker info --format 'docker_root={{.DockerRootDir}} storage_driver={{.Driver}}' 2>&1
if docker inspect testagram-video-feed-ingest >/dev/null 2>&1; then
  printf '%s\n' '=== VIDEO WORKER CONTAINER ==='
  docker inspect --format 'state={{.State.Status}} image={{.Config.Image}} image_id={{.Image}} readonly_root={{.HostConfig.ReadonlyRootfs}} memory_bytes={{.HostConfig.Memory}} nano_cpus={{.HostConfig.NanoCpus}} pids_limit={{.HostConfig.PidsLimit}} restart_count={{.RestartCount}}' testagram-video-feed-ingest 2>&1
  printf '%s\n' '=== WORKER LOCAL HEALTH ==='
  curl --silent --show-error --max-time 4 --output /tmp/blueski-health.json --write-out 'healthz_http=%{http_code}\n' http://127.0.0.1:8788/healthz 2>&1
  cat /tmp/blueski-health.json 2>/dev/null
  curl --silent --show-error --max-time 4 --output /tmp/blueski-ready.json --write-out 'readyz_http=%{http_code}\n' http://127.0.0.1:8788/readyz 2>&1
  cat /tmp/blueski-ready.json 2>/dev/null
  rm -f /tmp/blueski-health.json /tmp/blueski-ready.json
else
  printf '%s\n' 'video_worker_container=absent'
fi
printf '%s\n' '=== BLOGGER PUBLISH RELAY CONFIGURATION (NON-SECRET) ==='
if docker inspect testagram-video-feed-ingest-app >/dev/null 2>&1; then
  # Filter the one non-secret feature flag in-process; never print the full
  # container environment or any secret value.
  docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' testagram-video-feed-ingest-app 2>/dev/null |
    awk -F= '$1=="BLOGGER_PUBLISH_RELAY_ENABLED" {value=$2} END {
      if (value=="true") print "blogger_publish_relay=enabled"
      else if (value=="false" || value=="") print "blogger_publish_relay=disabled_or_unset"
      else print "blogger_publish_relay=invalid_value"
    }'
  docker inspect --format '{{range .Mounts}}{{if eq .Destination "/data/blueski-blogger-publish/state"}}blogger_publish_state_mount=present rw={{.RW}}{{end}}{{if eq .Destination "/run/secrets/blogger_publish_access_client_id"}}blogger_publish_access_id_mount=present{{end}}{{if eq .Destination "/run/secrets/blogger_publish_access_client_secret"}}blogger_publish_access_secret_mount=present{{end}}{{if eq .Destination "/run/secrets/blogger_publish_hmac_key"}}blogger_publish_hmac_mount=present{{end}}{{end}}' testagram-video-feed-ingest-app 2>&1
else
  printf '%s\n' 'blogger_publish_relay_container=absent'
fi
printf '%s\n' '=== PRIVATE WORKER CREDENTIAL METADATA (NO VALUES) ==='
if test -e /data/blueski-video-ingest/ingest_hmac_key; then
  stat -c 'hmac_key_file_type=%F owner=%u:%g mode=%a bytes=%s path=%n' /data/blueski-video-ingest/ingest_hmac_key 2>&1
else
  printf '%s\n' 'hmac_key_file=absent'
fi
if command -v cloudflared >/dev/null 2>&1; then
  printf 'cloudflared_binary=%s\n' "$(command -v cloudflared)"
else
  printf '%s\n' 'cloudflared_binary=absent'
fi
printf '%s\n' '=== SPOOL ==='
if test -d /data/blueski-video-ingest/spool; then
  du -sh /data/blueski-video-ingest/spool 2>&1
  find /data/blueski-video-ingest/spool -maxdepth 1 -type f -name '*.json' | wc -l | awk '{print "manifest_files=" $1}'
else
  printf '%s\n' 'spool_directory=absent'
fi
printf '%s\n' '=== END READ-ONLY INSPECTION ==='
"""

def fail(message: str, code: int = 2) -> "NoReturn":
    print(message, file=sys.stderr)
    raise SystemExit(code)


def request_json(path: str, *, key: str, auth: str, method: str = "GET", payload: dict | None = None) -> dict:
    data = json.dumps(payload, separators=(",", ":")).encode() if payload is not None else None
    headers = {"Accept": "application/json"}
    if key:
        headers["X-API-Key"] = key
    if auth:
        headers["Authorization"] = f"Bearer {auth}"
    if data is not None:
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(API + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=110) as response:
            raw = response.read(2 * 1024 * 1024 + 1)
            if len(raw) > 2 * 1024 * 1024:
                fail("InstaBox API response exceeded the 2 MiB safety limit.")
            value = json.loads(raw)
            if not isinstance(value, dict):
                fail("InstaBox API returned a non-object response.")
            return value
    except urllib.error.HTTPError as exc:
        # Discard provider error bodies; they may contain request metadata.
        exc.read(8192)
        fail(f"InstaBox API returned HTTP {exc.code}.")
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        fail(f"InstaBox API transport failed: {exc}", 23)
    except json.JSONDecodeError as exc:
        fail(f"InstaBox API returned invalid JSON: {exc}")


def main() -> int:
    exec_key = os.environ.get("INSTABOX_API_KEY", "").strip()
    # Reuse the existing full-access key for GET requests when no separate
    # read-only key is configured. Neither key is ever printed.
    readonly_key = os.environ.get("INSTABOX_READONLY_API_KEY", "").strip() or exec_key
    machine_name = os.environ.get("INSTABOX_MACHINE_NAME", "lucky-tiger-0935").strip()
    if not exec_key:
        fail("Missing INSTABOX_API_KEY; the existing InstaBox machine API key is not configured.")
    if not machine_name or len(machine_name) > 128:
        fail("Invalid INSTABOX_MACHINE_NAME.")

    # InstaBox documents unique machine names as valid {id} path values.
    machine = request_json(f"/v1/machines/{machine_name}", key=readonly_key, auth="")
    if machine.get("name") != machine_name:
        fail("InstaBox returned a different machine identity than requested.")
    machine_id = machine.get("id")
    if not isinstance(machine_id, str) or not MACHINE_ID.fullmatch(machine_id):
        fail("InstaBox returned a machine ID outside the documented format.")

    state = machine.get("state")
    desired = machine.get("desiredState")
    auto_suspended_at = machine.get("autoSuspendedAt")
    snapshot = {
        "machine_name": machine_name,
        "machine_id": machine_id,
        "state": state,
        "desired_state": desired,
        "operation_id_present": bool(machine.get("operationId")),
        "auto_suspended_at": auto_suspended_at,
        "cooldown_until": machine.get("cooldownUntil"),
        "cooldown_reason": machine.get("cooldownReason"),
        "auto_suspend_after_seconds": machine.get("autoSuspendAfterSeconds"),
        "max_run_minutes": machine.get("maxRunMinutes"),
        "run_started_at": machine.get("runStartedAt"),
        "spec": machine.get("spec"),
        "storage": machine.get("storage"),
        "runtime_ready": (machine.get("runtime") or {}).get("ready") if isinstance(machine.get("runtime"), dict) else None,
        "inspection_mode": "read-only remote diagnostics"
    }
    print(json.dumps(snapshot, sort_keys=True))
    if state == "suspended" and auto_suspended_at and not machine.get("operationId"):
        print("machine_lifecycle=provider_auto_pause; recovery_action=authenticated_exec_auto_resume")
        return 0
    if state != "running":
        fail(f"Machine state is {state!r}; no provider-confirmed idle auto-pause marker is present, so inspection will not change lifecycle.")

    result = request_json(
        f"/v1/machines/{machine_id}/exec",
        key="",
        auth=exec_key,
        method="POST",
        payload={"argv": ["bash", "-lc", REMOTE_INSPECTION], "timeoutSeconds": 90},
    )
    stdout = result.get("stdout", "")
    stderr = result.get("stderr", "")
    exit_code = result.get("exitCode")
    timed_out = result.get("timedOut", False)
    truncated = result.get("truncated", False)
    if isinstance(stdout, str):
        print(stdout[:24000])
    if isinstance(stderr, str) and stderr:
        print("REMOTE_STDERR: " + stderr[:4000], file=sys.stderr)
    print(json.dumps({
        "exec_exit_code": exit_code,
        "timed_out": timed_out,
        "output_truncated": truncated,
        "inspection_completed": exit_code == 0 and timed_out is False,
    }, sort_keys=True))
    if exit_code != 0 or timed_out is True:
        fail("Remote read-only inspection did not complete successfully.", 1)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
