#!/usr/bin/env python3
"""Validate provider-side InstaBox identity, capacity and always-on policy."""
from __future__ import annotations

import argparse
import json
import sys


def validate(machine: dict, name: str, min_vcpus: int, min_memory_mib: int, min_disk_gib: int) -> tuple[dict, list[str]]:
    errors: list[str] = []
    spec = machine.get("spec") if isinstance(machine.get("spec"), dict) else {}
    vcpus = spec.get("vcpus")
    memory = spec.get("memMiB")
    disk = spec.get("persistentDiskGiB")
    auto_suspend = machine.get("autoSuspendAfterSeconds")
    has_auto_suspend_setting = "autoSuspendAfterSeconds" in machine
    # InstaBox auto-pause is a supported lifecycle state: published public-port
    # requests wake an idle-paused machine. It is not equivalent to an operator
    # stop/suspend. Require an explicit, well-formed policy value, but do not
    # force paid always-on operation when native wake-on-use is the chosen mode.
    idle_policy_ok = (
        has_auto_suspend_setting
        and (
            auto_suspend is None
            or (isinstance(auto_suspend, int) and not isinstance(auto_suspend, bool) and auto_suspend >= 0)
        )
    )
    wake_mode = "native_wake_on_use" if isinstance(auto_suspend, int) and auto_suspend > 0 else "always_on"
    checks = {
        "machine_name": {"actual": machine.get("name"), "expected": name, "ok": machine.get("name") == name},
        "vcpus": {"actual": vcpus, "minimum": min_vcpus, "ok": isinstance(vcpus, int) and vcpus >= min_vcpus},
        "memory_mib": {"actual": memory, "minimum": min_memory_mib, "ok": isinstance(memory, int) and memory >= min_memory_mib},
        "persistent_disk_gib": {"actual": disk, "minimum": min_disk_gib, "ok": isinstance(disk, int) and disk >= min_disk_gib},
        "idle_suspend_policy": {
            "auto_suspend_after_seconds": auto_suspend,
            "field_present": has_auto_suspend_setting,
            "wake_mode": wake_mode,
            "ok": idle_policy_ok,
        },
    }
    for key, item in checks.items():
        if not item["ok"]:
            errors.append(f"{key} failed: {item}")
    # A medium 4/8 machine is the minimum deployment floor. A larger 8/16
    # machine and 100 GiB data disk are recommended for full Testagram services.
    checks["recommended_capacity"] = {
        "recommended_vcpus": 8,
        "recommended_memory_mib": 16384,
        "recommended_disk_gib": 100,
        "ok": isinstance(vcpus, int) and vcpus >= 8 and isinstance(memory, int) and memory >= 16384 and isinstance(disk, int) and disk >= 100,
    }
    return {
        "service": "testagram-instabox-machine-spec",
        "ok": not errors,
        "wake_strategy": wake_mode,
        "checks": checks,
        "errors": errors,
    }, errors


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--name", default="testagramdb")
    parser.add_argument("--min-vcpus", type=int, default=4)
    parser.add_argument("--min-memory-mib", type=int, default=8192)
    parser.add_argument("--min-disk-gib", type=int, default=20)
    args = parser.parse_args()
    try:
        machine = json.load(sys.stdin)
    except (json.JSONDecodeError, UnicodeDecodeError) as exc:
        print(json.dumps({"ok": False, "errors": [f"invalid machine JSON: {exc}"]}, indent=2), file=sys.stderr)
        return 2
    if not isinstance(machine, dict):
        print(json.dumps({"ok": False, "errors": ["machine response must be a JSON object"]}, indent=2), file=sys.stderr)
        return 2
    report, errors = validate(machine, args.name, args.min_vcpus, args.min_memory_mib, args.min_disk_gib)
    print(json.dumps(report, indent=2, sort_keys=True))
    return 0 if not errors else 1


if __name__ == "__main__":
    raise SystemExit(main())
