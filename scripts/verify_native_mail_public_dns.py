#!/usr/bin/env python3
"""Verify Testagram's native-mail sender DNS through independent public resolvers.

This is a read-only release gate. It sends no email and changes no DNS records.
"""
from __future__ import annotations

import argparse
import ipaddress
import json
import re
import sys
import time
from typing import Any, Callable
from urllib.parse import urlencode
from urllib.request import Request, urlopen

RESOLVERS = (
    ("Cloudflare", "https://cloudflare-dns.com/dns-query"),
    ("Google", "https://dns.google/resolve"),
)
DNS_TYPES = {"A": 1, "MX": 15, "TXT": 16}
MAX_ATTEMPTS = 12
RETRY_SECONDS = 5


def normalize_txt(value: str) -> str:
    """Join DNS TXT character-strings without introducing spaces."""
    chunks = re.findall(r'"((?:[^"\\]|\\.)*)"', value)
    if chunks:
        return "".join(chunks)
    return value.strip('"')


def lookup_dns(endpoint: str, name: str, record_type: str) -> dict[str, Any]:
    query = urlencode({"name": name, "type": DNS_TYPES[record_type]})
    request = Request(
        endpoint + "?" + query,
        headers={"Accept": "application/dns-json", "User-Agent": "Testagram-native-mail-dns-check/1"},
    )
    with urlopen(request, timeout=8) as response:
        if response.status != 200:
            raise RuntimeError(f"DNS resolver returned HTTP {response.status}")
        result = json.loads(response.read().decode("utf-8"))
    if result.get("Status") != 0:
        raise RuntimeError(f"DNS lookup for {name} {record_type} returned status {result.get('Status')}")
    return result


def answers(result: dict[str, Any], record_type: str) -> list[str]:
    return [
        str(record.get("data", ""))
        for record in result.get("Answer", [])
        if record.get("type") == DNS_TYPES[record_type]
    ]


def verify_resolver(
    endpoint: str,
    expected_ipv4: str,
    expected_dkim_public_key: str,
    lookup: Callable[[str, str, str], dict[str, Any]] = lookup_dns,
) -> list[str]:
    a_records = answers(lookup(endpoint, "mail.testagram.site", "A"), "A")
    if len(a_records) != 1 or a_records[0] != expected_ipv4:
        raise RuntimeError("mail.testagram.site A record does not match the verified InstaBox egress IPv4")

    mx_records = answers(lookup(endpoint, "bounces.testagram.site", "MX"), "MX")
    mx_hosts = [record.split()[-1].rstrip(".").lower() for record in mx_records if record.split()]
    if len(mx_hosts) < 3 or any("mx.cloudflare.net" not in host for host in mx_hosts):
        raise RuntimeError("bounces.testagram.site does not publish all Cloudflare Email Routing MX hosts")

    spf_records = [
        normalize_txt(record)
        for record in answers(lookup(endpoint, "bounces.testagram.site", "TXT"), "TXT")
        if normalize_txt(record).lower().startswith("v=spf1")
    ]
    if len(spf_records) != 1:
        raise RuntimeError("bounces.testagram.site must publish exactly one SPF TXT record")
    spf_terms = spf_records[0].split()
    if f"ip4:{expected_ipv4}" not in spf_terms or "include:_spf.mx.cloudflare.net" not in spf_terms:
        raise RuntimeError("bounce SPF does not authorize the verified InstaBox IP and Cloudflare Email Routing")

    dkim_records = [
        normalize_txt(record)
        for record in answers(lookup(endpoint, "tg2026._domainkey.testagram.site", "TXT"), "TXT")
        if normalize_txt(record).lower().startswith("v=dkim1")
    ]
    if len(dkim_records) != 1 or f"p={expected_dkim_public_key}" not in dkim_records[0]:
        raise RuntimeError("Testagram tg2026 DKIM public key is not visible through the public resolver")

    dmarc_records = [
        normalize_txt(record)
        for record in answers(lookup(endpoint, "_dmarc.testagram.site", "TXT"), "TXT")
        if normalize_txt(record).lower().startswith("v=dmarc1")
    ]
    if len(dmarc_records) != 1:
        raise RuntimeError("_dmarc.testagram.site must publish exactly one DMARC policy")

    return ["mail A", "bounce MX", "bounce SPF", "Testagram DKIM", "DMARC"]


def verify_public_dns(
    expected_ipv4: str,
    expected_dkim_public_key: str,
    lookup: Callable[[str, str, str], dict[str, Any]] = lookup_dns,
    sleep: Callable[[float], None] = time.sleep,
) -> dict[str, Any]:
    address = ipaddress.ip_address(expected_ipv4)
    if address.version != 4 or not address.is_global:
        raise ValueError("expected InstaBox mail egress must be a globally routable IPv4")
    if not re.fullmatch(r"[A-Za-z0-9+/=]{300,}", expected_dkim_public_key):
        raise ValueError("expected Testagram DKIM public key is malformed")

    failures: list[str] = []
    for attempt in range(1, MAX_ATTEMPTS + 1):
        accepted: list[str] = []
        failures = []
        for name, endpoint in RESOLVERS:
            try:
                records = verify_resolver(endpoint, expected_ipv4, expected_dkim_public_key, lookup)
                accepted.append(name)
                if not records:
                    raise RuntimeError("no mail DNS records were validated")
            except Exception as exc:  # resolver propagation/network errors are retried as one gate
                failures.append(f"{name}: {exc}")
        if len(accepted) == len(RESOLVERS):
            return {"status": "accepted", "resolvers": accepted, "records": ["mail A", "bounce MX", "bounce SPF", "Testagram DKIM", "DMARC"]}
        if attempt < MAX_ATTEMPTS:
            sleep(RETRY_SECONDS)
    raise RuntimeError("public native-mail DNS acceptance failed after propagation retries: " + "; ".join(failures))


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ipv4", required=True)
    parser.add_argument("--dkim-public-key", required=True)
    args = parser.parse_args()
    try:
        result = verify_public_dns(args.ipv4, args.dkim_public_key)
    except Exception as exc:
        print(f"Native mail public DNS verification failed: {exc}", file=sys.stderr)
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
