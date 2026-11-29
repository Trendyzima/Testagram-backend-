export interface Env {
  TESTAGRAM_BOUNCE_INGRESS_URL: string;
  TESTAGRAM_BOUNCE_INGRESS_SECRET: string;
  BOUNCE_DELIVERIES: DurableObjectNamespace;
}

interface BounceDeliveryRecord {
  recipient: string;
  bodyHash: string;
  status: "pending" | "accepted" | "dead";
  attempts: number;
  createdAt: number;
  lastStatus?: number;
  acceptedAt?: number;
  deadAt?: number;
}

const MAX_MESSAGE_BYTES = 1 << 20;
const MAX_DELIVERY_ATTEMPTS = 40;
const MAX_DELIVERY_AGE_MS = 14 * 24 * 60 * 60 * 1000;
const RECIPIENT = /^b\+[A-Za-z0-9_-]{32}@bounces\.testagram\.site$/;
const RETRYABLE_BACKOFF_CAP_MS = 6 * 60 * 60 * 1000;
const RETAINED_TOMBSTONE_MS = 30 * 24 * 60 * 60 * 1000;

function toHex(bytes: ArrayBuffer): string {
  return Array.from(new Uint8Array(bytes), (value) => value.toString(16).padStart(2, "0")).join("");
}

function canonicalRecipient(value: string): string {
  const at = value.lastIndexOf("@");
  return at > 0
    ? value.slice(0, at) + "@" + value.slice(at + 1).toLowerCase()
    : value;
}

async function hmacHex(secret: string, payload: string): Promise<string> {
  const key = await crypto.subtle.importKey(
    "raw",
    new TextEncoder().encode(secret),
    { name: "HMAC", hash: "SHA-256" },
    false,
    ["sign"],
  );
  return toHex(await crypto.subtle.sign("HMAC", key, new TextEncoder().encode(payload)));
}

async function signedBounceHeaders(
  secret: string,
  recipient: string,
  raw: ArrayBuffer,
): Promise<Record<string, string>> {
  const timestamp = Math.floor(Date.now() / 1000).toString();
  const bodyHash = toHex(await crypto.subtle.digest("SHA-256", raw));
  const payload = timestamp + "\n" + canonicalRecipient(recipient) + "\n" + bodyHash;
  const signature = await hmacHex(secret, payload);
  return {
    "Content-Type": "message/rfc822",
    "X-Testagram-Timestamp": timestamp,
    "X-Testagram-Recipient": canonicalRecipient(recipient),
    "X-Testagram-Signature": "sha256=" + signature,
  };
}

function retryDelayMs(attempt: number): number {
  return Math.min(RETRYABLE_BACKOFF_CAP_MS, 1000 * (2 ** Math.min(attempt, 15)));
}

/**
 * One durable object per unique (VERP recipient, RFC5322 body hash).
 *
 * The Email Worker acknowledges a bounce only after this object has persisted
 * the original bytes and scheduled an alarm. API cold starts, 503 recovery
 * markers, transient network failures and temporary auth/configuration failures
 * are retried here; they are never delegated to undocumented SMTP retry
 * behavior from an Email Worker exception.
 */
export class BounceDelivery {
  constructor(
    private readonly state: DurableObjectState,
    private readonly env: Env,
  ) {}

  async fetch(request: Request): Promise<Response> {
    const url = new URL(request.url);
    if (request.method === "POST" && url.pathname === "/health") {
      await this.state.storage.put("health_probe", Date.now());
      await this.state.storage.delete("health_probe");
      return new Response(null, { status: 204 });
    }
    if (request.method !== "POST" || url.pathname !== "/enqueue") {
      return new Response("Not found", { status: 404 });
    }

    const recipient = canonicalRecipient(request.headers.get("X-Testagram-Recipient") || "");
    if (!RECIPIENT.test(recipient)) {
      return new Response("Invalid bounce recipient", { status: 400 });
    }

    const raw = await request.arrayBuffer();
    if (raw.byteLength <= 0 || raw.byteLength > MAX_MESSAGE_BYTES) {
      return new Response("Invalid bounce payload size", { status: 413 });
    }

    const bodyHash = toHex(await crypto.subtle.digest("SHA-256", raw));
    const existing = await this.state.storage.get<BounceDeliveryRecord>("record");
    if (existing) {
      // The deterministic Durable Object name makes duplicate Cloudflare
      // deliveries converge on the same durable record.
      return Response.json({
        ok: true,
        duplicate: true,
        status: existing.status,
      }, { status: 202 });
    }

    const record: BounceDeliveryRecord = {
      recipient,
      bodyHash,
      status: "pending",
      attempts: 0,
      createdAt: Date.now(),
    };
    try {
      await this.state.storage.put("raw", raw);
      await this.state.storage.put("record", record);
      await this.state.storage.setAlarm(Date.now() + 1000);
    } catch (error) {
      // Never leave an un-scheduled partial delivery that looks accepted.
      await this.state.storage.deleteAll().catch(() => {});
      throw error;
    }
    return Response.json({ ok: true, accepted: true }, { status: 202 });
  }

