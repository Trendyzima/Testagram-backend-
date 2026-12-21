import importlib.util
import io
import json
import os
import sys
import unittest
from contextlib import redirect_stdout
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]

def load_script(name, path):
    spec = importlib.util.spec_from_file_location(name, ROOT / path)
    module = importlib.util.module_from_spec(spec)
    assert spec.loader is not None
    spec.loader.exec_module(module)
    return module

HOST = load_script("instabox_host_preflight", "scripts/instabox-host-preflight.py")
POSTGRES = load_script("audit_postgres_runtime", "scripts/audit-postgres-runtime.py")
MACHINE = load_script("verify_instabox_machine_spec", "scripts/verify-instabox-machine-spec.py")


class HostPreflightTests(unittest.TestCase):
    def test_host_preflight_accepts_persistent_dedicated_vm(self):
        argv = ["instabox-host-preflight.py", "--docker-root", "/data/docker"]
        output = io.StringIO()
        with patch.object(sys, "argv", argv), patch.object(HOST.os, "cpu_count", return_value=8), \
             patch.object(HOST, "memory_total_mib", return_value=16384), \
             patch.object(HOST, "mounted_target", return_value="/data"), \
             patch.object(HOST.shutil, "disk_usage", return_value=HOST.shutil._ntuple_diskusage(200 * 1024**3, 100 * 1024**3, 100 * 1024**3)), \
             redirect_stdout(output):
            self.assertEqual(HOST.main(), 0)
        report = json.loads(output.getvalue())
        self.assertTrue(report["ok"])

    def test_host_preflight_rejects_nonpersistent_docker_root(self):
        argv = ["instabox-host-preflight.py", "--docker-root", "/var/lib/docker"]
        output = io.StringIO()
        with patch.object(sys, "argv", argv), patch.object(HOST.os, "cpu_count", return_value=4), \
             patch.object(HOST, "memory_total_mib", return_value=8192), \
             patch.object(HOST, "mounted_target", return_value="/data"), \
             patch.object(HOST.shutil, "disk_usage", return_value=HOST.shutil._ntuple_diskusage(200 * 1024**3, 100 * 1024**3, 100 * 1024**3)), \
             redirect_stdout(output):
            self.assertEqual(HOST.main(), 1)
        self.assertIn("/data/docker", output.getvalue())

    def test_host_preflight_accepts_8_gib_provider_with_reserved_guest_memory(self):
        argv = ["instabox-host-preflight.py", "--docker-root", "/data/docker"]
        output = io.StringIO()
        with patch.object(sys, "argv", argv), patch.object(HOST.os, "cpu_count", return_value=4), patch.object(HOST, "memory_total_mib", return_value=7964), patch.object(HOST, "mounted_target", return_value="/data"), patch.object(HOST.shutil, "disk_usage", return_value=HOST.shutil._ntuple_diskusage(200 * 1024**3, 100 * 1024**3, 100 * 1024**3)), redirect_stdout(output):
            self.assertEqual(HOST.main(), 0)
        report = json.loads(output.getvalue())
        self.assertTrue(report["ok"])
        self.assertEqual(report["checks"]["memory"]["minimum_mib"], 7680)
        self.assertEqual(report["checks"]["memory"]["actual_mib"], 7964)

    def test_host_preflight_rejects_guest_memory_below_7_5_gib(self):
        argv = ["instabox-host-preflight.py", "--docker-root", "/data/docker"]
        output = io.StringIO()
        with patch.object(sys, "argv", argv), patch.object(HOST.os, "cpu_count", return_value=4), patch.object(HOST, "memory_total_mib", return_value=7679), patch.object(HOST, "mounted_target", return_value="/data"), patch.object(HOST.shutil, "disk_usage", return_value=HOST.shutil._ntuple_diskusage(200 * 1024**3, 100 * 1024**3, 100 * 1024**3)), redirect_stdout(output):
            self.assertEqual(HOST.main(), 1)
        self.assertIn("at least 7680 MiB", output.getvalue())


