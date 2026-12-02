#!/usr/bin/env python3
"""Read-only, whole-database Testagram PostgreSQL schema and privilege inventory."""
from __future__ import annotations
import json, os, shutil, subprocess, sys

SQL = r"""
WITH rel AS (
 SELECT n.nspname AS schema_name,c.relname AS table_name,c.relowner AS owner_oid,
        pg_get_userbyid(c.relowner) AS owner_name,c.relacl,c.relrowsecurity,c.relforcerowsecurity
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE c.relkind IN ('r','p') AND n.nspname NOT IN ('pg_catalog','information_schema')
   AND n.nspname NOT LIKE 'pg_toast%'
), tables AS (
 SELECT jsonb_agg(jsonb_build_object(
   'schema',schema_name,'table',table_name,'owner',owner_name,
   'rls_enabled',relrowsecurity,'rls_forced',relforcerowsecurity,
   'acl',COALESCE((
     SELECT jsonb_agg(jsonb_build_object(
       'grantee',CASE WHEN a.grantee=0 THEN 'PUBLIC' ELSE pg_get_userbyid(a.grantee) END,
       'privilege',a.privilege_type,'grantable',a.is_grantable
     ) ORDER BY a.grantee,a.privilege_type)
     FROM aclexplode(COALESCE(relacl,acldefault('r',owner_oid))) a
   ),'[]'::jsonb)
 ) ORDER BY schema_name,table_name) AS value FROM rel
), constraints AS (
 SELECT jsonb_agg(jsonb_build_object(
   'schema',n.nspname,'table',t.relname,'name',c.conname,
   'type',CASE c.contype WHEN 'p' THEN 'primary_key' WHEN 'f' THEN 'foreign_key'
     WHEN 'u' THEN 'unique' WHEN 'c' THEN 'check' WHEN 'x' THEN 'exclusion' ELSE c.contype::text END,
   'validated',c.convalidated,'deferrable',c.condeferrable,'initially_deferred',c.condeferred,
   'definition',pg_get_constraintdef(c.oid,true)
 ) ORDER BY n.nspname,t.relname,c.conname) AS value
 FROM pg_constraint c JOIN pg_class t ON t.oid=c.conrelid
 JOIN pg_namespace n ON n.oid=t.relnamespace
 WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg_toast%'
), indexes AS (
 SELECT jsonb_agg(jsonb_build_object(
   'schema',n.nspname,'table',t.relname,'index',i.relname,
   'valid',x.indisvalid,'ready',x.indisready,'unique',x.indisunique,'primary',x.indisprimary,
   'definition',pg_get_indexdef(x.indexrelid)
 ) ORDER BY n.nspname,t.relname,i.relname) AS value
 FROM pg_index x JOIN pg_class i ON i.oid=x.indexrelid JOIN pg_class t ON t.oid=x.indrelid
 JOIN pg_namespace n ON n.oid=t.relnamespace
 WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg_toast%'
), policies AS (
 SELECT jsonb_agg(jsonb_build_object(
   'schema',schemaname,'table',tablename,'name',policyname,'permissive',permissive,
   'roles',roles,'command',cmd,'using',qual,'with_check',with_check
 ) ORDER BY schemaname,tablename,policyname) AS value FROM pg_policies
 WHERE schemaname NOT IN ('pg_catalog','information_schema') AND schemaname NOT LIKE 'pg_toast%'
), schemas AS (
 SELECT jsonb_agg(jsonb_build_object(
   'schema',n.nspname,'owner',pg_get_userbyid(n.nspowner),
   'acl',COALESCE((
     SELECT jsonb_agg(jsonb_build_object(
       'grantee',CASE WHEN a.grantee=0 THEN 'PUBLIC' ELSE pg_get_userbyid(a.grantee) END,
       'privilege',a.privilege_type,'grantable',a.is_grantable
     ) ORDER BY a.grantee,a.privilege_type)
     FROM aclexplode(COALESCE(n.nspacl,acldefault('n',n.nspowner))) a
   ),'[]'::jsonb)
 ) ORDER BY n.nspname) AS value
 FROM pg_namespace n
 WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg_toast%'
), sequences AS (
 SELECT jsonb_agg(jsonb_build_object(
   'schema',n.nspname,'sequence',c.relname,'owner',pg_get_userbyid(c.relowner),
   'acl',COALESCE((
     SELECT jsonb_agg(jsonb_build_object(
       'grantee',CASE WHEN a.grantee=0 THEN 'PUBLIC' ELSE pg_get_userbyid(a.grantee) END,
       'privilege',a.privilege_type,'grantable',a.is_grantable
     ) ORDER BY a.grantee,a.privilege_type)
     FROM aclexplode(COALESCE(c.relacl,acldefault('S',c.relowner))) a
   ),'[]'::jsonb)
 ) ORDER BY n.nspname,c.relname) AS value
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE c.relkind='S' AND n.nspname NOT IN ('pg_catalog','information_schema')
   AND n.nspname NOT LIKE 'pg_toast%'
), unvalidated AS (
 SELECT jsonb_agg(jsonb_build_object('schema',n.nspname,'table',t.relname,'constraint',c.conname,'type',c.contype)
 ORDER BY n.nspname,t.relname,c.conname) AS value
 FROM pg_constraint c JOIN pg_class t ON t.oid=c.conrelid JOIN pg_namespace n ON n.oid=t.relnamespace
 WHERE NOT c.convalidated AND n.nspname NOT IN ('pg_catalog','information_schema')
), badidx AS (
 SELECT jsonb_agg(jsonb_build_object('schema',n.nspname,'table',t.relname,'index',i.relname,'valid',x.indisvalid,'ready',x.indisready)
 ORDER BY n.nspname,t.relname,i.relname) AS value
 FROM pg_index x JOIN pg_class i ON i.oid=x.indexrelid JOIN pg_class t ON t.oid=x.indrelid
 JOIN pg_namespace n ON n.oid=t.relnamespace
 WHERE (NOT x.indisvalid OR NOT x.indisready) AND n.nspname NOT IN ('pg_catalog','information_schema')
), unsafe_fn AS (
 SELECT jsonb_agg(jsonb_build_object('schema',n.nspname,'function',p.proname,
 'identity',pg_get_function_identity_arguments(p.oid)) ORDER BY n.nspname,p.proname) AS value
 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
 WHERE p.prosecdef AND n.nspname NOT IN ('pg_catalog','information_schema')
 AND NOT EXISTS (SELECT 1 FROM unnest(COALESCE(p.proconfig,ARRAY[]::text[])) z WHERE z LIKE 'search_path=%')
), disabled AS (
 SELECT jsonb_agg(jsonb_build_object('schema',n.nspname,'table',t.relname,'trigger',g.tgname)
 ORDER BY n.nspname,t.relname,g.tgname) AS value
 FROM pg_trigger g JOIN pg_class t ON t.oid=g.tgrelid JOIN pg_namespace n ON n.oid=t.relnamespace
 WHERE NOT g.tgisinternal AND g.tgenabled='D'
), ledgers AS (
 SELECT jsonb_agg(jsonb_build_object('schema',table_schema,'table',table_name) ORDER BY table_schema,table_name) AS value
 FROM information_schema.tables
 WHERE table_type='BASE TABLE' AND (table_name ILIKE '%migration%' OR table_name ILIKE '%schema_version%')
), rls_review AS (
 SELECT jsonb_agg(jsonb_build_object('schema',schema_name,'table',table_name,'owner',owner_name)
 ORDER BY schema_name,table_name) AS value FROM rel WHERE NOT relrowsecurity
)
SELECT jsonb_build_object(
 'database',current_database(),'server_version',current_setting('server_version'),'role',current_user,
 'schemas',COALESCE((SELECT value FROM schemas),'[]'::jsonb),
 'tables',COALESCE((SELECT value FROM tables),'[]'::jsonb),
 'sequences',COALESCE((SELECT value FROM sequences),'[]'::jsonb),
 'constraints',COALESCE((SELECT value FROM constraints),'[]'::jsonb),
 'indexes',COALESCE((SELECT value FROM indexes),'[]'::jsonb),
 'policies',COALESCE((SELECT value FROM policies),'[]'::jsonb),
 'unvalidated_constraints',COALESCE((SELECT value FROM unvalidated),'[]'::jsonb),
 'invalid_indexes',COALESCE((SELECT value FROM badidx),'[]'::jsonb),
 'security_definer_without_fixed_search_path',COALESCE((SELECT value FROM unsafe_fn),'[]'::jsonb),
 'disabled_triggers',COALESCE((SELECT value FROM disabled),'[]'::jsonb),
 'migration_ledgers',COALESCE((SELECT value FROM ledgers),'[]'::jsonb),
 'tables_without_rls_review',COALESCE((SELECT value FROM rls_review),'[]'::jsonb)
)::text;
"""

