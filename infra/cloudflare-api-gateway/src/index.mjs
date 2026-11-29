const API_HOST = "api.testagram.site";
const EXPECTED_ORIGIN_HOST = "8443-agq4me2xgrgx5ge52ts437tqea.instabox.tech";
const HOP_BY_HOP_HEADERS = [
  "connection",
  "keep-alive",
  "proxy-authenticate",
  "proxy-authorization",
  "te",
  "trailer",
  "transfer-encoding",
  "upgrade",
];

function jsonError(status, code, message, extraHeaders = {}) {
  return new Response(JSON.stringify({ error: { code, message } }), {
    status,
    headers: {
      "content-type": "application/json; charset=utf-8",
      "cache-control": "no-store",
      "x-content-type-options": "nosniff",
      ...extraHeaders,
    },
  });
}

function resolveOrigin(value) {
  let origin;
  try {
    origin = new URL(value);
  } catch {
    return null;
  }

  if (
    origin.protocol !== "https:" ||
    origin.hostname !== EXPECTED_ORIGIN_HOST ||
    origin.username ||
    origin.password ||
    origin.pathname !== "/" ||
    origin.search ||
    origin.hash
  ) {
    return null;
  }

  return origin;
}

function trustedRequestHeaders(request, edgeToken) {
  const headers = new Headers(request.headers);
  const connectionTokens = (headers.get("connection") || "")
    .split(",")
    .map((value) => value.trim().toLowerCase())
    .filter(Boolean);

  for (const name of [...HOP_BY_HOP_HEADERS, ...connectionTokens]) {
    headers.delete(name);
  }

  // Never trust client-supplied forwarding metadata. Cloudflare overwrites
  // CF-Connecting-IP at its edge; use that value as the sole client address.
  for (const name of [
    "host",
    "forwarded",
    "x-forwarded-for",
    "x-forwarded-host",
    "x-forwarded-proto",
    "x-real-ip",
  ]) {
    headers.delete(name);
  }

  const clientIp = request.headers.get("cf-connecting-ip");
  if (clientIp) {
    headers.set("x-forwarded-for", clientIp);
    headers.set("x-real-ip", clientIp);
  }

  headers.set("x-forwarded-host", API_HOST);
  headers.set("x-forwarded-proto", "https");
  headers.set("x-request-id", request.headers.get("cf-ray") || crypto.randomUUID());
  headers.set("x-testagram-edge", "cloudflare-api-gateway-v1");
  headers.set("x-testagram-edge-token", edgeToken);
  return headers;
}

const ORIGIN_GATEWAY_FAILURE_STATUSES = new Set([502, 503, 504, 520, 521, 522, 523, 524, 525, 526]);
function json(data, status = 200) {
  return new Response(JSON.stringify(data), { status, headers: { "content-type": "application/json; charset=utf-8", "cache-control": "no-store" } });
}
function applicationReadyRetry() {
  const response = json({
    ok: false,
    error: "application_ready_retry_required",
    message: "Testagram is awake and ready. Check the result before repeating this action.",
  }, 503);
  const headers = new Headers(response.headers);
  headers.set("retry-after", "1");
  headers.set("x-testagram-recovery", "ready");
  headers.set("x-testagram-edge", "cloudflare-api-gateway-v1");
  return new Response(response.body, { status: 503, headers });
}

function recoveryUnavailable(code, retryAfter = null) {
  const seconds = Number.isSafeInteger(retryAfter) && retryAfter > 0 ? Math.min(retryAfter, 86400) : 5;
  const message = code === "api_origin_unavailable"
    ? "Testagram API is waking or temporarily unavailable."
    : "Testagram is recovering or temporarily unavailable.";
  return jsonError(503, code, message, {
    "retry-after": String(seconds), "x-testagram-recovery": "attempted", "x-testagram-edge": "cloudflare-api-gateway-v1",
  });
}
async function providerJson(response) {
  const text = await response.text();
  if (!text) return {};
  try {
    return JSON.parse(text);
  } catch {
    throw new Error("instabox_invalid_json");
  }
}

function providerObject(payload, key) {
  if (key && payload?.[key] && typeof payload[key] === "object") return payload[key];
  if (payload?.data && typeof payload.data === "object") {
    if (key && payload.data[key] && typeof payload.data[key] === "object") return payload.data[key];
    return payload.data;
  }
  return payload;
}

