#!/usr/bin/env python3
"""Fail-closed capacity and persistence check for the dedicated Testagram InstaBox VM."""
from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
from pathlib import Path


# An 8 GiB provider allocation does not expose every MiB to Linux: the guest
# kernel and virtual hardware reserve some memory. Keep a 512 MiB allowance
# while still requiring at least 7.5 GiB of usable guest-visible RAM.
DEFAULT_MIN_MEMORY_MIB = 7680


def mounted_target(path: str, mounts_file: str = "/proc/mounts") -> str | None:
    wanted = os.path.realpath(path)
    try:
        lines = Path(mounts_file).read_text(encoding="utf-8").splitlines()
    except OSError:
        return None
    for line in lines:
        fields = line.split()
        if len(fields) >= 3:
            target = fields[1].replace("\\040", " ")
            if os.path.realpath(target) == wanted:
                return target
    return None


def memory_total_mib(meminfo_file: str = "/proc/meminfo") -> int:
    for line in Path(meminfo_file).read_text(encoding="utf-8").splitlines():
        if line.startswith("MemTotal:"):
            return int(line.split()[1]) // 1024
    raise RuntimeError("MemTotal is missing from /proc/meminfo")


def docker_root_dir() -> str:
    command = ["docker", "info", "--format", "{{.DockerRootDir}}"]
    try:
        result = subprocess.run(command, check=True, capture_output=True, text=True, timeout=20)
    except subprocess.CalledProcessError:
        # The deployment operator uses passwordless sudo for Docker. Retry only
        # after the unprivileged query fails; never hide a successful response.
        result = subprocess.run(["sudo", *command], check=True, capture_output=True, text=True, timeout=20)
    value = result.stdout.strip()
    if not value.startswith("/"):
        raise RuntimeError("Docker did not return an absolute DockerRootDir")
    return os.path.realpath(value)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--min-vcpus", type=int, default=4)
    parser.add_argument(
        "--min-memory-mib",
        type=int,
        default=DEFAULT_MIN_MEMORY_MIB,
        help="Minimum guest-visible RAM in MiB (default: 7680 for an 8 GiB provider allocation)",
    )
    parser.add_argument("--min-data-free-gib", type=float, default=8.0)
    parser.add_argument("--docker-root", default=None, help="Test/inspection override; production reads docker info")
    parser.add_argument("--allow-non-data-docker-root", action="store_true")
    args = parser.parse_args()

    checks: dict[str, dict[str, object]] = {}
    errors: list[str] = []
    cpus = os.cpu_count() or 0
    checks["cpu"] = {"actual": cpus, "minimum": args.min_vcpus, "ok": cpus >= args.min_vcpus}
    if cpus < args.min_vcpus:
        errors.append(f"InstaBox VM exposes {cpus} vCPUs; at least {args.min_vcpus} are required")

    try:
        mem_mib = memory_total_mib()
        ok = mem_mib >= args.min_memory_mib
        checks["memory"] = {"actual_mib": mem_mib, "minimum_mib": args.min_memory_mib, "ok": ok}
        if not ok:
            errors.append(f"InstaBox VM has {mem_mib} MiB RAM; at least {args.min_memory_mib} MiB are required")
    except (OSError, ValueError, RuntimeError) as exc:
        checks["memory"] = {"ok": False, "error": str(exc)}
        errors.append(f"Cannot verify host memory: {exc}")

    data_mount = mounted_target("/data")
    data_disk = shutil.disk_usage("/data")
    data_free_gib = data_disk.free / (1024**3)
    mount_ok = data_mount == "/data"
    free_ok = data_free_gib >= args.min_data_free_gib
    checks["persistent_data"] = {
        "mount": data_mount,
        "required_mount": "/data",
        "free_gib": round(data_free_gib, 2),
        "minimum_free_gib": args.min_data_free_gib,
        "ok": mount_ok and free_ok,
    }
    if not mount_ok:
        errors.append("/data is not a separate mounted persistent disk; refusing to place production state on the root filesystem")
    if not free_ok:
        errors.append(f"/data has {data_free_gib:.2f} GiB free; at least {args.min_data_free_gib:.2f} GiB are required")

    try:
        docker_root = os.path.realpath(args.docker_root) if args.docker_root else docker_root_dir()
        docker_ok = docker_root == os.path.realpath("/data/docker")
        checks["docker_data_root"] = {
            "actual": docker_root,
            "required": os.path.realpath("/data/docker"),
            "ok": docker_ok or args.allow_non_data_docker_root,
        }
        if not docker_ok and not args.allow_non_data_docker_root:
            errors.append(f"Docker data root is {docker_root}; production volumes must persist under /data/docker")
    except (OSError, subprocess.SubprocessError, RuntimeError) as exc:
        checks["docker_data_root"] = {"ok": False, "error": str(exc)}
        errors.append(f"Cannot verify Docker data root: {exc}")

    report = {"service": "testagram-instabox-host-preflight", "ok": not errors, "checks": checks, "errors": errors}
    print(json.dumps(report, indent=2, sort_keys=True))
    return 0 if not errors else 1


if __name__ == "__main__":
    raise SystemExit(main())