class PostgresRuntimeAuditTests(unittest.TestCase):
    def test_collect_executes_one_read_only_json_query(self):
        completed = POSTGRES.subprocess.CompletedProcess(
            args=[], returncode=0, stdout='{"server_version_num":170012}\n', stderr=""
        )
        with patch.object(POSTGRES.subprocess, "run", return_value=completed) as run:
            result = POSTGRES.collect("compose.yml", "production.env")
        self.assertEqual(result["server_version_num"], 170012)
        command = run.call_args.args[0]
        self.assertIn("docker", command)
        self.assertIn("exec", command)
        self.assertIn("-v ON_ERROR_STOP=1", command[command.index("-ec") + 1])
        self.assertIn("pg_stat_activity", command[-1])

    def test_postgres_runtime_audit_accepts_supported_configuration(self):
        metrics = {
            "server_version_num": 170012, "max_connections": 100,
            "shared_buffers_bytes": 256 * 1024 * 1024,
            "work_mem_bytes": 4 * 1024 * 1024,
            "maintenance_work_mem_bytes": 64 * 1024 * 1024,
            "wal_level": "replica", "max_wal_size_bytes": 1024 * 1024 * 1024,
            "autovacuum": True, "track_io_timing": True,
            "database_size_bytes": 1024, "active_sessions": 1,
            "idle_in_transaction_sessions": 0, "oldest_idle_transaction_seconds": 0,
            "long_running_queries": 0, "deadlocks": 0, "temporary_bytes": 0,
            "dead_tuples": 0, "invalid_indexes": 0,
            "replication_slots": 0, "inactive_replication_slots": 0,
        }
        report = POSTGRES.evaluate(metrics)
        self.assertTrue(report["ok"])
        self.assertEqual(report["errors"], [])

    def test_postgres_runtime_audit_fails_closed_on_invalid_indexes_and_autovacuum(self):
        report = POSTGRES.evaluate({
            "server_version_num": 170000, "max_connections": 100,
            "shared_buffers_bytes": 256 * 1024 * 1024, "wal_level": "replica",
            "autovacuum": False, "invalid_indexes": 1,
            "oldest_idle_transaction_seconds": 0, "long_running_queries": 0,
            "inactive_replication_slots": 0,
        })
        self.assertFalse(report["ok"])
        self.assertEqual(len(report["errors"]), 2)

class ProviderMachineSpecTests(unittest.TestCase):
    def setUp(self):
        self.machine = {
            "name": "testagramdb", "state": "running", "runtime": {"ready": True},
            "spec": {"vcpus": 8, "memMiB": 16384, "persistentDiskGiB": 100},
            "autoSuspendAfterSeconds": 0,
        }

    def test_machine_meets_production_floor_and_recommendation(self):
        report, errors = MACHINE.validate(self.machine, "testagramdb", 4, 8192, 20)
        self.assertFalse(errors)
        self.assertTrue(report["ok"])
        self.assertTrue(report["checks"]["recommended_capacity"]["ok"])

    def test_native_idle_pause_is_accepted_with_wake_on_use_strategy(self):
        self.machine["autoSuspendAfterSeconds"] = 1800
        report, errors = MACHINE.validate(self.machine, "testagramdb", 4, 8192, 20)
        self.assertFalse(errors)
        self.assertTrue(report["ok"])
        self.assertEqual(report["wake_strategy"], "native_wake_on_use")
        self.assertTrue(report["checks"]["idle_suspend_policy"]["ok"])

    def test_always_on_policy_is_accepted(self):
        self.machine["autoSuspendAfterSeconds"] = 0
        report, errors = MACHINE.validate(self.machine, "testagramdb", 4, 8192, 20)
        self.assertFalse(errors)
        self.assertEqual(report["wake_strategy"], "always_on")

    def test_missing_or_malformed_provider_idle_policy_is_rejected(self):
        del self.machine["autoSuspendAfterSeconds"]
        report, errors = MACHINE.validate(self.machine, "testagramdb", 4, 8192, 20)
        self.assertTrue(errors)
        self.assertFalse(report["checks"]["idle_suspend_policy"]["ok"])
        self.machine["autoSuspendAfterSeconds"] = -1
        report, errors = MACHINE.validate(self.machine, "testagramdb", 4, 8192, 20)
        self.assertTrue(errors)
        self.assertFalse(report["checks"]["idle_suspend_policy"]["ok"])

    def test_machine_with_wrong_name_or_small_spec_is_rejected(self):
        self.machine["name"] = "shared-dev"
        self.machine["spec"]["vcpus"] = 2
        report, errors = MACHINE.validate(self.machine, "testagramdb", 4, 8192, 20)
        self.assertGreaterEqual(len(errors), 2)
        self.assertFalse(report["ok"])


class DockerDataRootMigrationTests(unittest.TestCase):
    def test_migration_is_guarded_and_retains_rollback_copy(self):
        script = (ROOT / "deploy/self-hosted/configure-instabox-docker-data-root.sh").read_text()
        self.assertIn("MOVE-TESTAGRAM-DOCKER-DATA-TO-PERSISTENT-DISK", script)
        self.assertIn("mountpoint -q /data", script)
        self.assertIn("cp -a", script)
        self.assertIn("docker ps -aq", script)
        self.assertIn("systemctl stop containerd.service", script)
        self.assertIn("docker volume ls -q", script)
        self.assertIn("Original Docker root retained", script)
        self.assertIn("/data/docker", script)
        self.assertNotIn("docker system prune", script)
        self.assertNotIn("rm -rf \"$source_root\"", script)


if __name__ == "__main__":
    unittest.main()
