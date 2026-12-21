#!/usr/bin/env python3
"""Bounded public Blogger video-candidate scanner for the temporary InstaBox worker.

This process discovers metadata only. It never downloads video bytes, stores durable
state, handles Google OAuth, or decides whether a post is authorized for Testagram.
Main must re-fetch and verify every candidate before it enters the public catalogue.
"""
from __future__ import annotations

import concurrent.futures
import html
import ipaddress
import json
import re
import socket
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
import xml.etree.ElementTree as ET
from dataclasses import dataclass
from typing import Any
from urllib.parse import urlparse

MAX_JOB_BYTES = 64 * 1024
MAX_SOURCES = 20
MAX_FEED_BYTES = 1_200_000
MAX_TOTAL_BYTES = MAX_FEED_BYTES * MAX_SOURCES
MAX_ENTRIES = 100
MAX_CANDIDATES = 20
FETCH_TIMEOUT_SECONDS = 12
MAX_WORKERS = 3
USER_AGENT = "Testagram-Video-Discovery/1.0 (+https://blueski.top)"
ATOM = "{http://www.w3.org/2005/Atom}"
MEDIA = "{http://search.yahoo.com/mrss/}"
VIDEO_MARKERS = re.compile(
    r"(?:BLOG_video_class|b-hbp-video|www\.blogger\.com/video\.g\?token=|"
    r"(?:blogger\.googleusercontent\.com|bp\.blogspot\.com)/[^\s\"'<>]+\.(?:mp4|webm))",
    re.IGNORECASE,
)
PLAYER_URL = re.compile(r"https://www\.blogger\.com/video\.g\?token=[^\s\"'<>]+", re.I)
DIRECT_URL = re.compile(
    r"https://(?:[A-Za-z0-9.-]*blogger\.googleusercontent\.com|bp\.blogspot\.com)/[^\s\"'<>]+",
    re.I,
)
IMAGE_URL = re.compile(r"<img\b[^>]*\bsrc=[\"']([^\"']+)[\"']", re.I)


class JobError(ValueError):
    pass


def public_https_url(value: str) -> str:
    if not isinstance(value, str) or len(value) > 4096:
        raise JobError("URL is missing or too long")
    parsed = urlparse(value)
    if parsed.scheme != "https" or not parsed.hostname or parsed.username or parsed.password:
        raise JobError("only credential-free HTTPS URLs are allowed")
    if parsed.port not in (None, 443):
        raise JobError("non-standard URL ports are not allowed")
    host = parsed.hostname.rstrip(".").lower()
    if host in {"localhost", "localhost.localdomain"} or host.endswith(".localhost") or host.endswith(".local"):
        raise JobError("local hostnames are not allowed")
    try:
        address = ipaddress.ip_address(host)
        if not address.is_global:
            raise JobError("non-public IP addresses are not allowed")
    except ValueError:
        pass
    try:
        resolved = socket.getaddrinfo(host, 443, type=socket.SOCK_STREAM)
    except OSError as exc:
        raise JobError("hostname did not resolve") from exc
    if not resolved:
        raise JobError("hostname did not resolve")
    for item in resolved:
        address = ipaddress.ip_address(item[4][0].split("%", 1)[0])
        if not address.is_global:
            raise JobError("hostname resolves to a non-public address")
    return urllib.parse.urlunparse(("https", parsed.netloc, parsed.path or "/", parsed.params, parsed.query, ""))


class SafeRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        blogspot_feed_url(newurl)
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def bounded_fetch(url: str) -> bytes:
    public_https_url(url)
    opener = urllib.request.build_opener(SafeRedirect())
    request = urllib.request.Request(url, headers={"Accept": "application/atom+xml, application/xml;q=0.9, */*;q=0.1", "User-Agent": USER_AGENT})
    with opener.open(request, timeout=FETCH_TIMEOUT_SECONDS) as response:
        final_url = response.geturl()
        public_https_url(final_url)
        content_type = (response.headers.get("Content-Type") or "").lower()
        if "xml" not in content_type and "atom" not in content_type and "text" not in content_type:
            raise JobError("Blogger feed did not return an XML/text content type")
        declared = response.headers.get("Content-Length")
        if declared and int(declared) > MAX_FEED_BYTES:
            raise JobError("Blogger feed exceeded the per-source size limit")
        body = response.read(MAX_FEED_BYTES + 1)
        if len(body) > MAX_FEED_BYTES:
            raise JobError("Blogger feed exceeded the per-source size limit")
        return body


def blogspot_feed_url(value: str) -> str:
    safe = public_https_url(value)
    parsed = urllib.parse.urlsplit(safe)
    host = (parsed.hostname or "").lower().rstrip(".")
    if host != "blogspot.com" and not host.endswith(".blogspot.com"):
        raise JobError("temporary discovery accepts only Blogger-hosted blogspot.com feed origins")
    if parsed.path.rstrip("/") != "/feeds/posts/default":
        raise JobError("only the canonical Blogger Atom posts feed may be fetched")
    return safe


def normalized_feed_url(value: str) -> str:
    safe = blogspot_feed_url(value)
    parsed = urllib.parse.urlsplit(safe)
    query = urllib.parse.parse_qsl(parsed.query, keep_blank_values=True)
    query = [(k, v) for k, v in query if k.lower() not in {"max-results", "alt"}]
    query.extend([("max-results", str(MAX_ENTRIES)), ("alt", "atom")])
    return urllib.parse.urlunsplit((parsed.scheme, parsed.netloc, parsed.path, urllib.parse.urlencode(query), ""))


def entry_text(entry: ET.Element, tag: str) -> str:
    node = entry.find(ATOM + tag)
    if node is None:
        return ""
    return "".join(node.itertext()).strip()


