import test from "node:test";
import assert from "node:assert/strict";
import gateway from "../src/index.mjs";

const APP_ORIGIN = "https://8443-agq4me2xgrgx5ge52ts437tqea.instabox.tech";
const EDGE_TOKEN = "a".repeat(64);

function apiRequest(path, init = {}) {
  return new Request("https://api.testagram.site" + path, init);
}

function testEnv(overrides = {}) {
  return {
    APP_ORIGIN,
    EDGE_PROXY_SHARED_TOKEN: EDGE_TOKEN,
    CANONICAL_RECOVERY_EDGE: {
      async fetch() {
        return Response.json({ ok: true });
      },
    },
    ...overrides,
  };
}

test("delegates API requests to the canonical CDN Worker with trusted edge headers", async () => {
  const forwarded = [];
  const env = testEnv({
    CANONICAL_RECOVERY_EDGE: {
      async fetch(request) {
        forwarded.push(request);
        return new Response('{"ok":true}', {
          status: 201,
          headers: { "content-type": "application/json" },
        });
      },
    },
  });
  const response = await gateway.fetch(apiRequest("/api/posts?visibility=public", {
    method: "POST",
    headers: {
      authorization: "Bearer test-token",
      "content-type": "application/json",
      "idempotency-key": "post-create-123",
      "cf-connecting-ip": "198.51.100.24",
      "cf-ray": "test-ray-123",
      "x-forwarded-for": "203.0.113.9",
      "x-forwarded-host": "attacker.example",
      "x-forwarded-proto": "http",
      "x-real-ip": "203.0.113.9",
      "x-testagram-edge-token": "attacker-supplied-token",
      "x-testagram-edge": "attacker-supplied-marker",
      forwarded: "for=203.0.113.9;host=attacker.example",
      connection: "keep-alive, x-remove-me",
      "x-remove-me": "untrusted",
    },
    body: '{"text":"hello"}',
  }), env);

  assert.equal(response.status, 201);
  assert.deepEqual(await response.json(), { ok: true });
  assert.equal(forwarded.length, 1);
  const request = forwarded[0];
  assert.equal(request.url, "https://api.testagram.site/api/posts?visibility=public");
  assert.equal(request.method, "POST");
  assert.equal(await request.text(), '{"text":"hello"}');
  assert.equal(request.headers.get("authorization"), "Bearer test-token");
  assert.equal(request.headers.get("idempotency-key"), "post-create-123");
  assert.equal(request.headers.get("x-testagram-edge-token"), EDGE_TOKEN);
  assert.equal(request.headers.get("x-testagram-edge"), "cloudflare-api-gateway-v1");
  assert.equal(request.headers.get("x-forwarded-for"), "198.51.100.24");
  assert.equal(request.headers.get("x-real-ip"), "198.51.100.24");
  assert.equal(request.headers.get("x-forwarded-host"), "api.testagram.site");
  assert.equal(request.headers.get("x-forwarded-proto"), "https");
  assert.equal(request.headers.get("x-request-id"), "test-ray-123");
  assert.equal(request.headers.get("forwarded"), null);
  assert.equal(request.headers.get("x-forwarded-for")?.includes("203.0.113.9"), false);
  assert.equal(request.headers.get("x-remove-me"), null);
  assert.equal(response.headers.get("cache-control"), "no-store");
  assert.equal(response.headers.get("x-testagram-edge"), "cloudflare-api-gateway-v1");
});

test("preserves canonical recovery markers, Retry-After, CORS and response bodies", async () => {
  const env = testEnv({
    CANONICAL_RECOVERY_EDGE: {
      async fetch() {
        return new Response(JSON.stringify({
          ok: false,
          error: "application_ready_retry_required",
          message: "Testagram is awake and ready.",
        }), {
          status: 503,
          headers: {
            "content-type": "application/json",
            "x-testagram-recovery": "ready",
            "retry-after": "1",
            "access-control-allow-origin": "https://testagram.site",
          },
        });
      },
    },
  });
  const response = await gateway.fetch(apiRequest("/api/auth/login", { method: "POST", body: "{}" }), env);
  assert.equal(response.status, 503);
  assert.equal(response.headers.get("x-testagram-recovery"), "ready");
  assert.equal(response.headers.get("retry-after"), "1");
  assert.equal(response.headers.get("access-control-allow-origin"), "https://testagram.site");
  assert.equal((await response.json()).error, "application_ready_retry_required");
});

