#!/usr/bin/env python3
"""Send one validated InstaBox machine-exec JSON request.

Reads the JSON request from stdin and sends a fixed-length HTTP request.
The token is read only from INSTABOX_API_KEY and is never logged.
"""
from __future__ import annotations

import json
import os
import sys
import urllib.error
import urllib.request


def fail(message: str, code: int = 2) -> "NoReturn":
    print(message, file=sys.stderr)
    raise SystemExit(code)


def main() -> int:
    if len(sys.argv) != 2 or not sys.argv[1].strip():
        fail("usage: instabox-exec.py MACHINE_ID < request.json")
    machine_id = sys.argv[1].strip()
    token = os.environ.get("INSTABOX_API_KEY", "").strip()
    if not token:
        fail("INSTABOX_API_KEY is not set")
    try:
        raw = sys.stdin.buffer.read()
        payload = json.loads(raw)
    except (json.JSONDecodeError, UnicodeDecodeError) as exc:
        fail(f"invalid InstaBox exec JSON: {exc}")
    if not isinstance(payload, dict):
        fail("InstaBox exec payload must be a JSON object")
    has_cmd = isinstance(payload.get("cmd"), str) and bool(payload["cmd"])
    argv = payload.get("argv")
    has_argv = isinstance(argv, list) and bool(argv) and all(isinstance(x, str) for x in argv) and bool(argv[0])
    if has_cmd == has_argv:
        fail("InstaBox exec payload must contain exactly one non-empty cmd or argv")
    base = os.environ.get("INSTABOX_API_BASE_URL", "https://api.instabox.sh").rstrip("/")
    url = f"{base}/v1/machines/{machine_id}/exec"
    request = urllib.request.Request(
        url,
        data=raw,
        headers={
            "Authorization": f"Bearer {token}",
            "Accept": "application/json",
            "Content-Type": "application/json",
            "Content-Length": str(len(raw)),
        },
        method="POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=160) as response:
            body = response.read()
            sys.stdout.buffer.write(body)
            sys.stdout.buffer.flush()
            return 0 if 200 <= response.status < 300 else 22
    except urllib.error.HTTPError as exc:
        body = exc.read()
        if body:
            sys.stdout.buffer.write(body)
            sys.stdout.buffer.flush()
        print(f"InstaBox exec returned HTTP {exc.code}", file=sys.stderr)
        return 22
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        fail(f"InstaBox exec transport failed; execution outcome may be unknown: {exc}", 23)


if __name__ == "__main__":
    raise SystemExit(main())