def entry_permalink(entry: ET.Element) -> str:
    for link in entry.findall(ATOM + "link"):
        if link.attrib.get("rel") in ("alternate", None) and link.attrib.get("href"):
            try:
                return public_https_url(link.attrib["href"])
            except JobError:
                continue
    return ""


def extract_video_url(markup: str) -> str:
    decoded = html.unescape(markup or "")
    match = PLAYER_URL.search(decoded) or DIRECT_URL.search(decoded)
    if not match:
        return ""
    candidate = match.group(0).rstrip(").,;")
    try:
        return public_https_url(candidate)
    except JobError:
        return ""


def extract_thumbnail(entry: ET.Element, markup: str) -> str:
    for thumb in entry.findall(".//" + MEDIA + "thumbnail"):
        value = thumb.attrib.get("url", "")
        if value:
            try:
                return public_https_url(value)
            except JobError:
                pass
    match = IMAGE_URL.search(html.unescape(markup or ""))
    if match:
        try:
            return public_https_url(match.group(1))
        except JobError:
            pass
    return ""


def parse_feed(blog_id: str, feed_url: str, body: bytes) -> list[dict[str, str]]:
    try:
        root = ET.fromstring(body)
    except ET.ParseError as exc:
        raise JobError("Blogger returned malformed Atom XML") from exc
    candidates: list[dict[str, str]] = []
    for entry in root.findall(ATOM + "entry")[:MAX_ENTRIES]:
        markup = entry_text(entry, "content")
        if not markup or not VIDEO_MARKERS.search(html.unescape(markup)):
            continue
        permalink = entry_permalink(entry)
        video_url = extract_video_url(markup)
        if not permalink or not video_url:
            continue
        candidates.append({
            "blog_id": blog_id,
            "post_url": permalink,
            "title": entry_text(entry, "title")[:500],
            "published_at": entry_text(entry, "published")[:80],
            "updated_at": entry_text(entry, "updated")[:80],
            "video_url": video_url,
            "thumbnail_url": extract_thumbnail(entry, markup),
        })
    return candidates


def one_candidate_per_blog(candidates: list[dict[str, str]]) -> list[dict[str, str]]:
    unique: dict[str, dict[str, str]] = {}
    for candidate in candidates:
        unique.setdefault(candidate["blog_id"], candidate)
    return list(unique.values())[:MAX_CANDIDATES]


def run_job(payload: dict[str, Any]) -> dict[str, Any]:
    job_id = payload.get("job_id")
    if not isinstance(job_id, str) or not re.fullmatch(r"[A-Za-z0-9._:-]{8,128}", job_id):
        raise JobError("job_id must be a stable 8-128 character identifier")
    sources = payload.get("sources")
    if not isinstance(sources, list) or not sources or len(sources) > MAX_SOURCES:
        raise JobError(f"sources must contain 1..{MAX_SOURCES} items")
    started = time.monotonic()
    total_bytes = 0
    results: list[dict[str, Any]] = []
    errors: list[dict[str, str]] = []

    def scan(source: dict[str, Any]) -> tuple[str, list[dict[str, str]], int]:
        if not isinstance(source, dict):
            raise JobError("each source must be an object")
        blog_id = source.get("blog_id")
        feed_url = source.get("feed_url")
        if not isinstance(blog_id, str) or not re.fullmatch(r"[A-Za-z0-9_-]{1,128}", blog_id):
            raise JobError("invalid blog_id")
        if not isinstance(feed_url, str):
            raise JobError("feed_url is required")
        body = bounded_fetch(normalized_feed_url(feed_url))
        return blog_id, parse_feed(blog_id, feed_url, body), len(body)

    with concurrent.futures.ThreadPoolExecutor(max_workers=MAX_WORKERS) as pool:
        futures = {pool.submit(scan, source): source for source in sources}
        for future in concurrent.futures.as_completed(futures):
            source = futures[future]
            blog_id = str(source.get("blog_id", "unknown"))[:128] if isinstance(source, dict) else "unknown"
            try:
                source_id, found, size = future.result()
                total_bytes += size
                if total_bytes > MAX_TOTAL_BYTES:
                    raise JobError("job exceeded the total feed-byte budget")
                results.extend(found)
            except Exception as exc:
                errors.append({"blog_id": blog_id, "error": str(exc)[:180]})
    # Main only needs one independently revalidated video hint per blog. Avoid
    # shipping a full post inventory or bloating the machine-exec response.
    results = one_candidate_per_blog(results)
    return {
        "schema": "testagram.video-discovery-candidates.v1",
        "job_id": job_id,
        "status": "completed_with_errors" if errors else "completed",
        "sources_requested": len(sources),
        "candidates_found": len(results),
        "feed_bytes_read": total_bytes,
        "duration_ms": int((time.monotonic() - started) * 1000),
        "candidates": results,
        "source_errors": errors[:MAX_SOURCES],
        "media_bytes_downloaded": 0,
    }


def main() -> int:
    raw = sys.stdin.buffer.read(MAX_JOB_BYTES + 1)
    if len(raw) > MAX_JOB_BYTES:
        print(json.dumps({"ok": False, "error": "job payload exceeds 64 KiB"}))
        return 2
    try:
        payload = json.loads(raw)
        if not isinstance(payload, dict):
            raise JobError("job payload must be an object")
        result = run_job(payload)
    except (json.JSONDecodeError, UnicodeDecodeError, JobError) as exc:
        print(json.dumps({"ok": False, "error": str(exc)}, separators=(",", ":")))
        return 2
    print(json.dumps(result, separators=(",", ":"), sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
