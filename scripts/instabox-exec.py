#!/usr/bin/env python3
"""Send one validated InstaBox machine-exec JSON request using a fixed-length body."""
from __future__ import annotations
import json
import os
import re
import sys
import urllib.error
import urllib.request


def fail(message: str, code: int = 2) -> "NoReturn":
    print(message, file=sys.stderr)
    raise SystemExit(code)


def main() -> int:
    if len(sys.argv) not in (2, 3) or not sys.argv[1].strip():
        fail("usage: instabox-exec.py MACHINE_ID [TIMEOUT_SECONDS] < request.json")
    machine_id = sys.argv[1].strip()
    if not re.fullmatch(r"[A-Za-z0-9_-]{1,128}", machine_id):
        fail("invalid InstaBox machine ID")
    try:
        timeout = float(sys.argv[2]) if len(sys.argv) == 3 else 160.0
        if not 1 <= timeout <= 300:
            raise ValueError("timeout outside 1..300 seconds")
    except ValueError as exc:
        fail(f"invalid InstaBox exec timeout: {exc}")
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
    cmd = payload.get("cmd")
    argv = payload.get("argv")
    if "cmd" in payload and not isinstance(cmd, str):
        fail("InstaBox exec cmd must be a string")
    if "argv" in payload and not isinstance(argv, list):
        fail("InstaBox exec argv must be an array of strings")
    if isinstance(argv, list) and not all(isinstance(x, str) for x in argv):
        fail("InstaBox exec argv must contain only strings")
    has_cmd = isinstance(cmd, str) and bool(cmd)
    has_argv = isinstance(argv, list) and bool(argv) and bool(argv[0])
    if has_cmd == has_argv:
        fail("InstaBox exec payload must contain exactly one non-empty cmd or argv")
    base = os.environ.get("INSTABOX_API_BASE_URL", "https://api.instabox.sh").rstrip("/")
    request = urllib.request.Request(
        f"{base}/v1/machines/{machine_id}/exec",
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
        with urllib.request.urlopen(request, timeout=timeout) as response:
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