function readyMachine(machine, machineId) {
  return String(machine?.id || "") === machineId &&
    machine?.state === "running" &&
    machine?.runtime?.ready === true &&
    machine?.desiredState === "running";
}

async function waitForMachineReady(machineUrl, auth, machineId, retryAfter) {
  for (let attempt = 0; attempt < 20; attempt += 1) {
    const response = await fetch(machineUrl, { headers: auth });
    if (!response.ok) {
      return { ready: false, retryAfter: retryAfterSeconds(response.headers) ?? retryAfter };
    }
    const machine = providerObject(await providerJson(response), "machine");
    if (String(machine?.id || "") !== machineId) return { ready: false, retryAfter };
    if (readyMachine(machine, machineId)) return { ready: true, retryAfter: null };
    // A provider-side manual stop is operator intent. Do not reverse it.
    // Only a provider-confirmed running intent is eligible for readiness.
    // Fail closed for stopped, suspended, missing, or newly introduced states.
    if (machine?.desiredState !== "running") return { ready: false, retryAfter };
    if (attempt < 19) await new Promise((resolve) => setTimeout(resolve, 1000));
  }
  return { ready: false, retryAfter: retryAfter ?? 5 };
}

async function verifyReadyMachine(candidate, machineUrl, auth, machineId, retryAfter) {
  if (candidate?.id && String(candidate.id) !== machineId) {
    return { ready: false, retryAfter };
  }
  if (readyMachine(candidate, machineId)) return { ready: true, retryAfter: null };
  // An accepted wake or completed lifecycle operation can precede the final
  // runtime-ready snapshot. Re-read the exact machine instead of treating
  // provider acceptance as readiness.
  return waitForMachineReady(machineUrl, auth, machineId, retryAfter);
}

async function waitForLifecycleOperation(operationId, machineUrl, auth, machineId, retryAfter) {
  if (typeof operationId !== "string" || !operationId) {
    return { ready: false, retryAfter };
  }
  const operationUrl = "https://api.instabox.sh/v1/operations/" + encodeURIComponent(operationId);
  for (let attempt = 0; attempt < 40; attempt += 1) {
    const response = await fetch(operationUrl, { headers: auth });
    if (!response.ok) {
      return { ready: false, retryAfter: retryAfterSeconds(response.headers) ?? retryAfter };
    }
    const operation = providerObject(await providerJson(response), "operation");
    if (!["start", "resume"].includes(operation?.type)) {
      return { ready: false, retryAfter };
    }
    if (operation.state === "failed") {
      const operationRetry = Number(operation?.error?.retryAfterSeconds);
      return {
        ready: false,
        retryAfter: Number.isSafeInteger(operationRetry) && operationRetry > 0
          ? Math.min(operationRetry, 86400)
          : retryAfter,
        retireEpoch: true,
      };
    }
    if (operation.state === "succeeded") {
      return verifyReadyMachine(operation.machine, machineUrl, auth, machineId, retryAfter);
    }
    if (!["queued", "running"].includes(operation.state)) {
      return { ready: false, retryAfter };
    }
    await new Promise((resolve) => setTimeout(resolve, 1000));
  }
  return { ready: false, retryAfter };
}

// Each inbound recovery attempt holds a durable lease. Successful completion
// marks the epoch ready, but keys are not rotated while another request still
// holds a lease. Expired leases are pruned after five minutes.
async function acquireLifecycleRecovery(env, machineId) {
  const namespace = env.RECOVERY_COORDINATOR;
  if (!namespace || typeof namespace.idFromName !== "function" || typeof namespace.get !== "function") {
    throw new Error("recovery_coordinator_unavailable");
  }
  const stub = namespace.get(namespace.idFromName(machineId));
  const response = await stub.fetch("https://recovery-coordinator/acquire", { method: "POST" });
  if (!response.ok) throw new Error("recovery_coordinator_acquire_failed");
  const body = await response.json();
  if (typeof body?.leaseId !== "string" || !body.leaseId) throw new Error("recovery_coordinator_invalid_lease");
  return body.leaseId;
}