  async alarm(): Promise<void> {
    const record = await this.state.storage.get<BounceDeliveryRecord>("record");
    if (!record) return;

    if (record.status === "accepted" || record.status === "dead") {
      // Keep the compact tombstone long enough to absorb duplicate DSNs.
      if (Date.now() - (record.acceptedAt || record.deadAt || record.createdAt) >= RETAINED_TOMBSTONE_MS) {
        await this.state.storage.deleteAll();
      } else {
        await this.state.storage.setAlarm(
          (record.acceptedAt || record.deadAt || record.createdAt) + RETAINED_TOMBSTONE_MS,
        );
      }
      return;
    }

    const raw = await this.state.storage.get<ArrayBuffer>("raw");
    if (!raw || raw.byteLength <= 0 || raw.byteLength > MAX_MESSAGE_BYTES) {
      await this.markDead(record, 0, "durable bounce payload missing or invalid");
      return;
    }
    const currentHash = toHex(await crypto.subtle.digest("SHA-256", raw));
    if (currentHash !== record.bodyHash) {
      await this.markDead(record, 0, "durable bounce payload digest mismatch");
      return;
    }

    let response: Response;
    try {
      const headers = await signedBounceHeaders(
        this.env.TESTAGRAM_BOUNCE_INGRESS_SECRET,
        record.recipient,
        raw,
      );
      response = await fetch(this.env.TESTAGRAM_BOUNCE_INGRESS_URL, {
        method: "POST",
        headers,
        body: raw,
        redirect: "error",
      });
    } catch {
      await this.scheduleRetry(record, 0, "API transport or signing failure");
      return;
    }

    if (response.ok) {
      record.status = "accepted";
      record.acceptedAt = Date.now();
      record.lastStatus = response.status;
      await this.state.storage.put("record", record);
      await this.state.storage.delete("raw");
      await this.state.storage.setAlarm(record.acceptedAt + RETAINED_TOMBSTONE_MS);
      console.log("bounce_delivery_accepted", {
        deliveryId: this.state.id.toString(),
        status: response.status,
        attempts: record.attempts + 1,
      });
      return;
    }

    if ([400, 413, 422].includes(response.status)) {
      await this.markDead(record, response.status, "permanent API rejection");
      return;
    }
    await this.scheduleRetry(record, response.status, "transient API response");
  }

  private async scheduleRetry(
    record: BounceDeliveryRecord,
    status: number,
    reason: string,
  ): Promise<void> {
    record.attempts += 1;
    record.lastStatus = status || undefined;
    if (
      record.attempts >= MAX_DELIVERY_ATTEMPTS ||
      Date.now() - record.createdAt >= MAX_DELIVERY_AGE_MS
    ) {
      await this.markDead(record, status, reason + "; retry budget exhausted");
      return;
    }

    await this.state.storage.put("record", record);
    const delay = retryDelayMs(record.attempts);
    await this.state.storage.setAlarm(Date.now() + delay);
    console.warn("bounce_delivery_retry_scheduled", {
      deliveryId: this.state.id.toString(),
      attempt: record.attempts,
      status,
      delayMs: delay,
    });
  }

