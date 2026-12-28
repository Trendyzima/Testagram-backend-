#!/usr/bin/env python3
"""Wake the bounded video-ingest VPS after provider-confirmed idle auto-pause."""
from __future__ import annotations

import json
import os
import sys
import time
import urllib.error
import urllib.request

API = "https://api.instabox.sh"


def request(path: str, key: str, method: str = "GET", payload: dict | None = None, idem: str | None = None) -> dict:
    data = json.dumps(payload or {}, separators=(",", ":")).encode() if method != "GET" else None
    headers = {"Accept": "application/json", "X-API-Key": key}
    if data is not None:
        headers["Content-Type"] = "application/json"
    if idem:
        headers["Idempotency-Key"] = idem
    req = urllib.request.Request(API + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=35) as response:
            value = json.loads(response.read(1024 * 1024))
    except urllib.error.HTTPError as exc:
        body = exc.read(4096)
        try:
            detail = json.loads(body)
        except Exception:
            detail = {}
        if exc.code == 409 and detail.get("error", {}).get("code") == "operation_conflict":
            return {"operation": {"id": detail.get("error", {}).get("operationId")}, "conflict": True}
        raise RuntimeError(f"InstaBox API HTTP {exc.code}") from None
    if not isinstance(value, dict):
        raise RuntimeError("InstaBox API returned a non-object response")
    return value


def main() -> int:
    key = os.environ.get("INSTABOX_API_KEY", "").strip()
    name = os.environ.get("INSTABOX_MACHINE_NAME", "lucky-tiger-0935").strip()
    run_id = os.environ.get("GITHUB_RUN_ID", "manual")
    attempt = os.environ.get("GITHUB_RUN_ATTEMPT", "1")
    if not key:
        raise RuntimeError("INSTABOX_API_KEY is required")
    machine = request(f"/v1/machines/{name}", key)
    if machine.get("name") != name:
        raise RuntimeError("InstaBox machine identity mismatch")
    state = machine.get("state")
    if state == "running" and (machine.get("runtime") or {}).get("ready") is True:
        print(json.dumps({"machine": name, "state": state, "ready": True, "action": "none"}))
        return 0
    if machine.get("operationId"):
        operation_id = machine["operationId"]
        current_operation = request(f"/v1/operations/{operation_id}", key)
        operation = current_operation.get("operation") or current_operation
        operation_machine_id = operation.get("machineId") or operation.get("machine_id")
        if operation_machine_id and operation_machine_id != machine.get("id"):
            raise RuntimeError("Active provider operation belongs to a different machine")
    else:
        if state != "suspended" or not machine.get("autoSuspendedAt"):
            raise RuntimeError("Refusing wake: provider has not marked this as an automatic idle pause")
        cooldown_until = machine.get("cooldownUntil")
        if cooldown_until:
            from datetime import datetime, timezone
            try:
                cooldown = datetime.fromisoformat(str(cooldown_until).replace("Z", "+00:00"))
                if cooldown.tzinfo is None:
                    raise ValueError("timezone missing")
            except ValueError:
                raise RuntimeError("Provider cooldown timestamp is invalid; refusing wake") from None
            if cooldown.astimezone(timezone.utc) > datetime.now(timezone.utc):
                raise RuntimeError("Provider cooldown is active; retry after cooldownUntil")
        response = request(
            f"/v1/machines/{machine['id']}/wake",
            key,
            method="POST",
            payload={},
            idem=f"blueski-video-ingest-wake-{run_id}-{attempt}",
        )
        operation_id = (response.get("operation") or {}).get("id") or response.get("id")
        immediate = response.get("machine") or response
        if not operation_id and immediate.get("state") == "running" and (immediate.get("runtime") or {}).get("ready"):
            print(json.dumps({"machine": name, "state": "running", "ready": True, "action": "wake"}))
            return 0
        if not isinstance(operation_id, str) or not operation_id:
            raise RuntimeError("Wake response contained neither an operation ID nor a ready machine")
    for _ in range(90):
        operation = request(f"/v1/operations/{operation_id}", key)
        op_state = operation.get("state")
        if op_state == "failed":
            raise RuntimeError("InstaBox wake operation failed")
        if op_state == "succeeded":
            break
        time.sleep(5)
    else:
        raise RuntimeError("InstaBox wake operation timed out")
    for _ in range(60):
        machine = request(f"/v1/machines/{name}", key)
        runtime = machine.get("runtime") or {}
        if machine.get("state") == "running" and runtime.get("ready") is True:
            print(json.dumps({"machine": name, "state": "running", "ready": True, "action": "wake"}))
            return 0
        if machine.get("state") == "error":
            raise RuntimeError("InstaBox machine entered error state after wake")
        time.sleep(5)
    raise RuntimeError("InstaBox machine did not become ready within 300 seconds")


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Exception as exc:
        print(f"InstaBox wake failed: {exc}", file=sys.stderr)
        raise SystemExit(1)