def main():
    url=os.environ.get("DATABASE_URL","")
    if not url:
        print("DATABASE_URL required; use read-only credentials",file=sys.stderr)
        return 2
    if not shutil.which("psql"):
        print("psql required",file=sys.stderr)
        return 2
    try:
        proc=subprocess.run(
            ["psql",url,"-X","-qAt","-v","ON_ERROR_STOP=1","-c","BEGIN READ ONLY; "+SQL+" COMMIT;"],
            check=True,capture_output=True,text=True,timeout=90
        )
        rows=[line.strip() for line in proc.stdout.splitlines() if line.strip()]
        if len(rows)!=1:
            raise RuntimeError(f"expected one JSON row, got {len(rows)}")
        report=json.loads(rows[0])
    except (OSError,subprocess.SubprocessError,RuntimeError,ValueError) as exc:
        print(json.dumps({"ok":False,"error":str(exc)},indent=2),file=sys.stderr)
        return 2
    checks=("unvalidated_constraints","invalid_indexes","security_definer_without_fixed_search_path","disabled_triggers")
    report["checks"]={name:("FAIL" if report[name] else "PASS") for name in checks}
    report["rls_note"]="tables_without_rls_review is an inventory for owner-by-owner review, not an automatic blanket RLS failure; some internal tables require Backend-mediated access."
    report["ok"]=not any(report[name] for name in checks)
    print(json.dumps(report,indent=2,sort_keys=True))
    return 0 if report["ok"] else 1

if __name__=="__main__":
    raise SystemExit(main())
