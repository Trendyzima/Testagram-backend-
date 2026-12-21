#!/usr/bin/env python3
"""External Instabox watchdog for Testagram. Python standard library only."""
from __future__ import annotations

import json
import os
from datetime import datetime, timezone
import sys
import time
import urllib.error
import urllib.request
from dataclasses import dataclass
from typing import Any
from urllib.parse import quote, urlencode, urlparse

API_BASE = os.getenv("INSTABOX_API_BASE_URL", "https://api.instabox.sh").rstrip("/")
API_KEY = os.getenv("INSTABOX_WATCHDOG_API_KEY", "")
API_KEY_HEADER = os.getenv("INSTABOX_WATCHDOG_API_KEY_HEADER", "Authorization")
MACHINE_ID = os.getenv("INSTABOX_MACHINE_ID", "")
MACHINE_NAME = os.getenv("INSTABOX_MACHINE_NAME", "testagramdb")
HEALTH_URL = os.getenv("TESTAGRAM_HEALTH_URL", "https://api.testagram.site/healthz")
STATE_FILE = os.getenv("WATCHDOG_STATE_FILE", ".watchdog-state.json")
WEBHOOK_URL = os.getenv("WATCHDOG_ALERT_WEBHOOK", "")
PROBE_INTERVAL = int(os.getenv("WATCHDOG_PROBE_INTERVAL_SECONDS", "15"))
PROBE_TIMEOUT = int(os.getenv("WATCHDOG_PROBE_TIMEOUT_SECONDS", "10"))
OPERATION_TIMEOUT = int(os.getenv("WATCHDOG_OPERATION_TIMEOUT_SECONDS", "300"))
RECOVERY_HEALTH_TIMEOUT = int(os.getenv("WATCHDOG_RECOVERY_HEALTH_TIMEOUT_SECONDS", "300"))
RESTART_COOLDOWN = int(os.getenv("WATCHDOG_RESTART_COOLDOWN_SECONDS", "900"))
AUTO_RECOVERY_RAW = os.getenv("WATCHDOG_AUTO_RECOVERY_ENABLED", "false").lower()
RESUME_SUSPENDED_RAW = os.getenv("WATCHDOG_RESUME_SUSPENDED_ENABLED", "false").lower()
DRY_RUN = os.getenv("WATCHDOG_DRY_RUN", "false").lower() == "true"


class WatchdogError(RuntimeError):
    pass


class ProbeConfigurationError(WatchdogError):
    """A 4xx health response indicates a bad probe contract, not an outage."""



@dataclass
class API:
    base: str = API_BASE
    key: str = API_KEY

    def request(self, method: str, path: str, body: dict[str, Any] | None = None,
                idempotency_key: str | None = None) -> dict[str, Any]:
        if not self.key:
            raise WatchdogError("INSTABOX_WATCHDOG_API_KEY is not configured")
        headers = {"Accept": "application/json"}
        if API_KEY_HEADER == "Authorization":
            headers["Authorization"] = f"Bearer {self.key}"
        elif API_KEY_HEADER == "X-API-Key":
            if method != "GET":
                raise WatchdogError("read-only InstaBox credentials cannot issue lifecycle actions")
            headers["X-API-Key"] = self.key
        else:
            raise WatchdogError("unsupported InstaBox API authentication header")
        payload = None
        if body is not None:
            headers["Content-Type"] = "application/json"
            payload = json.dumps(body).encode()
        if idempotency_key:
            headers["Idempotency-Key"] = idempotency_key
        req = urllib.request.Request(self.base + path, data=payload, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=20) as response:
                raw = response.read()
        except urllib.error.HTTPError as exc:
            detail = exc.read(4096).decode("utf-8", "replace")
            if self.key:
                detail = detail.replace(self.key, "[REDACTED]")
            raise WatchdogError(f"Instabox API {method} {path} returned HTTP {exc.code}: {detail}") from exc
        except (urllib.error.URLError, TimeoutError) as exc:
            raise WatchdogError(f"Instabox API unavailable for {method} {path}: {exc}") from exc
        if not raw:
            return {}
        try:
            data = json.loads(raw)
        except json.JSONDecodeError as exc:
            raise WatchdogError(f"Instabox API returned non-JSON for {method} {path}") from exc
        if not isinstance(data, dict):
            raise WatchdogError(f"Instabox API returned an unexpected response for {method} {path}")
        return data


