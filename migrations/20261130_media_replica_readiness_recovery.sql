-- A ready virtual-media asset must be demoted when any required replica loses
-- verified status. The 15-minute reconciler also demotes stale/missing placements.
BEGIN;

CREATE OR REPLACE FUNCTION testagram_media.demote_asset_on_replica_degradation()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, testagram_media
AS $$
BEGIN
  IF NEW.state <> 'verified'
     AND OLD.state IS DISTINCT FROM NEW.state THEN
    UPDATE testagram_media.assets
       SET status='replication_pending', updated_at=now()
     WHERE object_key=NEW.object_key
       AND status='ready'
       AND storage_namespace IN ('media-private','media-public')
       AND storage_provider IS DISTINCT FROM 'data-centre';
  END IF;
  RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS media_replica_degradation_demotes_asset
  ON testagram_media.storage_replicas;
CREATE TRIGGER media_replica_degradation_demotes_asset
AFTER UPDATE OF state ON testagram_media.storage_replicas
FOR EACH ROW
WHEN (NEW.state <> 'verified' AND OLD.state IS DISTINCT FROM NEW.state)
EXECUTE FUNCTION testagram_media.demote_asset_on_replica_degradation();

REVOKE ALL ON FUNCTION testagram_media.demote_asset_on_replica_degradation() FROM PUBLIC;

COMMENT ON FUNCTION testagram_media.demote_asset_on_replica_degradation() IS
  'Demotes a published virtual-media asset when any required replica becomes degraded/deleting/deleted; the asset remains non-publishable until all three providers are freshly verified again.';

COMMIT;
