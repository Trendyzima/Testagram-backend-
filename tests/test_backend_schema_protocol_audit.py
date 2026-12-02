from pathlib import Path
import unittest
S=(Path(__file__).resolve().parents[1]/"scripts/audit-backend-schema-protocol.py").read_text()
class Audit(unittest.TestCase):
 def test_read_only(self): self.assertIn("BEGIN READ ONLY",S)
 def test_catalog_coverage(self):
  for x in ("relrowsecurity","relforcerowsecurity","aclexplode","pg_constraint","convalidated","pg_index","indisvalid","prosecdef","search_path","tgenabled","migration_ledgers"): self.assertIn(x,S)
 def test_rls_not_blindly_enabled(self): self.assertIn("do not enable RLS",S)
if __name__=="__main__": unittest.main()
