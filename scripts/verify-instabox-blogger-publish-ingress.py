#!/usr/bin/env python3
"""Verify Cloudflare Access + HMAC reaches the VPS Blogger relay safely."""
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

URL = "https://ingest.blueski.top/v1/publish/readyz"
PATH = "/v1/publish/readyz"


def verify() -> None:
    client_id = os.environ.get("BLOGGER_PUBLISH_ACCESS_CLIENT_ID", "").strip()
    client_secret = os.environ.get("BLOGGER_PUBLISH_ACCESS_CLIENT_SECRET", "").strip()
    hmac_key = os.environ.get("BLOGGER_PUBLISH_HMAC_KEY", "")
    if not client_id or not client_secret or len(hmac_key.encode()) < 32:
        raise RuntimeError("Blogger publish private-ingress credentials are incomplete")
    body = b"{}"
    timestamp = str(int(time.time()))
    nonce = secrets.token_hex(16)
    digest = hashlib.sha256(body).hexdigest()
    canonical = "\n".join(("POST", PATH, timestamp, nonce, digest)).encode()
    signature = hmac.new(hmac_key.encode(), canonical, hashlib.sha256).hexdigest()
    request = urllib.request.Request(
        URL, data=body, method="POST",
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
    except (urllib.error.URLError, TimeoutError, OSError):
        raise RuntimeError("Blogger publish private-ingress transport failed") from None
    if status != 200:
        raise RuntimeError(f"Blogger publish readiness probe returned HTTP {status}, expected 200")
    try:
        result = json.loads(payload)
    except Exception:
        raise RuntimeError("Blogger publish readiness probe returned non-JSON response") from None
    if not isinstance(result, dict) or result.get("ready") is not True or result.get("publish_state_mutated") is not False or result.get("role") != "blogger-publish-relay":
        raise RuntimeError("Blogger publish readiness response did not confirm the safe relay")
    print("PASS: Cloudflare Access, Tunnel, VPS gateway and signed Blogger publishing relay are reachable; no Blogger post or durable receipt was created.")


if __name__ == "__main__":
    try:
        verify()
    except Exception as exc:
        print(f"Blogger publish ingress verification failed: {exc}", file=sys.stderr)
        raise SystemExit(1)