  private async markDead(
    record: BounceDeliveryRecord,
    status: number,
    reason: string,
  ): Promise<void> {
    record.status = "dead";
    record.deadAt = Date.now();
    record.lastStatus = status || undefined;
    await this.state.storage.put("record", record);
    await this.state.storage.setAlarm(record.deadAt + RETAINED_TOMBSTONE_MS);
    console.error("bounce_delivery_dead_lettered", {
      deliveryId: this.state.id.toString(),
      attempts: record.attempts,
      status,
      reason,
    });
  }
}

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    const url = new URL(request.url);
    if (request.method !== "POST" || url.pathname !== "/__health") {
      return new Response("Not found", { status: 404 });
    }

    const timestamp = request.headers.get("X-Testagram-Health-Timestamp") || "";
    const signature = (request.headers.get("X-Testagram-Health-Signature") || "").toLowerCase();
    const signedAt = Number(timestamp);
    if (
      !/^\d{10}$/.test(timestamp) ||
      !Number.isSafeInteger(signedAt) ||
      Math.abs(Math.floor(Date.now() / 1000) - signedAt) > 300 ||
      env.TESTAGRAM_BOUNCE_INGRESS_SECRET.length < 32
    ) {
      return new Response("Unauthorized", { status: 401 });
    }

    const expected = await hmacHex(env.TESTAGRAM_BOUNCE_INGRESS_SECRET, "health\n" + timestamp);
    if (signature.length !== expected.length) {
      return new Response("Unauthorized", { status: 401 });
    }
    let mismatch = 0;
    for (let index = 0; index < expected.length; index += 1) {
      mismatch |= signature.charCodeAt(index) ^ expected.charCodeAt(index);
    }
    if (mismatch !== 0) {
      return new Response("Unauthorized", { status: 401 });
    }

    try {
      const durableProbe = env.BOUNCE_DELIVERIES.get(
        env.BOUNCE_DELIVERIES.idFromName("testagram-bounce-health-v1"),
      );
      const durableResponse = await durableProbe.fetch(
        new Request("https://bounce.internal/health", { method: "POST" }),
      );
      if (durableResponse.status !== 204) {
        return new Response("Testagram durable bounce storage probe failed", { status: 503 });
      }

      let probe: Response | null = null;
      for (let attempt = 0; attempt < 2; attempt += 1) {
        probe = await fetch(env.TESTAGRAM_BOUNCE_INGRESS_URL, {
          method: "POST",
          headers: { "Content-Type": "message/rfc822" },
          body: new Uint8Array(0),
          redirect: "error",
        });
        const recovery = probe.headers.get("X-Testagram-Recovery");
        if (probe.status === 503 && (recovery === "ready" || recovery === "attempted") && attempt === 0) {
          const retryAfter = Number(probe.headers.get("Retry-After") || "1");
          await new Promise((resolve) => setTimeout(resolve, Math.min(5, Math.max(1, retryAfter)) * 1000));
          continue;
        }
        break;
      }
      if (
        !probe ||
        probe.status !== 401 ||
        probe.headers.get("X-Testagram-Bounce-Endpoint") !== "native-v1"
      ) {
        return new Response("Testagram bounce endpoint probe failed", { status: 503 });
      }
      return new Response(null, { status: 204 });
    } catch {
      return new Response("Testagram bounce endpoint unreachable", { status: 503 });
    }
  },

  async email(message: ForwardableEmailMessage, env: Env): Promise<void> {
    const rawRecipient = message.to.trim();
    const at = rawRecipient.lastIndexOf("@");
    const recipient = at > 0
      ? rawRecipient.slice(0, at) + "@" + rawRecipient.slice(at + 1).toLowerCase()
      : rawRecipient;
    if (!RECIPIENT.test(recipient)) {
      message.setReject("Unknown Testagram bounce address");
      return;
    }
    // Cloudflare prepends its own Authentication-Results header before
    // invoking Email Workers. Do not trust sender-supplied auth-result headers.
    const authenticationResults = message.headers.get("authentication-results") || "";
    const trustedAuthenticationResult = authenticationResults
      .split(/,\s*(?=[A-Za-z0-9.-]+\s*;)/, 1)[0]
      .trim();
    if (
      !/^mx\.cloudflare\.net\s*;/i.test(trustedAuthenticationResult) ||
      !/\b(?:spf|dkim|dmarc)=pass\b/i.test(trustedAuthenticationResult)
    ) {
      // A valid DSN may be emitted by an MTA whose From domain does not align
      // for DMARC. Accept a Cloudflare-verified SPF, DKIM, or DMARC pass; the
      // opaque VERP token and Testagram HMAC remain the authoritative correlation.
      message.setReject("Cloudflare email authentication did not pass");
      return;
    }
    const secret = env.TESTAGRAM_BOUNCE_INGRESS_SECRET;
    if (!env.TESTAGRAM_BOUNCE_INGRESS_URL || typeof secret !== "string" || secret.length < 32) {
      throw new Error("Testagram bounce ingress is not configured");
    }
    if (message.rawSize <= 0 || message.rawSize > MAX_MESSAGE_BYTES) {
      message.setReject("Bounce report exceeds the accepted size limit");
      return;
    }

    // Preserve the original RFC 5322 bytes. The durable object accepts the
    // event before the Email Worker returns; delivery retries happen later
    // with a fresh five-minute HMAC timestamp on each attempt.
    const raw = await new Response(message.raw).arrayBuffer();
    if (raw.byteLength <= 0 || raw.byteLength > MAX_MESSAGE_BYTES) {
      message.setReject("Bounce report exceeds the accepted size limit");
      return;
    }
    const bodyHash = toHex(await crypto.subtle.digest("SHA-256", raw));
    const deliveryId = toHex(await crypto.subtle.digest(
      "SHA-256",
      new TextEncoder().encode(recipient + "\n" + bodyHash),
    ));
    const stub = env.BOUNCE_DELIVERIES.get(env.BOUNCE_DELIVERIES.idFromName(deliveryId));
    const accepted = await stub.fetch(new Request("https://bounce.internal/enqueue", {
      method: "POST",
      headers: { "X-Testagram-Recipient": recipient },
      body: raw,
    }));
    if (accepted.status !== 202) {
      throw new Error("Testagram could not durably accept bounce delivery (HTTP " + accepted.status + ")");
    }
  },
} satisfies ExportedHandler<Env>;
