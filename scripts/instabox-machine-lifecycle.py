#!/usr/bin/env python3
"""Choose a safe InstaBox deployment lifecycle action from one machine snapshot."""
from __future__ import annotations

import json
import sys
from datetime import datetime, timezone


def timestamp(value: object, field: str) -> datetime | None:
    if value in (None, ""):
        return None
    if not isinstance(value, str):
        raise ValueError(f"{field} must be an RFC3339 timestamp")
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError as exc:
        raise ValueError(f"{field} is not a valid RFC3339 timestamp") from exc
    if parsed.tzinfo is None:
        raise ValueError(f"{field} must include a timezone")
    return parsed.astimezone(timezone.utc)


def decide(machine: dict, now: datetime | None = None) -> dict:
    if not isinstance(machine, dict):
        raise ValueError("machine response must be a JSON object")
    state = machine.get("state")
    desired = machine.get("desiredState")
    if not isinstance(state, str) or not state or not isinstance(desired, str) or not desired:
        raise ValueError("machine state and desiredState are required")

    if desired != "running":
        raise ValueError(
            f"respecting provider/operator intent: desiredState={desired}; "
            "deployment will not wake, resume or start this machine"
        )

    operation_id = machine.get("operationId")
    if operation_id:
        if state in {"starting", "resuming"}:
            return {"ok": True, "action": "wait", "reason": f"provider operation {operation_id} is already active"}
        raise ValueError(f"provider operation {operation_id} is active in state {state}; retry deployment after it completes")

    current = (now or datetime.now(timezone.utc)).astimezone(timezone.utc)
    cooldown_until = timestamp(machine.get("cooldownUntil"), "cooldownUntil")
    if cooldown_until and cooldown_until > current:
        seconds = max(1, int((cooldown_until - current).total_seconds() + 0.999))
        raise ValueError(
            f"InstaBox provider cooldown is active until {cooldown_until.isoformat()}; "
            f"retry deployment in approximately {seconds}s"
        )

    if state == "running":
        return {"ok": True, "action": "none", "reason": "machine is already running"}
    if state == "stopped":
        return {"ok": True, "action": "start", "reason": "unexpected stopped state with desiredState=running"}
    if state == "suspended":
        auto_suspended_at = timestamp(machine.get("autoSuspendedAt"), "autoSuspendedAt")
        if not auto_suspended_at:
            raise ValueError(
                "machine is suspended without the provider autoSuspendedAt marker; "
                "this may be an intentional operator pause, so deployment will not resume it"
            )
        return {"ok": True, "action": "wake", "reason": "provider-confirmed automatic idle suspension"}
    if state in {"starting", "resuming"}:
        raise ValueError(f"machine is {state} without an operation ID; refusing a duplicate lifecycle request")
    if state in {"stopping", "suspending", "deleting", "deleted", "error", "creating"}:
        raise ValueError(f"machine state {state} is not safe for deployment")
    raise ValueError(f"unrecognized InstaBox machine state {state!r}; refusing lifecycle action")


def main() -> int:
    try:
        machine = json.load(sys.stdin)
        result = decide(machine)
    except (json.JSONDecodeError, UnicodeDecodeError, ValueError) as exc:
        print(json.dumps({"ok": False, "error": str(exc)}, sort_keys=True))
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