def unwrap(data: dict[str, Any], key: str | None = None) -> dict[str, Any]:
    if key and isinstance(data.get(key), dict):
        return data[key]
    if isinstance(data.get("data"), dict):
        inner = data["data"]
        if key and isinstance(inner.get(key), dict):
            return inner[key]
        return inner
    return data


def load_state() -> dict[str, Any]:
    try:
        with open(STATE_FILE, encoding="utf-8") as handle:
            value = json.load(handle)
        return value if isinstance(value, dict) else {}
    except FileNotFoundError:
        return {}
    except (OSError, json.JSONDecodeError):
        return {}


def save_state(state: dict[str, Any]) -> None:
    tmp = STATE_FILE + ".tmp"
    with open(tmp, "w", encoding="utf-8") as handle:
        json.dump(state, handle)
    os.replace(tmp, STATE_FILE)


def emit(message: str) -> None:
    print(f"instabox-watchdog: {message}", flush=True)


def notify(message: str, severity: str = "warning") -> None:
    emit(message)
    if not WEBHOOK_URL:
        return
    if severity == "critical":
        state = load_state()
        now = int(time.time())
        if now - int(state.get("last_critical_alert_at", 0)) < 1800:
            emit("critical webhook alert suppressed by 30-minute notification cooldown")
            return
        state["last_critical_alert_at"] = now
        save_state(state)
    payload = json.dumps({"text": f"[Testagram VPS {severity}] {message}"}).encode()
    req = urllib.request.Request(WEBHOOK_URL, data=payload,
                                 headers={"Content-Type": "application/json"}, method="POST")
    try:
        with urllib.request.urlopen(req, timeout=10):
            pass
    except Exception as exc:  # notifications must not hide the recovery result
        emit(f"notification delivery failed: {type(exc).__name__}")


def probe(url: str) -> tuple[bool, str]:
    if not url:
        return False, "URL not configured"
    req = urllib.request.Request(url, headers={"User-Agent": "Testagram-Instabox-Watchdog/1.0"})
    try:
        with urllib.request.urlopen(req, timeout=PROBE_TIMEOUT) as response:
            if 200 <= response.status < 300:
                return True, f"HTTP {response.status}"
            return False, f"HTTP {response.status}"
    except urllib.error.HTTPError as exc:
        # A 4xx response is an endpoint, routing, or authorization problem.
        # Never interpret it as machine failure: an enabled watchdog must not
        # stop/start a healthy VPS because its probe URL is wrong or blocked.
        if 400 <= exc.code < 500:
            raise ProbeConfigurationError(
                f"Health probe {urlparse(url).path or '/'} returned HTTP {exc.code}; "
                "refusing automatic lifecycle action until the probe contract is corrected"
            ) from exc
        return False, f"HTTP {exc.code}"
    except (urllib.error.URLError, TimeoutError) as exc:
        return False, type(exc).__name__


def resolve_machine_id(api: API) -> str:
    if MACHINE_ID:
        return MACHINE_ID
    if not MACHINE_NAME:
        raise WatchdogError("Configure INSTABOX_MACHINE_NAME or INSTABOX_MACHINE_ID")
    cursor = None
    matches: list[dict[str, Any]] = []
    # Resolve by exact name across every page; never guess among duplicates.
    for _ in range(10):
        query = {"limit": "100"}
        if cursor:
            query["cursor"] = cursor
        result = api.request("GET", "/v1/machines?" + urlencode(query))
        page = unwrap(result)
        machines = page.get("machines")
        if not isinstance(machines, list):
            raise WatchdogError("Instabox machine-list response is missing its machines array")
        matches.extend(item for item in machines
                       if isinstance(item, dict) and item.get("name") == MACHINE_NAME)
        cursor = page.get("nextCursor")
        if not cursor:
            break
    else:
        raise WatchdogError("Instabox machine list exceeded ten pages; refusing ambiguous resolution")
    if len(matches) != 1 or not matches[0].get("id"):
        raise WatchdogError(
            f"Expected exactly one Instabox machine named {MACHINE_NAME!r}; found {len(matches)}"
        )
    return str(matches[0]["id"])