test("fails closed when the canonical recovery service binding is missing", async () => {
  const response = await gateway.fetch(apiRequest("/api/feed/home"), {
    APP_ORIGIN,
    EDGE_PROXY_SHARED_TOKEN: EDGE_TOKEN,
  });
  assert.equal(response.status, 503);
  assert.equal(response.headers.get("x-testagram-recovery"), "attempted");
  assert.equal(response.headers.get("retry-after"), "5");
  assert.equal((await response.json()).error.code, "canonical_recovery_edge_unavailable");
});

test("rejects an unsafe origin or malformed edge token before calling the canonical Worker", async () => {
  let called = false;
  const canonical = { async fetch() { called = true; return Response.json({ ok: true }); } };
  for (const env of [
    testEnv({ APP_ORIGIN: "https://attacker.example", CANONICAL_RECOVERY_EDGE: canonical }),
    testEnv({ APP_ORIGIN: "https://8080-agq4me2xgrgx5ge52ts437tqea.instabox.tech", CANONICAL_RECOVERY_EDGE: canonical }),
    testEnv({ EDGE_PROXY_SHARED_TOKEN: "short", CANONICAL_RECOVERY_EDGE: canonical }),
  ]) {
    const response = await gateway.fetch(apiRequest("/healthz"), env);
    assert.equal(response.status, 503);
    assert.equal((await response.json()).error.code, "api_origin_misconfigured");
  }
  assert.equal(called, false);
});

test("rejects requests for another hostname and redirects HTTP to canonical HTTPS", async () => {
  const wrongHost = await gateway.fetch(new Request("https://evil.example/api"), testEnv());
  assert.equal(wrongHost.status, 421);
  const insecure = await gateway.fetch(new Request("http://api.testagram.site/healthz"), testEnv());
  assert.equal(insecure.status, 308);
  assert.equal(insecure.headers.get("location"), "https://api.testagram.site/healthz");
});

test("routes native SMTP bounce reports through the canonical recovery edge without replaying the signed POST", async () => {
  const forwarded = [];
  const env = testEnv({
    CANONICAL_RECOVERY_EDGE: {
      async fetch(request) {
        forwarded.push(request);
        return new Response(JSON.stringify({
          ok: false,
          error: "application_ready_retry_required",
          message: "Testagram is awake and ready.",
        }), {
          status: 503,
          headers: {
            "content-type": "application/json",
            "x-testagram-recovery": "ready",
            "retry-after": "1",
          },
        });
      },
    },
  });
  const rawReport = "MIME-Version: 1.0\\r\\nContent-Type: multipart/report; report-type=delivery-status; boundary=report-boundary\\r\\n\\r\\n--report-boundary\\r\\nContent-Type: text/plain\\r\\n\\r\\nDelivery status\\r\\n--report-boundary--\\r\\n";
  const response = await gateway.fetch(apiRequest("/internal/mail/bounce", {
    method: "POST",
    headers: {
      "content-type": "message/rfc822",
      "x-testagram-bounce-timestamp": "1760000000",
      "x-testagram-bounce-signature": "sha256=test-signature",
    },
    body: rawReport,
  }), env);
  assert.equal(response.status, 503);
  assert.equal(response.headers.get("x-testagram-recovery"), "ready");
  assert.equal(response.headers.get("retry-after"), "1");
  assert.equal(forwarded.length, 1);
  assert.equal(forwarded[0].url, "https://api.testagram.site/internal/mail/bounce");
  assert.equal(forwarded[0].method, "POST");
  assert.equal(forwarded[0].headers.get("x-testagram-edge-token"), EDGE_TOKEN);
  assert.equal(forwarded[0].headers.get("x-testagram-bounce-signature"), "sha256=test-signature");
  assert.equal(await forwarded[0].text(), rawReport);
});

