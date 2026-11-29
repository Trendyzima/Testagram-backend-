import test from "node:test";
import assert from "node:assert/strict";
import gateway from "../src/index.mjs";

const APP_ORIGIN = "https://8443-agq4me2xgrgx5ge52ts437tqea.instabox.tech";

function apiRequest(path, init = {}) {
  return new Request("https://api.testagram.site" + path, init);
}

test("forwards API path, query, auth, body and idempotency without trusting client forwarding headers", async () => {
  const originalFetch = globalThis.fetch;
  let upstreamRequest;

  globalThis.fetch = async (request) => {
    upstreamRequest = request;
    return new Response('{"ok":true}', {
      status: 201,
      headers: { "content-type": "application/json" },
    });
  };

  try {
    const request = apiRequest("/api/posts?visibility=public", {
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
        forwarded: "for=203.0.113.9;host=attacker.example",
        connection: "keep-alive, x-remove-me",
        "x-remove-me": "untrusted",
      },
      body: '{"text":"hello"}',
    });

    const response = await gateway.fetch(request, { APP_ORIGIN, EDGE_PROXY_SHARED_TOKEN: "a".repeat(64) });
    assert.equal(response.status, 201);
    assert.equal(await response.text(), '{"ok":true}');
    assert.equal(upstreamRequest.url, APP_ORIGIN + "/api/posts?visibility=public");
    assert.equal(upstreamRequest.method, "POST");
    assert.equal(await upstreamRequest.text(), '{"text":"hello"}');
    assert.equal(upstreamRequest.headers.get("authorization"), "Bearer test-token");
    assert.equal(upstreamRequest.headers.get("idempotency-key"), "post-create-123");
    assert.equal(upstreamRequest.headers.get("x-forwarded-for"), "198.51.100.24");
    assert.equal(upstreamRequest.headers.get("x-real-ip"), "198.51.100.24");
    assert.equal(upstreamRequest.headers.get("x-forwarded-host"), "api.testagram.site");
    assert.equal(upstreamRequest.headers.get("x-forwarded-proto"), "https");
    assert.equal(upstreamRequest.headers.get("x-testagram-edge-token"), "a".repeat(64));
    assert.equal(upstreamRequest.headers.get("forwarded"), null);
    assert.equal(upstreamRequest.headers.get("x-remove-me"), null);
    assert.equal(response.headers.get("cache-control"), "no-store");
    assert.equal(response.headers.get("x-testagram-edge"), "cloudflare-api-gateway-v1");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("does not cache health or API reads and preserves Backend status codes", async () => {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async () => new Response('{"ok":true}', { status: 401 });
  try {
    const response = await gateway.fetch(apiRequest("/healthz"), { APP_ORIGIN, EDGE_PROXY_SHARED_TOKEN: "a".repeat(64) });
    assert.equal(response.status, 401);
    assert.equal(response.headers.get("cache-control"), "no-store");
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("rejects a non-InstaBox or non-HTTPS origin before making an upstream request", async () => {
  const originalFetch = globalThis.fetch;
  let called = false;
  globalThis.fetch = async () => {
    called = true;
    throw new Error("must not be called");
  };
  try {
    for (const origin of [
      "https://attacker.example",
      "https://8080-agq4me2xgrgx5ge52ts437tqea.instabox.tech",
      "https://9999-agq4me2xgrgx5ge52ts437tqea.instabox.tech",
    ]) {
      const response = await gateway.fetch(apiRequest("/healthz"), {
        APP_ORIGIN: origin,
        EDGE_PROXY_SHARED_TOKEN: "a".repeat(64),
      });
      assert.equal(response.status, 503);
      assert.equal((await response.json()).error.code, "api_origin_misconfigured");
    }
    assert.equal(called, false);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("rejects requests for another hostname", async () => {
  const response = await gateway.fetch(new Request("https://evil.example/api"), { APP_ORIGIN, EDGE_PROXY_SHARED_TOKEN: "a".repeat(64) });
  assert.equal(response.status, 421);
});

test("marks upstream 503 responses for safe client recovery and normalizes gateway HTML", async () => {
  const originalFetch = globalThis.fetch;
  try {
    globalThis.fetch = async () => new Response("<html>machine waking</html>", {
      status: 503,
      headers: { "content-type": "text/html" },
    });
    const gatewayResponse = await gateway.fetch(apiRequest("/healthz"), {
      APP_ORIGIN,
      EDGE_PROXY_SHARED_TOKEN: "a".repeat(64),
    });
    assert.equal(gatewayResponse.status, 503);
    assert.equal(gatewayResponse.headers.get("x-testagram-recovery"), "attempted");
    assert.equal(gatewayResponse.headers.get("retry-after"), "2");
    assert.equal(gatewayResponse.headers.get("cache-control"), "no-store");
    assert.deepEqual(await gatewayResponse.json(), {
      error: {
        code: "api_origin_unavailable",
        message: "Testagram API is waking or temporarily unavailable.",
      },
    });

    globalThis.fetch = async () => new Response(
      JSON.stringify({ ok: false, error: { code: "BACKEND_TEMPORARY", message: "Retry later" } }),
      { status: 503, headers: { "content-type": "application/json", "retry-after": "9", "x-testagram-service": "testagram-api" } },
    );
    const backendResponse = await gateway.fetch(apiRequest("/api/feed/home"), {
      APP_ORIGIN,
      EDGE_PROXY_SHARED_TOKEN: "a".repeat(64),
    });
    assert.equal(backendResponse.status, 503);
    assert.equal(backendResponse.headers.get("x-testagram-recovery"), null);
    assert.equal(backendResponse.headers.get("retry-after"), "9");
    assert.deepEqual(await backendResponse.json(), {
      ok: false,
      error: { code: "BACKEND_TEMPORARY", message: "Retry later" },
    });
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("returns a bounded 503 without leaking upstream exception details", async () => {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async () => {
    throw new Error("private origin detail");
  };
  try {
    const response = await gateway.fetch(apiRequest("/api/feed/home"), { APP_ORIGIN, EDGE_PROXY_SHARED_TOKEN: "a".repeat(64) });
    assert.equal(response.status, 503);
    assert.equal(response.headers.get("retry-after"), "2");
    assert.equal(response.headers.get("x-testagram-recovery"), "attempted");
    assert.equal((await response.text()).includes("private origin detail"), false);
  } finally {
    globalThis.fetch = originalFetch;
  }
});


test("fails closed when the shared edge token is absent or malformed", async () => {
  const originalFetch = globalThis.fetch;
  let called = false;
  globalThis.fetch = async () => {
    called = true;
    throw new Error("must not reach origin");
  };
  try {
    for (const token of [undefined, "short", "z".repeat(64)]) {
      const response = await gateway.fetch(apiRequest("/healthz"), {
        APP_ORIGIN,
        EDGE_PROXY_SHARED_TOKEN: token,
      });
      assert.equal(response.status, 503);
      assert.equal((await response.json()).error.code, "api_origin_misconfigured");
    }
    assert.equal(called, false);
  } finally {
    globalThis.fetch = originalFetch;
  }
});


test("forwards Cloudflare Email Sending Queue events to the pinned backend and acknowledges only HTTP 202", async () => {
  const originalFetch = globalThis.fetch;
  const calls = [];
  const actions = [];
  globalThis.fetch = async (input, init) => {
    calls.push({ input: String(input), init });
    return new Response("accepted", { status: 202 });
  };
  try {
    const body = {
      type: "cf.email.sending.message.delivered",
      source: { type: "email.sending", domain: "testagram.site" },
      payload: { eventId: "event-1", messageId: "message-1", recipient: "person@example.net" },
    };
    const message = {
      body,
      ack: () => actions.push("ack"),
      retry: () => actions.push("retry"),
    };
    await gateway.queue({ messages: [message] }, {
      APP_ORIGIN,
      EDGE_PROXY_SHARED_TOKEN: "a".repeat(64),
    });
    assert.equal(calls.length, 1);
    assert.equal(calls[0].input, APP_ORIGIN + "/internal/mail/events");
    assert.equal(calls[0].init.method, "POST");
    assert.equal(calls[0].init.headers.Authorization, "Bearer " + "a".repeat(64));
    assert.equal(calls[0].init.headers["X-Testagram-Edge-Token"], "a".repeat(64));
    assert.deepEqual(JSON.parse(calls[0].init.body), body);
    assert.deepEqual(actions, ["ack"]);
  } finally {
    globalThis.fetch = originalFetch;
  }
});

test("retries Queue events on non-202 responses, transport errors and missing secrets", async () => {
  const originalFetch = globalThis.fetch;
  const actions = [];
  const makeMessage = (name) => ({
    body: { type: "cf.email.sending.message.failed", payload: { eventId: name } },
    ack: () => actions.push(name + ":ack"),
    retry: () => actions.push(name + ":retry"),
  });
  try {
    globalThis.fetch = async () => new Response("unavailable", { status: 503 });
    await gateway.queue({ messages: [makeMessage("server-error")] }, {
      APP_ORIGIN,
      EDGE_PROXY_SHARED_TOKEN: "a".repeat(64),
    });

    globalThis.fetch = async () => { throw new Error("private origin detail"); };
    await gateway.queue({ messages: [makeMessage("network-error")] }, {
      APP_ORIGIN,
      EDGE_PROXY_SHARED_TOKEN: "a".repeat(64),
    });

    await gateway.queue({ messages: [makeMessage("missing-secret")] }, {
      APP_ORIGIN,
    });
    assert.deepEqual(actions, [
      "server-error:retry",
      "network-error:retry",
      "missing-secret:retry",
    ]);
  } finally {
    globalThis.fetch = originalFetch;
  }
});


test("wakes the exact InstaBox machine, waits for private app readiness, then retries a safe read once", async () => {
  const originalFetch = globalThis.fetch;
  let originCalls = 0;
  const machineId = "machine-test-123";
  const stub = { async fetch(url) {
    const path = new URL(url).pathname;
    if (path === "/acquire") return Response.json({ ok: true, leaseId: "lease-1" });
    if (path === "/key") return Response.json({ ok: true, key: "wake-key-1" });
    if (path === "/release") return Response.json({ ok: true });
    throw new Error("unexpected coordinator path " + path);
  }};
  const env = {
    APP_ORIGIN, EDGE_PROXY_SHARED_TOKEN: "a".repeat(64), INSTABOX_API_KEY: "provider-test-key",
    MACHINE_ID: machineId, EDGE_RECOVERY_READINESS_TOKEN: "b".repeat(64),
    RECOVERY_COORDINATOR: { idFromName(name) { assert.equal(name, machineId); return "machine-object"; }, get(id) { assert.equal(id, "machine-object"); return stub; } },
  };
  globalThis.fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input.url;
    if (url.startsWith(APP_ORIGIN + "/api/feed/home")) {
      originCalls += 1;
      if (originCalls === 1) return new Response("<html>origin asleep</html>", { status: 503, headers: { "content-type": "text/html" } });
      return Response.json({ ok: true });
    }
    if (url === "https://api.instabox.sh/v1/machines/" + machineId + "/wake") {
      return Response.json({ machine: { id: machineId, state: "running", desiredState: "running", runtime: { ready: true } } });
    }
    if (url === APP_ORIGIN + "/internal/edge/recovery-ready") {
      assert.equal(new Headers(init.headers).get("authorization"), "Bearer " + "b".repeat(64));
      return Response.json({ ok: true, ready: true, service: "testagram-api" });
    }
    throw new Error("unexpected fetch " + url);
  };
  try {
    const response = await gateway.fetch(apiRequest("/api/feed/home"), env);
    assert.equal(response.status, 200);
    assert.deepEqual(await response.json(), { ok: true });
    assert.equal(originCalls, 2);
  } finally { globalThis.fetch = originalFetch; }
});

test("never automatically replays a write after an ambiguous origin failure", async () => {
  const originalFetch = globalThis.fetch;
  let writeCalls = 0;
  const machineId = "machine-test-123";
  const stub = { async fetch(url) {
    const path = new URL(url).pathname;
    if (path === "/acquire") return Response.json({ ok: true, leaseId: "lease-2" });
    if (path === "/key") return Response.json({ ok: true, key: "wake-key-2" });
    if (path === "/release") return Response.json({ ok: true });
    throw new Error("unexpected coordinator path " + path);
  }};
  globalThis.fetch = async (input) => {
    const url = typeof input === "string" ? input : input.url;
    if (url.startsWith(APP_ORIGIN + "/api/social/posts")) {
      writeCalls += 1;
      return new Response("<html>origin asleep</html>", { status: 503, headers: { "content-type": "text/html" } });
    }
    if (url === "https://api.instabox.sh/v1/machines/" + machineId + "/wake") {
      return Response.json({ machine: { id: machineId, state: "running", desiredState: "running", runtime: { ready: true } } });
    }
    if (url === APP_ORIGIN + "/internal/edge/recovery-ready") return Response.json({ ok: true, ready: true, service: "testagram-api" });
    throw new Error("unexpected fetch " + url);
  };
  const env = {
    APP_ORIGIN, EDGE_PROXY_SHARED_TOKEN: "a".repeat(64), INSTABOX_API_KEY: "provider-test-key",
    MACHINE_ID: machineId, EDGE_RECOVERY_READINESS_TOKEN: "b".repeat(64),
    RECOVERY_COORDINATOR: { idFromName: () => "machine-object", get: () => stub },
  };
  try {
    const response = await gateway.fetch(apiRequest("/api/wallet/transfers", {
      method: "POST", headers: { "content-type": "application/json", "idempotency-key": "transfer-key-1" }, body: '{"text":"hello"}',
    }), env);
    assert.equal(response.status, 503);
    assert.equal(response.headers.get("x-testagram-recovery"), "ready");
    assert.equal(writeCalls, 1);
  } finally { globalThis.fetch = originalFetch; }
});


test("replays only the canonical idempotent post-create mutation with the exact same key and payload", async () => {
  const originalFetch = globalThis.fetch;
  let originCalls = 0;
  const observed = [];
  const machineId = "machine-test-123";
  const stub = { async fetch(url) {
    const path = new URL(url).pathname;
    if (path === "/acquire") return Response.json({ ok: true, leaseId: "lease-post" });
    if (path === "/key") return Response.json({ ok: true, key: "wake-post-key" });
    if (path === "/release") return Response.json({ ok: true });
    throw new Error("unexpected coordinator path " + path);
  }};
  globalThis.fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input.url;
    if (url.startsWith(APP_ORIGIN + "/api/social/posts")) {
      originCalls += 1;
      observed.push({
        method: input.method,
        key: input.headers.get("idempotency-key"),
        body: await input.clone().text(),
      });
      if (originCalls === 1) return new Response("origin asleep", { status: 503 });
      return new Response('{"ok":true}', { status: 201, headers: { "content-type": "application/json" } });
    }
    if (url === "https://api.instabox.sh/v1/machines/" + machineId + "/wake") {
      return Response.json({ machine: { id: machineId, state: "running", desiredState: "running", runtime: { ready: true } } });
    }
    if (url === APP_ORIGIN + "/internal/edge/recovery-ready") return Response.json({ ok: true, ready: true, service: "testagram-api" });
    throw new Error("unexpected fetch " + url);
  };
  const env = {
    APP_ORIGIN, EDGE_PROXY_SHARED_TOKEN: "a".repeat(64), INSTABOX_API_KEY: "provider-test-key",
    MACHINE_ID: machineId, EDGE_RECOVERY_READINESS_TOKEN: "b".repeat(64),
    RECOVERY_COORDINATOR: { idFromName: () => "machine-object", get: () => stub },
  };
  try {
    const response = await gateway.fetch(apiRequest("/api/social/posts", {
      method: "POST",
      headers: { "content-type": "application/json", "idempotency-key": "post-key-1" },
      body: '{"text":"confirmed payload"}',
    }), env);
    assert.equal(response.status, 201);
    assert.equal(originCalls, 2);
    assert.deepEqual(observed, [
      { method: "POST", key: "post-key-1", body: '{"text":"confirmed payload"}' },
      { method: "POST", key: "post-key-1", body: '{"text":"confirmed payload"}' },
    ]);
  } finally { globalThis.fetch = originalFetch; }
});