def wait_for_service() -> str:
    # Provider lifecycle completion is authoritative for the VPS wake itself.
    # Public HTTP liveness is a separate application/routing check. A 404 is
    # a probe-contract/routing defect, not evidence that resume failed; never
    # undo or misreport a successful provider resume because of that defect.
    deadline = time.monotonic() + RECOVERY_HEALTH_TIMEOUT
    while True:
        try:
            health_ok, health_detail = probe(HEALTH_URL)
        except ProbeConfigurationError as exc:
            detail = str(exc)
            emit(f"provider lifecycle verified; application liveness UNVERIFIED: {detail}")
            return f"provider running; application liveness unverified ({detail})"
        if health_ok:
            emit(f"recovery verified: public liveness={health_detail}")
            return f"public API liveness verified ({health_detail})"
        if time.monotonic() >= deadline:
            raise WatchdogError(
                f"Provider reports machine running, but Testagram liveness did not recover "
                f"within {RECOVERY_HEALTH_TIMEOUT}s (health={health_detail})"
            )
        emit(f"provider running; waiting for public API liveness: {health_detail}")
        time.sleep(PROBE_INTERVAL)


def machine_snapshot(api: API) -> dict[str, Any]:
    result = api.request("GET", f"/v1/machines/{quote(MACHINE_ID, safe='')}")
    machine = unwrap(result, "machine")
    required = ("id", "state", "desiredState")
    missing = [field for field in required if field not in machine]
    if missing:
        raise WatchdogError("Machine response missing required fields: " + ", ".join(missing))
    if str(machine["id"]) != MACHINE_ID:
        raise WatchdogError("Instabox returned a different machine ID; refusing lifecycle action")
    if MACHINE_NAME and machine.get("name") != MACHINE_NAME:
        raise WatchdogError("Instabox machine name changed; refusing lifecycle action")
    return machine


def operation_from(result: dict[str, Any]) -> dict[str, Any]:
    return unwrap(result, "operation")


def wait_operation(api: API, result: dict[str, Any], expected: str) -> None:
    op = operation_from(result)
    op_id = op.get("id")
    if not op_id:
        # Some synchronous responses return the machine directly.
        machine = unwrap(result, "machine")
        if machine.get("state") == expected:
            return
        raise WatchdogError("Lifecycle response contained no operation ID")
    deadline = time.monotonic() + OPERATION_TIMEOUT
    while time.monotonic() < deadline:
        current = unwrap(api.request("GET", f"/v1/operations/{quote(str(op_id), safe='')}"), "operation")
        state = current.get("state")
        if state == "succeeded":
            final_machine = machine_snapshot(api)
            if final_machine["state"] != expected:
                raise WatchdogError(
                    f"Instabox operation {op_id} succeeded but machine state is "
                    f"{final_machine['state']!r}, expected {expected!r}"
                )
            return
        if state == "failed":
            error = current.get("error") or {}
            raise WatchdogError(f"Instabox operation {op_id} failed: {json.dumps(error)[:1000]}")
        time.sleep(5)
    raise WatchdogError(f"Instabox operation {op_id} did not finish within {OPERATION_TIMEOUT}s")


def lifecycle(api: API, action: str) -> None:
    # Each logical operation gets a unique idempotency key. It is never reused
    # for a different action or a later incident.
    key = f"testagram-watchdog-{MACHINE_ID}-{action}-{int(time.time())}"
    emit(f"requesting provider lifecycle action={action} machine={MACHINE_ID}")
    result = api.request("POST", f"/v1/machines/{quote(MACHINE_ID, safe='')}/{action}", {},
                         idempotency_key=key)
    expected = "running" if action in ("start", "resume", "wake") else "stopped"
    wait_operation(api, result, expected)
    final = machine_snapshot(api)
    emit(f"provider lifecycle verified: action={action} state={final['state']} desiredState={final['desiredState']}")


def check_running_service(api: API, state: dict[str, Any]) -> str:
    """Probe public liveness while the provider says running; never restart a running VPS."""
    failures: list[str] = []
    for attempt in range(1, 4):
        try:
            healthy, detail = probe(HEALTH_URL)
        except ProbeConfigurationError:
            # A bad URL/route is configuration trouble, not a reason to power-cycle a VPS.
            raise
        if healthy:
            state["last_provider_running_at"] = int(time.time())
            state["consecutive_health_failures"] = 0
            save_state(state)
            emit(f"provider running; public API liveness healthy ({detail})")
            return f"running; public API liveness healthy ({detail}); no restart triggered"
        failures.append(detail)
        emit(f"provider running; liveness probe {attempt}/3 failed ({detail})")
        if attempt < 3:
            time.sleep(PROBE_INTERVAL)

    state["last_provider_running_at"] = int(time.time())
    state["consecutive_health_failures"] = int(state.get("consecutive_health_failures", 0)) + 3
    save_state(state)
    message = (
        "provider reports VPS running but public API liveness failed three consecutive probes "
        f"({', '.join(failures)}); no lifecycle action initiated"
    )
    notify(message, "warning")
    return message


