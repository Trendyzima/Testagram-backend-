#!/usr/bin/env python3
"""Verify the private Cloudflare Access + HMAC path to the VPS D1 journal.

Sends one deliberately invalid command envelope. The journal must authenticate
the request and then reject the envelope before any command can be persisted.
"""
from __future__ import annotations

import hashlib
import hmac
import json
import os
import secrets
import sys
import time
import urllib.error
import urllib.request

URL = "https://ingest.blueski.top/v1/journal/commands"


def verify() -> None:
    client_id = os.environ.get("D1_JOURNAL_ACCESS_CLIENT_ID", "").strip()
    client_secret = os.environ.get("D1_JOURNAL_ACCESS_CLIENT_SECRET", "").strip()
    hmac_key = os.environ.get("D1_JOURNAL_HMAC_KEY", "")
    if not client_id or not client_secret or len(hmac_key.encode()) < 32:
        raise RuntimeError("D1 journal private-ingress credentials are incomplete")
    body = b"{}"
    timestamp = str(int(time.time()))
    nonce = secrets.token_hex(16)
    digest = hashlib.sha256(body).hexdigest()
    canonical = "\n".join(("POST", "/v1/journal/commands", timestamp, nonce, digest)).encode()
    signature = hmac.new(hmac_key.encode(), canonical, hashlib.sha256).hexdigest()
    request = urllib.request.Request(
        URL,
        data=body,
        method="POST",
        headers={
            "Accept": "application/json",
            "Content-Type": "application/json",
            "Cache-Control": "no-store",
            "CF-Access-Client-Id": client_id,
            "CF-Access-Client-Secret": client_secret,
            "X-Testagram-Timestamp": timestamp,
            "X-Testagram-Nonce": nonce,
            "X-Testagram-Signature": signature,
        },
    )
    try:
        with urllib.request.urlopen(request, timeout=12) as response:
            status = response.status
            payload = response.read(4096)
    except urllib.error.HTTPError as exc:
        status = exc.code
        payload = exc.read(4096)
    except (urllib.error.URLError, TimeoutError, OSError) as exc:
        raise RuntimeError("D1 journal private-ingress transport failed") from None
    if status != 400:
        raise RuntimeError(f"D1 journal private-ingress probe returned HTTP {status}, expected authenticated HTTP 400")
    try:
        result = json.loads(payload)
    except Exception:
        raise RuntimeError("D1 journal private-ingress probe returned non-JSON rejection") from None
    if not isinstance(result, dict) or result.get("error") != "invalid_command":
        raise RuntimeError("D1 journal private-ingress probe did not reach the authenticated command validator")
    print("PASS: Cloudflare Access, tunnel, gateway, D1 journal and HMAC authentication are reachable; invalid probe was rejected before command persistence.")


if __name__ == "__main__":
    try:
        verify()
    except Exception as exc:
        print(f"D1 journal private-ingress verification failed: {exc}", file=sys.stderr)
        raise SystemExit(1)
