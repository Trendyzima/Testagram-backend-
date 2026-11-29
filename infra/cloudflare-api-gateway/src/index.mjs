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

export default {
  async fetch(request, env) {
    const incoming = new URL(request.url);
    if (incoming.hostname !== API_HOST) return jsonError(421, "misdirected_request", "This API gateway only serves api.testagram.site.");
    if (incoming.protocol !== "https:") return Response.redirect(new URL(incoming.pathname + incoming.search, "https://" + API_HOST), 308);

    // The canonical CDN Worker owns provider lifecycle recovery and its single
    // Durable Object namespace. This gateway delegates instead of creating a
    // second, competing wake coordinator.
    const origin = resolveOrigin(env.APP_ORIGIN);
    const edgeToken = env.EDGE_PROXY_SHARED_TOKEN;
    if (!origin || !/^[a-f0-9]{64}$/i.test(edgeToken || "")) {
      return jsonError(503, "api_origin_misconfigured", "The Testagram API origin is not configured safely.");
    }
    const canonicalEdge = env.CANONICAL_RECOVERY_EDGE;
    if (!canonicalEdge || typeof canonicalEdge.fetch !== "function") {
      return jsonError(503, "canonical_recovery_edge_unavailable", "The canonical Testagram recovery edge is not configured.", {
        "retry-after": "5", "x-testagram-recovery": "attempted", "x-testagram-edge": "cloudflare-api-gateway-v1",
      });
    }

    const headers = trustedRequestHeaders(request, edgeToken);
    const init = { method: request.method, headers, redirect: "manual" };
    if (request.method !== "GET" && request.method !== "HEAD" && request.body) {
      init.body = request.body;
      init.duplex = "half";
    }

    try {
      const response = await canonicalEdge.fetch(new Request(request.url, init));
      // Preserve canonical recovery, Retry-After, CORS and streaming semantics.
      if (response.status === 101) return response;
      const responseHeaders = new Headers(response.headers);
      responseHeaders.set("cache-control", "no-store");
      responseHeaders.set("x-content-type-options", "nosniff");
      responseHeaders.set("x-testagram-edge", "cloudflare-api-gateway-v1");
      responseHeaders.delete("server");
      return new Response(response.body, { status: response.status, statusText: response.statusText, headers: responseHeaders });
    } catch {
      // Never fall back to a second origin path or provider wake implementation.
      return jsonError(503, "canonical_recovery_edge_unavailable", "The canonical Testagram recovery edge is temporarily unavailable.", {
        "retry-after": "5", "x-testagram-recovery": "attempted", "x-testagram-edge": "cloudflare-api-gateway-v1",
      });
    }
  },

  async queue(batch, env) {
    const origin = resolveOrigin(env.APP_ORIGIN);
    const edgeToken = env.EDGE_PROXY_SHARED_TOKEN;
    const canonicalEdge = env.CANONICAL_RECOVERY_EDGE;
    if (
      !origin ||
      !/^[a-f0-9]{64}$/i.test(edgeToken || "") ||
      !canonicalEdge ||
      typeof canonicalEdge.fetch !== "function"
    ) {
      for (const message of batch.messages) message.retry();
      return;
    }

    // Queue events are real inbound activity too. Route them through the same
    // canonical edge so a sleeping machine is woken. The CDN edge never replays
    // this POST; Queue redelivery plus Backend provider_event_id uniqueness is
    // the at-least-once idempotency boundary.
    const endpoint = new URL("/internal/mail/events", "https://" + API_HOST);
    for (const message of batch.messages) {
      try {
        const body = typeof message.body === "string"
          ? message.body
          : JSON.stringify(message.body);
        const request = new Request(endpoint, {
          method: "POST",
          headers: {
            "Authorization": `Bearer ${edgeToken}`,
            "Content-Type": "application/json",
            "X-Testagram-Edge-Token": edgeToken,
          },
          body,
          redirect: "manual",
        });
        const response = await canonicalEdge.fetch(request);
        try { await response.body?.cancel(); } catch {}
        if (response.status === 202) message.ack();
        else message.retry();
      } catch {
        // Preserve Queue's at-least-once contract. Provider wake responses,
        // transport failures and Backend non-202 responses all retry; a later
        // delivery is deduplicated by the Backend's provider_event_id ledger.
        message.retry();
      }
    }
  },
};
