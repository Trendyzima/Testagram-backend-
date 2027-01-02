#!/usr/bin/env python3
"""Allow scheduled storage maintenance only on an already-running InstaBox VPS."""
from __future__ import annotations

import json
import os
import sys
import urllib.error
import urllib.request

API = "https://api.instabox.sh"


def check(key: str, name: str) -> dict:
    request = urllib.request.Request(
        f"{API}/v1/machines/{name}",
        headers={"Accept": "application/json", "X-API-Key": key},
        method="GET",
    )
    try:
        with urllib.request.urlopen(request, timeout=20) as response:
            data = json.loads(response.read(1024 * 1024))
    except urllib.error.HTTPError as exc:
        raise RuntimeError(f"InstaBox machine status returned HTTP {exc.code}") from None
    except (urllib.error.URLError, TimeoutError, OSError, json.JSONDecodeError):
        raise RuntimeError("InstaBox machine status could not be verified") from None
    if not isinstance(data, dict) or data.get("name") != name or not data.get("id"):
        raise RuntimeError("InstaBox machine identity could not be verified")
    runtime = data.get("runtime") or {}
    ready = data.get("state") == "running" and runtime.get("ready") is True
    return {"name": name, "state": data.get("state"), "ready": ready}


def main() -> int:
    key = os.environ.get("INSTABOX_API_KEY", "").strip()
    name = os.environ.get("INSTABOX_MACHINE_NAME", "lucky-tiger-0935").strip()
    output = os.environ.get("GITHUB_OUTPUT")
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if not key or not name:
        raise RuntimeError("InstaBox credentials and machine name are required")
    result = check(key, name)
    run = "true" if result["ready"] else "false"
    if output:
        with open(output, "a", encoding="utf-8") as stream:
            stream.write(f"run_refresh={run}\n")
    message = (
        f"Machine {name} is running and provider-ready; bounded storage refresh is allowed."
        if result["ready"]
        else f"Machine {name} is {result['state']!r} or not runtime-ready; refresh skipped without waking it."
    )
    print(message)
    if summary:
        with open(summary, "a", encoding="utf-8") as stream:
            stream.write(f"## InstaBox storage refresh\n- {message}\n")
    return 0


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Exception as exc:
        print(f"Storage refresh preflight failed: {exc}", file=sys.stderr)
        raise SystemExit(1)
