const API_HOST = "api.testagram.site";
const MPESA_CALLBACK_PATH = "/api/wallet/mpesa/callback";
const MPESA_CALLBACK_MAX_BYTES = 64 * 1024;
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


function bytesToBase64(bytes) {
  let binary = "";
  for (let offset = 0; offset < bytes.length; offset += 0x8000) {
    binary += String.fromCharCode(...bytes.subarray(offset, offset + 0x8000));
  }
  return btoa(binary);
}

function base64ToBytes(value) {
  const binary = atob(value);
  const bytes = new Uint8Array(binary.length);
  for (let index = 0; index < binary.length; index += 1) {
    bytes[index] = binary.charCodeAt(index);
  }
  return bytes;
}

async function sha256Hex(bytes) {
  const digest = await crypto.subtle.digest("SHA-256", bytes);
  return Array.from(new Uint8Array(digest), (value) => value.toString(16).padStart(2, "0")).join("");
}

function mpesaCheckoutRequestId(bytes) {
  let payload;
  try {
    payload = JSON.parse(new TextDecoder().decode(bytes));
  } catch {
    return null;
  }
  const value = payload?.Body?.stkCallback?.CheckoutRequestID;
  return typeof value === "string" && /^[A-Za-z0-9_-]{6,128}$/.test(value) ? value : null;
}

function retryDelaySeconds(response) {
  const raw = Number(response?.headers?.get("retry-after"));
  return Number.isSafeInteger(raw) && raw > 0 ? Math.min(raw, 300) : 30;
}

async function acceptMpesaCallback(request, env) {
  const queue = env.MPESA_CALLBACK_QUEUE;
  if (!queue || typeof queue.send !== "function") {
    return jsonError(503, "mpesa_callback_inbox_unavailable", "The durable M-Pesa callback inbox is temporarily unavailable.", {
      "retry-after": "5",
    });
  }

  const contentType = request.headers.get("content-type") || "";
  if (!contentType.toLowerCase().includes("application/json")) {
    return jsonError(415, "mpesa_callback_content_type_invalid", "M-Pesa callbacks must use application/json.");
  }

  const bytes = new Uint8Array(await request.arrayBuffer());
  if (bytes.byteLength === 0 || bytes.byteLength > MPESA_CALLBACK_MAX_BYTES) {
    return jsonError(413, "mpesa_callback_size_invalid", "The M-Pesa callback body is empty or exceeds the accepted size.");
  }

  const checkoutRequestId = mpesaCheckoutRequestId(bytes);
  if (!checkoutRequestId) {
    return jsonError(400, "mpesa_callback_checkout_id_missing", "The M-Pesa callback does not contain a valid CheckoutRequestID.");
  }

  const bodySha256 = await sha256Hex(bytes);
  try {
    await queue.send({
      type: "testagram.mpesa.stk.callback",
      version: 1,
      checkoutRequestId,
      bodyBase64: bytesToBase64(bytes),
      bodySha256,
      receivedAt: new Date().toISOString(),
    });
  } catch {
    return jsonError(503, "mpesa_callback_inbox_write_failed", "The M-Pesa callback could not be durably accepted.", {
      "retry-after": "5",
    });
  }

  // Safaricom may not retry failed callbacks. A 200 is returned only after the
  // exact original bytes have been accepted by Cloudflare Queues for durable
  // processing. Settlement happens asynchronously in the queue consumer.
  return new Response(JSON.stringify({ ResultCode: 0, ResultDesc: "Accepted" }), {
    status: 200,
    headers: {
      "content-type": "application/json; charset=utf-8",
      "cache-control": "no-store",
      "x-content-type-options": "nosniff",
      "x-testagram-edge": "cloudflare-api-gateway-v1",
      "x-testagram-mpesa-inbox": "accepted",
    },
  });
}

async function deliverMpesaCallbacks(batch, env) {
  const edgeToken = env.EDGE_PROXY_SHARED_TOKEN;
  const canonicalEdge = env.CANONICAL_RECOVERY_EDGE;
  if (!/^[a-f0-9]{64}$/i.test(edgeToken || "") || !canonicalEdge || typeof canonicalEdge.fetch !== "function") {
    for (const message of batch.messages) message.retry({ delaySeconds: 30 });
    return;
  }

  for (const message of batch.messages) {
    try {
      const item = message.body;
      if (
        item?.type !== "testagram.mpesa.stk.callback" ||
        item?.version !== 1 ||
        typeof item.checkoutRequestId !== "string" ||
        typeof item.bodyBase64 !== "string" ||
        typeof item.bodySha256 !== "string"
      ) {
        message.retry({ delaySeconds: 60 });
        continue;
      }

      const bytes = base64ToBytes(item.bodyBase64);
      if (
        bytes.byteLength === 0 ||
        bytes.byteLength > MPESA_CALLBACK_MAX_BYTES ||
        mpesaCheckoutRequestId(bytes) !== item.checkoutRequestId ||
        await sha256Hex(bytes) !== item.bodySha256
      ) {
        message.retry({ delaySeconds: 60 });
        continue;
      }

      const request = new Request("https://" + API_HOST + MPESA_CALLBACK_PATH, {
        method: "POST",
        headers: {
          "Authorization": "Bearer " + edgeToken,
          "Content-Type": "application/json",
          "Idempotency-Key": "mpesa:" + item.checkoutRequestId,
          "X-Testagram-Edge-Token": edgeToken,
        },
        body: bytes,
        redirect: "manual",
      });
      const response = await canonicalEdge.fetch(request);
      try { await response.body?.cancel(); } catch {}
      if (response.status >= 200 && response.status < 300) {
        message.ack();
      } else {
        message.retry({ delaySeconds: retryDelaySeconds(response) });
      }
    } catch {
      message.retry({ delaySeconds: 30 });
    }
  }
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

    if (request.method === "POST" && incoming.pathname === MPESA_CALLBACK_PATH) {
      return acceptMpesaCallback(request, env);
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
    return deliverMpesaCallbacks(batch, env);
  }
};