def recover_suspended(api: API, state: dict[str, Any]) -> str:
    """Wake only a provider-confirmed auto-suspended machine after explicit approval."""
    now = int(time.time())
    # Idle auto-suspension is normally recovered by genuine public traffic.
    # The optional operator override may use /wake only when autoSuspendedAt
    # proves the provider paused it; it never uses /resume on a manual pause.
    if AUTO_RECOVERY_RAW != "true" or RESUME_SUSPENDED_RAW != "true" or DRY_RUN:
        return "suspended machine left to InstaBox native wake-on-request; explicit auto-suspend wake approval is disabled"
    last_action_at = state.get("last_action_at", 0)
    try:
        last_action_at = int(last_action_at)
    except (TypeError, ValueError):
        raise WatchdogError("Watchdog state has an invalid last_action_at timestamp")
    if last_action_at > now + 60:
        raise WatchdogError("Watchdog state timestamp is in the future; refusing automatic recovery")
    if last_action_at and now - last_action_at < RESTART_COOLDOWN:
        remaining = RESTART_COOLDOWN - (now - last_action_at)
        raise WatchdogError(
            f"local recovery cooldown active for another {remaining}s; "
            "recovery is deferred and will be retried by the next scheduled check"
        )

    latest = machine_snapshot(api)
    if latest["state"] != "suspended":
        return (f"machine state changed during wake request "
                f"(state={latest['state']}, desiredState={latest['desiredState']}); no action")
    if latest["desiredState"] != "running":
        return f"desiredState={latest['desiredState']}; respecting operator intent; no wake"
    auto_suspended_at = latest.get("autoSuspendedAt")
    if not isinstance(auto_suspended_at, str) or not auto_suspended_at:
        return "suspended machine has no provider autoSuspendedAt marker; treating it as an operator pause and refusing wake"
    try:
        parsed_auto_suspended_at = datetime.fromisoformat(auto_suspended_at.replace("Z", "+00:00"))
    except ValueError as exc:
        raise WatchdogError("InstaBox returned an invalid autoSuspendedAt timestamp") from exc
    if parsed_auto_suspended_at.tzinfo is None:
        raise WatchdogError("InstaBox autoSuspendedAt timestamp is missing its timezone")
    if latest.get("operationId"):
        return f"machine has active operation {latest['operationId']}; no wake"

    cooldown_until = latest.get("cooldownUntil")
    if cooldown_until:
        try:
            deadline = datetime.fromisoformat(cooldown_until.replace("Z", "+00:00"))
        except (AttributeError, ValueError):
            raise WatchdogError("Instabox returned an invalid cooldownUntil timestamp")
        if deadline > datetime.now(timezone.utc):
            raise WatchdogError(
                f"Instabox provider cooldown is active until {cooldown_until}; "
                "automatic wake is deferred until the provider permits it"
            )

    state.update(last_action_at=now, last_action="wake")
    save_state(state)
    lifecycle(api, "wake")
    application_status = wait_for_service()
    return f"woke auto-suspended machine; {application_status}"


def recover_stopped(api: API, state: dict[str, Any]) -> str:
    now = int(time.time())
    # Enforce the recovery approval boundary in the program itself, not only
    # in GitHub Actions. Direct/manual invocations remain read-only by default.
    if AUTO_RECOVERY_RAW != "true" or DRY_RUN:
        return "DRY RUN: recovery is not explicitly enabled; would start stopped machine"
    last_action_at = state.get("last_action_at", 0)
    try:
        last_action_at = int(last_action_at)
    except (TypeError, ValueError):
        raise WatchdogError("Watchdog state has an invalid last_action_at timestamp")
    if last_action_at > now + 60:
        raise WatchdogError("Watchdog state timestamp is in the future; refusing automatic recovery")
    if last_action_at and now - last_action_at < RESTART_COOLDOWN:
        remaining = RESTART_COOLDOWN - (now - last_action_at)
        raise WatchdogError(
            f"local recovery cooldown active for another {remaining}s; "
            "recovery is deferred and will be retried by the next scheduled check"
        )
    state.update(last_action_at=now, last_action="start")
    save_state(state)
    lifecycle(api, "start")
    application_status = wait_for_service()
    return f"started stopped machine; {application_status}"