async function lifecycleIdempotencyKey(env, machineId, action, leaseId) {
  const namespace = env.RECOVERY_COORDINATOR;
  if (!namespace || typeof namespace.idFromName !== "function" || typeof namespace.get !== "function") {
    throw new Error("recovery_coordinator_unavailable");
  }
  const stub = namespace.get(namespace.idFromName(machineId));
  const response = await stub.fetch("https://recovery-coordinator/key", {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ action, leaseId }),
  });
  if (!response.ok) throw new Error("recovery_coordinator_key_failed");
  const body = await response.json();
  if (typeof body?.key !== "string" || !body.key) throw new Error("recovery_coordinator_invalid_key");
  return body.key;
}

async function completeLifecycleRecovery(env, machineId, leaseId, retireEpoch) {
  const namespace = env.RECOVERY_COORDINATOR;
  if (!namespace || typeof namespace.idFromName !== "function" || typeof namespace.get !== "function") {
    throw new Error("recovery_coordinator_unavailable");
  }
  const stub = namespace.get(namespace.idFromName(machineId));
  const response = await stub.fetch("https://recovery-coordinator/release", {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ leaseId, retireEpoch: retireEpoch === true }),
  });
  if (!response.ok) throw new Error("recovery_coordinator_release_failed");
}

async function wakeStoppedMachine(env, machineUrl, auth, machineId, retryAfter, leaseId) {
  const snapshotResponse = await fetch(machineUrl, { headers: auth });
  if (!snapshotResponse.ok) {
    return { ready: false, retryAfter: retryAfterSeconds(snapshotResponse.headers) ?? retryAfter };
  }
  const machine = providerObject(await providerJson(snapshotResponse), "machine");
  if (String(machine?.id || "") !== machineId) return { ready: false, retryAfter };
  if (machine.state === "running" && readyMachine(machine, machineId)) {
    return { ready: true, retryAfter: null };
  }

  // A stopped machine is started only when the provider still records the
  // desired state as running. Manual stop/suspend is operator intent and must
  // never be undone by an ordinary user request.
  if (machine.state !== "stopped" || machine.desiredState !== "running") {
    return { ready: false, retryAfter };
  }
  if (machine.operationId) {
    return waitForLifecycleOperation(machine.operationId, machineUrl, auth, machineId, retryAfter);
  }

  const startKey = await lifecycleIdempotencyKey(env, machineId, "start", leaseId);
  const start = await fetch(machineUrl + "/start", {
    method: "POST",
    headers: {
      ...auth,
      "Content-Type": "application/json",
      "Idempotency-Key": startKey,
    },
    body: "{}",
  });
  const startRetryAfter = retryAfterSeconds(start.headers) ?? retryAfter;
  if (!start.ok) {
    if (start.status === 409) {
      const conflict = await providerJson(start).catch(() => ({}));
      const operationId = conflict?.error?.code === "operation_conflict"
        ? conflict.error.operationId
        : null;
      if (typeof operationId === "string" && operationId) {
        return waitForLifecycleOperation(operationId, machineUrl, auth, machineId, startRetryAfter);
      }
    }
    return {
      ready: false,
      retryAfter: startRetryAfter,
      retireEpoch: [400, 401, 403, 404, 422].includes(start.status),
    };
  }

  const started = providerObject(await providerJson(start), "operation");
  if (started?.id) {
    return waitForLifecycleOperation(String(started.id), machineUrl, auth, machineId, startRetryAfter);
  }

  // A synchronous provider response is accepted only after an independent
  // read confirms the exact machine is running and runtime-ready.
  const finalResponse = await fetch(machineUrl, { headers: auth });
  if (!finalResponse.ok) {
    return { ready: false, retryAfter: retryAfterSeconds(finalResponse.headers) ?? retryAfter };
  }
  const finalMachine = providerObject(await providerJson(finalResponse), "machine");
  return { ready: readyMachine(finalMachine, machineId), retryAfter: null };
}

