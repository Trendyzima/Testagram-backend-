#!/usr/bin/env python3
"""Read-only Testagram PostgreSQL schema, integrity and privilege inventory."""
from __future__ import annotations
import json, os, shutil, subprocess, sys
SQL = r"""
WITH rel AS (
 SELECT n.nspname s,c.relname t,c.relrowsecurity rls,c.relforcerowsecurity force,
 c.relowner owner,c.relacl acl FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE c.relkind IN ('r','p') AND n.nspname NOT IN ('pg_catalog','information_schema')
 AND n.nspname NOT LIKE 'pg_toast%'
), tables AS (
 SELECT jsonb_agg(jsonb_build_object('schema',s,'table',t,'rls_enabled',rls,
 'rls_forced',force,'public_privileges',COALESCE((SELECT jsonb_agg(DISTINCT a.privilege_type)
 FROM aclexplode(COALESCE(acl,acldefault('r',owner))) a WHERE a.grantee=0),'[]'::jsonb))
 ORDER BY s,t) v FROM rel
), unvalidated AS (
 SELECT jsonb_agg(jsonb_build_object('schema',n.nspname,'table',c.relname,
 'constraint',x.conname,'type',x.contype) ORDER BY n.nspname,c.relname,x.conname) v
 FROM pg_constraint x JOIN pg_class c ON c.oid=x.conrelid
 JOIN pg_namespace n ON n.oid=c.relnamespace WHERE NOT x.convalidated
), badidx AS (
 SELECT jsonb_agg(jsonb_build_object('schema',n.nspname,'table',t.relname,'index',i.relname,
 'valid',x.indisvalid,'ready',x.indisready) ORDER BY n.nspname,t.relname,i.relname) v
 FROM pg_index x JOIN pg_class i ON i.oid=x.indexrelid JOIN pg_class t ON t.oid=x.indrelid
 JOIN pg_namespace n ON n.oid=t.relnamespace WHERE NOT x.indisvalid OR NOT x.indisready
), unsafe_fn AS (
 SELECT jsonb_agg(jsonb_build_object('schema',n.nspname,'function',p.proname,
 'identity',pg_get_function_identity_arguments(p.oid)) ORDER BY n.nspname,p.proname) v
 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
 WHERE p.prosecdef AND n.nspname NOT IN ('pg_catalog','information_schema')
 AND NOT EXISTS (SELECT 1 FROM unnest(COALESCE(p.proconfig,ARRAY[]::text[])) z WHERE z LIKE 'search_path=%')
), disabled AS (
 SELECT jsonb_agg(jsonb_build_object('schema',n.nspname,'table',c.relname,'trigger',g.tgname)
 ORDER BY n.nspname,c.relname,g.tgname) v
 FROM pg_trigger g JOIN pg_class c ON c.oid=g.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE NOT g.tgisinternal AND g.tgenabled='D'
), ledgers AS (
 SELECT jsonb_agg(jsonb_build_object('schema',table_schema,'table',table_name)) v
 FROM information_schema.tables WHERE table_name ILIKE '%migration%' OR table_name ILIKE '%schema_version%'
)
SELECT jsonb_build_object('database',current_database(),'server_version',current_setting('server_version'),
'role',current_user,'tables',COALESCE((SELECT v FROM tables),'[]'::jsonb),
'unvalidated_constraints',COALESCE((SELECT v FROM unvalidated),'[]'::jsonb),
'invalid_indexes',COALESCE((SELECT v FROM badidx),'[]'::jsonb),
'security_definer_without_fixed_search_path',COALESCE((SELECT v FROM unsafe_fn),'[]'::jsonb),
'disabled_triggers',COALESCE((SELECT v FROM disabled),'[]'::jsonb),
'migration_ledgers',COALESCE((SELECT v FROM ledgers),'[]'::jsonb))::text;
"""
def main():
 url=os.environ.get("DATABASE_URL","")
 if not url: print("DATABASE_URL required; use read-only credentials",file=sys.stderr); return 2
 if not shutil.which("psql"): print("psql required",file=sys.stderr); return 2
 try:
  p=subprocess.run(["psql",url,"-X","-qAt","-v","ON_ERROR_STOP=1","-c","BEGIN READ ONLY; "+SQL+" COMMIT;"],check=True,capture_output=True,text=True,timeout=90)
  rows=[x.strip() for x in p.stdout.splitlines() if x.strip()]
  if len(rows)!=1: raise RuntimeError(f"expected one JSON row, got {len(rows)}")
  report=json.loads(rows[0])
 except (OSError,subprocess.SubprocessError,RuntimeError,ValueError) as e:
  print(json.dumps({"ok":False,"error":str(e)},indent=2),file=sys.stderr); return 2
 keys=("unvalidated_constraints","invalid_indexes","security_definer_without_fixed_search_path","disabled_triggers")
 report["checks"]={k:("FAIL" if report[k] else "PASS") for k in keys}
 report["rls_note"]="Inventory only: Backend-mediated authorization is intentional; do not enable RLS without verified identity propagation and policy tests."
 report["ok"]=not any(report[k] for k in keys)
 print(json.dumps(report,indent=2,sort_keys=True)); return 0 if report["ok"] else 1
if __name__=="__main__": raise SystemExit(main())
