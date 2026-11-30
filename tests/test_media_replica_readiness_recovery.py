#!/usr/bin/env python3
"""Regression tests for media replica degradation and stale-placement recovery."""
from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parents[1]
MIGRATION = (ROOT / "migrations/20261130_media_replica_readiness_recovery.sql").read_text()
WORKER = (ROOT / "cmd/api/media_replication.go").read_text()
COMPOSE = (ROOT / "deploy/self-hosted/docker-compose.yml").read_text()
APPLY = (ROOT / "deploy/self-hosted/apply-media-replication-migrations.sh").read_text()
RUNBOOK = (ROOT / "docs/storage/media-replication-runbook.md").read_text()


class MediaReplicaReadinessRecoveryTests(unittest.TestCase):
    def test_replica_degradation_demotes_ready_virtual_media(self):
        self.assertIn("AFTER UPDATE OF state ON testagram_media.storage_replicas", MIGRATION)
        self.assertIn("SET status='replication_pending', updated_at=now()", MIGRATION)
        self.assertIn("storage_provider IS DISTINCT FROM 'data-centre'", MIGRATION)

    def test_reconciliation_demotes_missing_mismatched_and_stale_placements(self):
        reconcile = WORKER[WORKER.index("func enqueueMediaReplicaReconciliation"):WORKER.index("func retryMediaReplicationJob")]
        self.assertIn("SET status='replication_pending'", reconcile)
        self.assertIn("r.verified_at < now() - interval '24 hours'", reconcile)
        self.assertIn("r.object_size_bytes IS DISTINCT FROM a.size_bytes", reconcile)
        self.assertIn("r.checksum_sha256 IS DISTINCT FROM lower(a.checksum_sha256)", reconcile)

    def test_existing_volume_migration_is_mounted_and_applied(self):
        self.assertIn("20261130_media_replica_readiness_recovery.sql:/docker-entrypoint-initdb.d/067_media_replica_readiness_recovery.sql", COMPOSE)
        self.assertIn("/docker-entrypoint-initdb.d/067_media_replica_readiness_recovery.sql", APPLY)
        self.assertIn("media_replica_degradation_demotes_asset", APPLY)

    def test_runbook_describes_fail_closed_readiness(self):
        self.assertIn("A replica degradation trigger demotes already-ready assets", RUNBOOK)
        self.assertIn("older-than-24-hour copies", RUNBOOK)
        self.assertNotIn("Add the media delivery readiness gate", RUNBOOK)


if __name__ == "__main__":
    unittest.main()