async function waitForApplicationReadiness(env, retryAfter = null) {
  const rawOrigin = typeof env.APP_ORIGIN === "string" ? env.APP_ORIGIN : "";
  const token = typeof env.EDGE_RECOVERY_READINESS_TOKEN === "string"
    ? env.EDGE_RECOVERY_READINESS_TOKEN
    : "";
  if (!rawOrigin || !/^[A-Fa-f0-9]{64}$/.test(token)) return { ready: false, retryAfter };

  let readinessUrl;
  try {
    const origin = resolveOrigin(rawOrigin);
    readinessUrl = new URL("/internal/edge/recovery-ready", origin);
  } catch {
    return { ready: false, retryAfter };
  }

  for (let attempt = 0; attempt < 20; attempt += 1) {
    try {
      const response = await fetch(readinessUrl.toString(), {
        method: "GET",
        headers: {
          "Authorization": `Bearer ${token}`,
          "Accept": "application/json",
          "Cache-Control": "no-store",
        },
      });
      if (response.status === 200) {
        const body = await providerJson(response);
        if (body?.ok === true && body?.ready === true && body?.service === "testagram-api") {
          return { ready: true, retryAfter: null };
        }
        return { ready: false, retryAfter };
      }
      // A missing/invalid edge capability is a configuration fault, not a
      // reason to keep polling or to replay the user's original request.
      if (response.status === 404 || response.status === 401 || response.status === 403) {
        return { ready: false, retryAfter };
      }
    } catch {
      // The API process may still be starting; keep the bounded probe alive.
    }
    if (attempt < 19) await new Promise((resolve) => setTimeout(resolve, 1000));
  }
  return { ready: false, retryAfter: retryAfter ?? 5 };
}


async function wakeMachine(env) {
  const machineId = typeof env.MACHINE_ID === "string" ? env.MACHINE_ID.trim() : "";
  const apiKey = typeof env.INSTABOX_API_KEY === "string" ? env.INSTABOX_API_KEY : "";
  if (!machineId || !apiKey) return { ready: false, retryAfter: null };

  const api = "https://api.instabox.sh";
  const auth = { "X-API-Key": apiKey };
  const machineUrl = api + "/v1/machines/" + encodeURIComponent(machineId);
  let leaseId = null;

  try {
    leaseId = await acquireLifecycleRecovery(env, machineId);
    // The dedicated wake endpoint handles idle suspension without overriding
    // a manual stop. Unexpected stopped state uses the guarded /start path.
    const wakeKey = await lifecycleIdempotencyKey(env, machineId, "wake", leaseId);
    const wake = await fetch(machineUrl + "/wake", {
      method: "POST",
      headers: { ...auth, "Content-Type": "application/json", "Idempotency-Key": wakeKey },
      body: "{}",
    });
    if (wake.ok) {
      const payload = await providerJson(wake);
      const operation = providerObject(payload, "operation");
      if (typeof operation?.id === "string" &&
          ["start", "resume"].includes(operation?.type) &&
          ["queued", "running", "succeeded"].includes(operation?.state)) {
        return { ...(await waitForLifecycleOperation(operation.id, machineUrl, auth, machineId, null)), leaseId };
      }
      const machine = providerObject(payload, "machine");
      return { ...(await verifyReadyMachine(machine, machineUrl, auth, machineId, null)), leaseId };
    }

    const wakeRetryAfter = retryAfterSeconds(wake.headers);
    const failure = await providerJson(wake).catch(() => ({}));
    if (wake.status === 409 && failure?.error?.code === "operation_conflict") {
      return {
        ...(await waitForLifecycleOperation(failure.error.operationId, machineUrl, auth, machineId, wakeRetryAfter)),
        leaseId,
      };
    }
    if (wake.status === 409 && failure?.error?.code === "machine_not_running") {
      return { ...(await wakeStoppedMachine(env, machineUrl, auth, machineId, wakeRetryAfter, leaseId)), leaseId };
    }
    return {
      ready: false,
      retryAfter: wakeRetryAfter,
      leaseId,
      retireEpoch: wake.status >= 400 && wake.status < 500 && ![408, 409, 425, 429].includes(wake.status),
    };
  } catch {
    if (leaseId) await completeLifecycleRecovery(env, machineId, leaseId, false).catch(() => {});
    return { ready: false, retryAfter: null };
  }
}