def main() -> int:
    global MACHINE_ID
    if WEBHOOK_URL and urlparse(WEBHOOK_URL).scheme != "https":
        raise WatchdogError("Alert webhook URL must use HTTPS")
    if (PROBE_INTERVAL < 1 or PROBE_TIMEOUT < 1
            or OPERATION_TIMEOUT < 1 or RECOVERY_HEALTH_TIMEOUT < 1
            or RESTART_COOLDOWN < 0):
        raise WatchdogError("Unsafe watchdog thresholds: require positive probe/operation/recovery timeouts and a non-negative restart cooldown")
    if AUTO_RECOVERY_RAW not in ("true", "false"):
        raise WatchdogError("WATCHDOG_AUTO_RECOVERY_ENABLED must be exactly true or false")
    if RESUME_SUSPENDED_RAW not in ("true", "false"):
        raise WatchdogError("WATCHDOG_RESUME_SUSPENDED_ENABLED must be exactly true or false")
    if not API_KEY:
        raise WatchdogError("INSTABOX_WATCHDOG_API_KEY is required for provider-state monitoring")
    if not MACHINE_ID and not MACHINE_NAME:
        raise WatchdogError("Configure INSTABOX_MACHINE_NAME or INSTABOX_MACHINE_ID")
    if urlparse(API_BASE).scheme != "https":
        raise WatchdogError("Instabox API URL must use HTTPS")
    api = API()
    MACHINE_ID = resolve_machine_id(api)
    state = load_state()
    machine = machine_snapshot(api)
    machine_state = machine["state"]
    desired = machine["desiredState"]
    emit(f"machine={MACHINE_ID} state={machine_state} desiredState={desired}")

    cooldown_until = machine.get("cooldownUntil")
    if cooldown_until:
        try:
            deadline = datetime.fromisoformat(cooldown_until.replace("Z", "+00:00"))
        except (AttributeError, ValueError):
            raise WatchdogError("Instabox returned an invalid cooldownUntil timestamp")
        if deadline > datetime.now(timezone.utc):
            raise WatchdogError(
                f"Instabox provider cooldown is active until {cooldown_until}; "
                "recovery is deferred by the provider and will be retried on the next scheduled check"
            )

    if machine.get("operationId"):
        emit(f"machine has active operation {machine['operationId']}; leaving it undisturbed")
        return 0

    # Provider desiredState is the authoritative operator-intent boundary.
    # Never wake a machine that an operator intentionally stopped or suspended,
    # even when automatic recovery has been enabled for unexpected failures.
    # Native wake-on-request is the default idle-pause path. The optional
    # watchdog override above is separately approved and requires autoSuspendedAt.
    if desired != "running":
        emit(f"desiredState={desired}; respecting provider/operator intent; no lifecycle action")
        return 0

    if machine_state == "stopped":
        result = recover_stopped(api, state)
        if result.startswith("started"):
            notify(result, "recovery")
        else:
            emit(result)
        return 0
    if machine_state == "suspended":
        # Only provider-confirmed auto-suspension can use the dedicated wake
        # endpoint; manual pause remains operator intent.
        result = recover_suspended(api, state)
        if result.startswith("woke"):
            notify(result, "recovery")
        else:
            emit(result)
        return 0
    if machine_state in ("creating", "starting", "stopping", "suspending", "resuming", "deleting"):
        emit(f"machine lifecycle is already {machine_state}; waiting for next scheduled check")
        return 0
    if machine_state == "deleted":
        raise WatchdogError("Machine is deleted; watchdog will not recreate or replace it")
    if machine_state == "error":
        raise WatchdogError("Machine is in provider error state; refusing automatic stop/start")
    if machine_state != "running":
        raise WatchdogError(f"Unrecognized machine state {machine_state!r}; refusing action")
    # Running means no restart trigger. Only provider stopped/suspended
    # states above can initiate lifecycle recovery.
    check_running_service(api, state)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except WatchdogError as exc:
        notify(str(exc), "critical")
        sys.exit(1)
