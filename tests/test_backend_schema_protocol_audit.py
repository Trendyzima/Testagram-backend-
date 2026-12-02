from pathlib import Path
import unittest
S=(Path(__file__).resolve().parents[1]/"scripts/audit-backend-schema-protocol.py").read_text()
class Audit(unittest.TestCase):
 def test_read_only(self): self.assertIn("BEGIN READ ONLY",S)
 def test_catalog_coverage(self):
  for x in ("relrowsecurity","relforcerowsecurity","aclexplode","pg_constraint","convalidated","pg_index","indisvalid","prosecdef","search_path","tgenabled","migration_ledgers","owner_name","private_key","tables_without_rls_review","pg_policies","pg_get_indexdef","pg_get_constraintdef","sequences"): self.assertIn(x,S)
 def test_rls_not_blindly_enabled(self): self.assertIn("not an automatic blanket RLS failure",S)
 def test_inventory_includes_policy_and_acl_detail(self):
  self.assertIn("'policies'",S)
  self.assertIn("'acl'",S)
  self.assertIn("'with_check'",S)
 def test_read_only_catalog_only(self):
  self.assertIn("BEGIN READ ONLY",S)
  self.assertNotIn("ALTER TABLE",S)
  self.assertNotIn("UPDATE ",S)
if __name__=="__main__": unittest.main()