export default {
  async fetch(request, env) {
    const incoming = new URL(request.url);
    if (incoming.hostname !== API_HOST) return jsonError(421, "misdirected_request", "This API gateway only serves api.testagram.site.");
    if (incoming.protocol !== "https:") return Response.redirect(new URL(incoming.pathname + incoming.search, "https://" + API_HOST), 308);
    const origin = resolveOrigin(env.APP_ORIGIN);
    const edgeToken = env.EDGE_PROXY_SHARED_TOKEN;
    if (!origin || !/^[a-f0-9]{64}$/i.test(edgeToken || "")) return jsonError(503, "api_origin_misconfigured", "The Testagram API origin is not configured safely.");

    const upstreamUrl = new URL(incoming.pathname + incoming.search, origin);
    const makeRequest = (source) => {
      const init = { method: source.method, headers: trustedRequestHeaders(source, edgeToken), redirect: "manual", cf: { cacheTtl: 0, cacheEverything: false } };
      if (source.method !== "GET" && source.method !== "HEAD") { init.body = source.body; init.duplex = "half"; }
      return new Request(upstreamUrl, init);
    };
    // Replay safe reads and only the Backend-enforced idempotent post-create
    // route. An arbitrary Idempotency-Key never makes another mutation replayable.
    const idempotentPostCreate = request.method === "POST" &&
      incoming.pathname === "/api/social/posts" &&
      Boolean(request.headers.get("idempotency-key")?.trim());
    const replaySafe = request.method === "GET" || request.method === "HEAD" || idempotentPostCreate;
    const retryRequest = replaySafe ? request.clone() : null;
    let upstreamResponse = null;
    let transportFailed = false;
    try { upstreamResponse = await fetch(makeRequest(request)); } catch { transportFailed = true; }
    const gatewayFailure = !transportFailed &&
      ORIGIN_GATEWAY_FAILURE_STATUSES.has(upstreamResponse.status) &&
      upstreamResponse.headers.get("x-testagram-service") !== "testagram-api";

    if (transportFailed || gatewayFailure) {
      if (upstreamResponse) { try { await upstreamResponse.body?.cancel(); } catch {} }
      const recoveryConfigured = typeof env.MACHINE_ID === "string" && env.MACHINE_ID.trim() !== "" &&
        typeof env.INSTABOX_API_KEY === "string" && env.INSTABOX_API_KEY !== "" &&
        typeof env.EDGE_RECOVERY_READINESS_TOKEN === "string" && /^[A-Fa-f0-9]{64}$/.test(env.EDGE_RECOVERY_READINESS_TOKEN) &&
        env.RECOVERY_COORDINATOR && typeof env.RECOVERY_COORDINATOR.idFromName === "function" && typeof env.RECOVERY_COORDINATOR.get === "function";
      if (!recoveryConfigured) return recoveryUnavailable("api_origin_unavailable", 2);
      const provider = await wakeMachine(env);
      if (!provider.ready) {
        if (provider.leaseId) await completeLifecycleRecovery(env, String(env.MACHINE_ID || "").trim(), provider.leaseId, provider.retireEpoch === true).catch(() => {});
        return recoveryUnavailable("machine_wake_failed", provider.retryAfter);
      }
      const application = await waitForApplicationReadiness(env, provider.retryAfter);
      if (!application.ready) {
        if (provider.leaseId) await completeLifecycleRecovery(env, String(env.MACHINE_ID || "").trim(), provider.leaseId, false).catch(() => {});
        return recoveryUnavailable("application_not_ready", application.retryAfter);
      }
      try {
        await completeLifecycleRecovery(env, String(env.MACHINE_ID || "").trim(), provider.leaseId, true);
      } catch {
        return recoveryUnavailable("recovery_coordination_unavailable");
      }
      if (!replaySafe) {
        return applicationReadyRetry();
      }
      try { upstreamResponse = await fetch(makeRequest(retryRequest)); } catch { return recoveryUnavailable("machine_waking_or_unavailable"); }
      if (ORIGIN_GATEWAY_FAILURE_STATUSES.has(upstreamResponse.status) &&
          upstreamResponse.headers.get("x-testagram-service") !== "testagram-api") {
        try { await upstreamResponse.body?.cancel(); } catch {}
        return recoveryUnavailable("machine_waking_or_unavailable");
      }
    }

    const responseHeaders = new Headers(upstreamResponse.headers);
    responseHeaders.set("cache-control", "no-store");
    responseHeaders.set("x-content-type-options", "nosniff");
    responseHeaders.set("x-testagram-edge", "cloudflare-api-gateway-v1");
    responseHeaders.delete("server");
    if (upstreamResponse.status === 503 && responseHeaders.get("x-testagram-service") !== "testagram-api") {
      responseHeaders.set("x-testagram-recovery", "attempted");
      if (!responseHeaders.has("retry-after")) responseHeaders.set("retry-after", "2");
      const contentType = responseHeaders.get("content-type") || "";
      if (!contentType.toLowerCase().includes("json")) {
        return jsonError(503, "api_origin_unavailable", "Testagram API is waking or temporarily unavailable.", {
          "retry-after": responseHeaders.get("retry-after") || "2",
          "x-testagram-recovery": "attempted",
          "x-testagram-edge": "cloudflare-api-gateway-v1",
        });
      }
    }
    return new Response(upstreamResponse.body, { status: upstreamResponse.status, statusText: upstreamResponse.statusText, headers: responseHeaders });
  },

  async queue(batch, env) {
    const origin = resolveOrigin(env.APP_ORIGIN);
    const edgeToken = env.EDGE_PROXY_SHARED_TOKEN;
    if (
      !origin ||
      !/^[a-f0-9]{64}$/i.test(edgeToken || "")
    ) {
      for (const message of batch.messages) message.retry();
      return;
    }

    const endpoint = new URL("/internal/mail/events", origin);
    for (const message of batch.messages) {
      try {
        const body = typeof message.body === "string"
          ? message.body
          : JSON.stringify(message.body);
        const response = await fetch(endpoint, {
          method: "POST",
          headers: {
            "Authorization": `Bearer ${edgeToken}`,
            "Content-Type": "application/json",
            "X-Testagram-Edge-Token": edgeToken,
          },
          body,
          redirect: "manual",
        });
        if (response.status === 202) message.ack();
        else message.retry();
      } catch {
        // Preserve Queue's at-least-once delivery contract. The backend's
        // provider_event_id uniqueness makes retries safe.
        message.retry();
      }
    }
  },
};

