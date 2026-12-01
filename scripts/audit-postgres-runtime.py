#!/usr/bin/env python3
"""Read-only PostgreSQL runtime health and operational-risk audit for Testagram."""
from __future__ import annotations

import argparse
import json
import subprocess
import sys
from pathlib import Path

SQL = r"""
SELECT json_build_object(
  'server_version_num', current_setting('server_version_num')::integer,
  'max_connections', current_setting('max_connections')::integer,
  'shared_buffers_bytes', pg_size_bytes(current_setting('shared_buffers')),
  'work_mem_bytes', pg_size_bytes(current_setting('work_mem')),
  'maintenance_work_mem_bytes', pg_size_bytes(current_setting('maintenance_work_mem')),
  'wal_level', current_setting('wal_level'),
  'max_wal_size_bytes', pg_size_bytes(current_setting('max_wal_size')),
  'autovacuum', current_setting('autovacuum')::boolean,
  'track_io_timing', current_setting('track_io_timing')::boolean,
  'database_size_bytes', pg_database_size(current_database()),
  'active_sessions', (SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND state='active'),
  'idle_in_transaction_sessions', (SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND state LIKE 'idle in transaction%'),
  'oldest_idle_transaction_seconds', COALESCE((SELECT max(extract(epoch FROM now()-xact_start))::bigint FROM pg_stat_activity WHERE datname=current_database() AND state LIKE 'idle in transaction%' AND xact_start IS NOT NULL),0),
  'long_running_queries', (SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND state='active' AND query_start < now()-interval '120 seconds'),
  'deadlocks', COALESCE((SELECT deadlocks FROM pg_stat_database WHERE datname=current_database()),0),
  'temporary_bytes', COALESCE((SELECT temp_bytes FROM pg_stat_database WHERE datname=current_database()),0),
  'dead_tuples', COALESCE((SELECT sum(n_dead_tup) FROM pg_stat_user_tables),0),
  'invalid_indexes', (SELECT count(*) FROM pg_index WHERE NOT indisvalid),
  'replication_slots', (SELECT count(*) FROM pg_replication_slots),
  'inactive_replication_slots', (SELECT count(*) FROM pg_replication_slots WHERE NOT active)
)::text;
"""


def collect(compose_file: str, env_file: str, timeout: int = 45) -> dict:
    command = [
        "docker", "compose", "--env-file", env_file, "-f", compose_file,
        "exec", "-T", "postgres", "sh", "-ec",
        'psql -X -qAt -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "$1"',
        "testagram-postgres-audit", SQL,
    ]
    result = subprocess.run(command, check=True, capture_output=True, text=True, timeout=timeout)
    lines = [line.strip() for line in result.stdout.splitlines() if line.strip()]
    if len(lines) != 1:
        raise RuntimeError(f"expected one JSON row from PostgreSQL, received {len(lines)}")
    value = json.loads(lines[0])
    if not isinstance(value, dict):
        raise RuntimeError("PostgreSQL returned a non-object audit row")
    return value


def evaluate(metrics: dict) -> dict:
    errors: list[str] = []
    warnings: list[str] = []
    if metrics.get("server_version_num", 0) < 170000:
        errors.append("PostgreSQL 17 or newer is required by the supported VPS stack")
    if metrics.get("max_connections", 0) < 50:
        errors.append("max_connections is below the minimum operational floor of 50")
    if not metrics.get("autovacuum"):
        errors.append("autovacuum is disabled")
    if metrics.get("shared_buffers_bytes", 0) < 128 * 1024 * 1024:
        errors.append("shared_buffers is below 128 MiB")
    if metrics.get("wal_level") not in ("replica", "logical"):
        errors.append("wal_level must be replica or logical for supported backup/replication operations")
    if metrics.get("invalid_indexes", 0):
        errors.append(f"PostgreSQL reports {metrics['invalid_indexes']} invalid indexes")
    if metrics.get("oldest_idle_transaction_seconds", 0) > 300:
        warnings.append("an idle-in-transaction session has been open for more than five minutes")
    if metrics.get("long_running_queries", 0):
        warnings.append(f"{metrics['long_running_queries']} active query/queries have run longer than 120 seconds")
    if metrics.get("inactive_replication_slots", 0):
        warnings.append(f"{metrics['inactive_replication_slots']} inactive replication slot(s) may retain WAL")
    return {
        "service": "testagram-postgres-runtime-audit",
        "ok": not errors,
        "metrics": metrics,
        "errors": errors,
        "warnings": warnings,
    }


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--compose-file", required=True)
    parser.add_argument("--env-file", required=True)
    parser.add_argument("--timeout", type=int, default=45)
    args = parser.parse_args()
    for path in (args.compose_file, args.env_file):
        if not Path(path).is_file():
            print(json.dumps({"ok": False, "errors": [f"required file does not exist: {path}"]}), file=sys.stderr)
            return 2
    try:
        report = evaluate(collect(args.compose_file, args.env_file, args.timeout))
    except (OSError, subprocess.SubprocessError, RuntimeError, ValueError, json.JSONDecodeError) as exc:
        print(json.dumps({"service": "testagram-postgres-runtime-audit", "ok": False, "errors": [str(exc)]}, indent=2), file=sys.stderr)
        return 2
    print(json.dumps(report, indent=2, sort_keys=True))
    return 0 if report["ok"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