export class RecoveryCoordinator {
  constructor(ctx) {
    this.ctx = ctx;
  }

  async fetch(request) {
    const url = new URL(request.url);
    const now = Date.now();
    const leaseTtlMs = 5 * 60 * 1000;

    if (request.method === "POST" && url.pathname === "/acquire") {
      const leaseId = crypto.randomUUID();
      const epoch = await this.ctx.storage.transaction(async (txn) => {
        let state = await txn.get("recovery-epoch");
        if (!state) state = { epoch: crypto.randomUUID(), keys: {}, leases: {}, retireWhenIdle: false };
        state.leases ||= {};
        for (const [id, expiry] of Object.entries(state.leases)) {
          if (!Number.isFinite(expiry) || expiry <= now) delete state.leases[id];
        }
        if (state.retireWhenIdle && Object.keys(state.leases).length === 0) {
          state = { epoch: crypto.randomUUID(), keys: {}, leases: {}, retireWhenIdle: false };
        }
        state.leases[leaseId] = now + leaseTtlMs;
        await txn.put("recovery-epoch", state);
        return state.epoch;
      });
      return json({ ok: true, leaseId, epoch });
    }

    if (request.method === "POST" && url.pathname === "/key") {
      let body;
      try { body = await request.json(); } catch { return json({ ok: false }, 400); }
      const action = body?.action;
      if ((action !== "wake" && action !== "start") || typeof body?.leaseId !== "string") {
        return json({ ok: false }, 400);
      }
      const key = await this.ctx.storage.transaction(async (txn) => {
        const state = await txn.get("recovery-epoch");
        if (!state?.leases?.[body.leaseId]) return null;
        state.leases[body.leaseId] = now + leaseTtlMs;
        if (!state.keys[action]) {
          state.keys[action] = `testagram-${action}-${state.epoch}-${crypto.randomUUID()}`;
        }
        await txn.put("recovery-epoch", state);
        return state.keys[action];
      });
      if (!key) return json({ ok: false }, 409);
      return json({ ok: true, key });
    }

    if (request.method === "POST" && url.pathname === "/release") {
      let body;
      try { body = await request.json(); } catch { return json({ ok: false }, 400); }
      if (typeof body?.leaseId !== "string") return json({ ok: false }, 400);
      const released = await this.ctx.storage.transaction(async (txn) => {
        const state = await txn.get("recovery-epoch");
        if (!state?.leases?.[body.leaseId]) return false;
        delete state.leases[body.leaseId];
        if (body.retireEpoch === true) state.retireWhenIdle = true;
        await txn.put("recovery-epoch", state);
        return true;
      });
      if (!released) return json({ ok: false }, 409);
      return json({ ok: true });
    }

    return new Response("Not Found", { status: 404, headers: { "cache-control": "no-store" } });
  }
}
