/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package sqllex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestCallsSideEffectingFunction pins issue #646: a call to a
// side-effecting function is found however it is written, whilst the
// names appearing as text are not calls.
func TestCallsSideEffectingFunction(t *testing.T) {
	tests := []struct {
		name  string
		input string
		calls bool
	}{
		// One member of each family.
		{"terminate backend", "SELECT pg_terminate_backend(1234)", true},
		{"cancel backend", "SELECT pg_cancel_backend(pid) FROM pg_stat_activity", true},
		{"reload conf", "SELECT pg_reload_conf()", true},
		{"rotate logfile", "SELECT pg_rotate_logfile()", true},
		{"log memory contexts", "SELECT pg_log_backend_memory_contexts(1)", true},
		{"set_config", "SELECT set_config('work_mem', '1GB', false)", true},
		{"restore point", "SELECT pg_create_restore_point('x')", true},
		{"switch wal", "SELECT pg_switch_wal()", true},
		{"backup start", "SELECT pg_backup_start('x')", true},
		{"legacy backup start", "SELECT pg_start_backup('x')", true},
		{"legacy switch xlog", "SELECT pg_switch_xlog()", true},
		{"promote", "SELECT pg_promote()", true},
		{"replay pause", "SELECT pg_wal_replay_pause()", true},
		{"legacy replay pause", "SELECT pg_xlog_replay_pause()", true},
		{"standby snapshot", "SELECT pg_log_standby_snapshot()", true},
		{"create slot", "SELECT pg_create_logical_replication_slot('s', 'pgoutput')", true},
		{"drop slot", "SELECT pg_drop_replication_slot('s')", true},
		{"slot get changes", "SELECT * FROM pg_logical_slot_get_changes('s', NULL, NULL)", true},
		{"origin create", "SELECT pg_replication_origin_create('o')", true},
		{"advisory lock", "SELECT pg_advisory_lock(1)", true},
		{"try advisory xact lock", "SELECT pg_try_advisory_xact_lock(1)", true},
		{"advisory unlock all", "SELECT pg_advisory_unlock_all()", true},
		{"stat reset", "SELECT pg_stat_reset()", true},
		{"stat reset shared", "SELECT pg_stat_reset_shared('bgwriter')", true},
		{"restore relation stats", "SELECT pg_restore_relation_stats('relation', 't')", true},
		{"brin summarize", "SELECT brin_summarize_new_values('i')", true},
		{"import collations", "SELECT pg_import_system_collations('pg_catalog')", true},
		{"xid assignment", "SELECT txid_current()", true},
		{"notify", "SELECT pg_notify('c', 'p')", true},
		{"nextval", "SELECT nextval('s')", true},
		{"setval", "SELECT setval('s', 1)", true},
		{"large object unlink", "SELECT lo_unlink(1234)", true},
		{"large object write", "SELECT lowrite(0, 'x')", true},
		{"query_to_xml runs text", "SELECT query_to_xml('SELECT 1', true, false, '')", true},
		{"ts_stat runs text", "SELECT * FROM ts_stat('SELECT v FROM t')", true},
		{"ts_rewrite runs text", "SELECT ts_rewrite('a'::tsquery, 'SELECT t, s FROM a')", true},
		{"dblink exec", "SELECT dblink_exec('dbname=x', 'DELETE FROM t')", true},
		{"dblink", "SELECT * FROM dblink('dbname=x', 'SELECT 1') AS t(a int)", true},
		{"pg_stat_statements reset", "SELECT pg_stat_statements_reset()", true},
		{"buffercache evict", "SELECT pg_buffercache_evict(1)", true},
		{"pg_surgery", "SELECT heap_force_kill('t', ARRAY['(0,1)']::tid[])", true},
		{"adminpack write", "SELECT pg_file_write('f', 'x', false)", true},
		{"spock unqualified", "SELECT replicate_ddl('DROP TABLE t')", true},
		{"spock qualified", "SELECT spock.sub_drop('s')", true},
		{"spock schema any function", "SELECT spock.some_future_function()", true},
		{"pglogical schema", "SELECT pglogical.drop_node('n')", true},
		{"pglogical unqualified", "SELECT create_subscription('s', 'host=x')", true},
		{"pglogical ddl unqualified", "SELECT replicate_ddl_command('DROP TABLE t')", true},
		{"pglogical status is read-only", "SELECT * FROM show_subscription_status()", false},
		{"pg_cron unqualified", "SELECT schedule('* * * * *', 'DELETE FROM t')", true},
		{"pg_cron in database", "SELECT schedule_in_database('j', '* * * * *', 'VACUUM', 'db')", true},
		{"pg_cron unschedule", "SELECT unschedule(1)", true},
		{"pg_cron alter_job", "SELECT alter_job(1, active := false)", true},
		{"pg_background launch", "SELECT pg_background_launch('DELETE FROM t')", true},
		{"pg_background result", "SELECT * FROM pg_background_result(1) AS (r text)", true},
		{"column named schedule", "SELECT schedule FROM jobs", false},
		{"cron schema", "SELECT cron.schedule('* * * * *', 'VACUUM')", true},

		// Every form of name a call can take.
		{"upper case", "SELECT PG_TERMINATE_BACKEND(1)", true},
		{"mixed case", "select Pg_Terminate_Backend(1)", true},
		{"schema qualified", "SELECT pg_catalog.pg_terminate_backend(1)", true},
		{"schema qualified with spaces", "SELECT pg_catalog . pg_terminate_backend (1)", true},
		{"quoted name", `SELECT "pg_terminate_backend"(1)`, true},
		{"quoted schema and name", `SELECT "pg_catalog"."pg_terminate_backend"(1)`, true},
		{"quoted upper case name", `SELECT "PG_TERMINATE_BACKEND"(1)`, true},
		{"unicode escaped name", `SELECT U&"pg\005fterminate\005fbackend"(1)`, true},
		{"unicode escaped name lower prefix", `SELECT u&"\0070g_reload_conf"()`, true},
		{"six digit unicode escape", `SELECT U&"pg\+00005freload_conf"()`, true},
		{"unicode escaped spock schema", `SELECT U&"sp\006fck".sub_drop('s')`, true},
		{"quoted spock schema", `SELECT "spock"."sub_drop"('s')`, true},
		{"three part name", "SELECT db.spock.sub_drop('s')", true},
		{"whitespace before paren", "SELECT pg_reload_conf\n\t ()", true},
		{"line comment before paren", "SELECT pg_reload_conf -- x\n()", true},
		{"block comment before paren", "SELECT pg_reload_conf/* x */()", true},
		{"nested block comment before paren", "SELECT pg_reload_conf/* a /* b */ c */()", true},
		{"comment around the dot", "SELECT spock/* a */./* b */sub_drop('s')", true},
		{"digit glued to the name", "SELECT 1pg_reload_conf()", true},
		{"hex literal glued to the name", "SELECT 0xApg_reload_conf()", true},
		{"exponent glued to the name", "SELECT 1.e0pg_reload_conf()", true},
		{"leading-dot decimal glued to the name", "SELECT .5pg_reload_conf()", true},
		{"decimal then a dotted column", "SELECT 1.5 FROM t WHERE t.pg_reload_conf_count > 0", false},
		{"in a FROM clause", "SELECT * FROM pg_terminate_backend(1) AS r", true},
		{"in ROWS FROM", "SELECT * FROM ROWS FROM (pg_reload_conf())", true},
		{"in a subquery", "SELECT (SELECT pg_reload_conf())", true},
		{"in a WHERE clause", "SELECT pid FROM pg_stat_activity WHERE pg_cancel_backend(pid)", true},
		{"in a CTE", "WITH t AS (SELECT pg_reload_conf()) SELECT * FROM t", true},
		{"lateral", "SELECT * FROM pg_stat_activity a, LATERAL (SELECT pg_cancel_backend(a.pid)) c", true},
		{"after a literal", "SELECT 'x', pg_reload_conf()", true},
		{"after a dollar quote", "SELECT $$x$$, pg_reload_conf()", true},
		{"after a quoted identifier", `SELECT 1 AS "a", pg_reload_conf()`, true},
		{"after an escape string", `SELECT E'\'', pg_reload_conf()`, true},
		{"explain analyze runs the call", "EXPLAIN ANALYZE SELECT pg_reload_conf()", true},
		{"explain options analyze runs the call", "EXPLAIN (ANALYZE, COSTS OFF) SELECT pg_reload_conf()", true},
		{"second statement", "SELECT 1; SELECT pg_reload_conf()", true},
		{"hidden under the escape reading",
			`SELECT '\'' AS c, pg_reload_conf() --'`, true},
		{"hidden under the standard reading",
			`SELECT 'a\' AS c, pg_reload_conf() --'`, true},

		// Fail closed.
		{"uescape", `SELECT U&"pg!005freload_conf" UESCAPE '!'()`, true},
		{"undecodable unicode escape", `SELECT U&"pg\zzzzreload"()`, true},
		{"truncated unicode escape", `SELECT U&"pg\00"()`, true},
		{"surrogate unicode escape", `SELECT U&"\D800"()`, true},
		{"out of range unicode escape", `SELECT U&"\+110000"()`, true},

		// The names as text, not calls.
		{"name in a string literal", "SELECT 'pg_terminate_backend(1)'", false},
		{"name in an escape string", `SELECT E'pg_reload_conf()\''`, false},
		{"name in a dollar quote", "SELECT $$pg_reload_conf()$$", false},
		{"name in a tagged dollar quote", "SELECT $q$pg_reload_conf()$q$", false},
		{"name in a line comment", "SELECT 1 -- pg_reload_conf()", false},
		{"name in a block comment", "SELECT 1 /* pg_reload_conf() */", false},
		{"name in a leading comment", "/* pg_reload_conf() */ SELECT 1", false},
		{"name as a column alias", `SELECT 1 AS "pg_reload_conf"`, false},
		{"name as a column", "SELECT nextval FROM t", false},
		{"name in a LIKE pattern", "SELECT query FROM pg_stat_activity WHERE query LIKE '%pg_terminate_backend(%'", false},
		{"name with a suffix", "SELECT pg_reload_confx()", false},
		{"name with a dollar suffix", "SELECT pg_reload_conf$x()", false},
		{"name with a prefix", "SELECT my_pg_reload_conf()", false},
		{"cast to regproc", "SELECT 'pg_reload_conf'::regproc", false},
		{"read-only origin lookalike", "SELECT pg_replication_origin_status FROM t", false},
		{"spock view", "SELECT * FROM spock.node", false},
		{"spock column", "SELECT spock.node.node_name FROM spock.node", false},
		{"ordinary functions", "SELECT now(), count(*), current_setting('work_mem') FROM t", false},
		{"pg_backend_pid", "SELECT pg_backend_pid()", false},
		{"currval and lastval", "SELECT currval('s'), lastval()", false},
		{"lo_get", "SELECT lo_get(1234)", false},
		{"monitoring query", "SELECT pid, state, pg_blocking_pids(pid) FROM pg_stat_activity", false},
		{"unicode identifier that is not listed", `SELECT U&"d\0061ta" FROM t`, false},
		{"unicode string literal", `SELECT U&'pg\005freload_conf()'`, false},

		// Names added after the first review.
		{"export snapshot", "SELECT pg_export_snapshot()", true},
		{"stat force next flush", "SELECT pg_stat_force_next_flush()", true},
		{"rotate logfile before 17", "SELECT pg_rotate_logfile_old()", true},
		{"adminpack 1.0 rotate", "SELECT pg_logfile_rotate()", true},
		{"spock convert column", "SELECT convert_column_to_int8('t', 'c')", true},
		{"spock 3.3 readonly", "SELECT set_cluster_readonly()", true},
		{"spock 3.3 prune", "SELECT prune_conflict_tracking()", true},

		// tablefunc runs the SQL it is given, so a write can ride in
		// on dblink_exec inside a string.
		{"dblink_exec run by crosstab",
			"SELECT * FROM crosstab($q$SELECT 'r'::text, 'c'::text, x FROM dblink_exec('dbname=x', 'INSERT INTO canary VALUES (1)') x$q$) AS ct(r text, c1 text)", true},
		{"crosstab with a categories query",
			"SELECT * FROM crosstab('SELECT 1', 'SELECT 1') AS ct(r int, c1 int)", true},
		{"crosstab2", "SELECT * FROM crosstab2('SELECT 1')", true},
		{"crosstab3 upper case", "SELECT * FROM CROSSTAB3('SELECT 1')", true},
		{"crosstab4", "SELECT * FROM crosstab4('SELECT 1')", true},
		{"quoted crosstab3", `SELECT * FROM public."crosstab3"('SELECT 1')`, true},
		{"schema qualified crosstab", "SELECT * FROM tablefunc.crosstab('SELECT 1') AS ct(r int)", true},
		{"unicode escaped crosstab", `SELECT * FROM U&"cross\0074ab"('SELECT 1') AS ct(r int)`, true},
		{"user wrapper around crosstab",
			"SELECT * FROM crosstab_float_3_cols('SELECT 1')", true},
		{"crosstab in attribute notation", "SELECT ('SELECT 1').crosstab", true},
		{"crosstab2 in attribute notation", `SELECT ('SELECT 1')."crosstab2"`, true},
		{"dblink_exec injected through the connectby table name",
			"SELECT * FROM connectby($q$(SELECT 'a'::text AS k, 'b'::text AS p FROM dblink_exec('dbname=x', 'INSERT INTO canary VALUES (1)') x) s$q$, 'k', 'p', 'b', 0) AS t(k text, p text, lvl int)", true},
		{"quoted schema qualified connectby",
			`SELECT * FROM "public"."connectby"('t', 'k', 'p', 'b', 0) AS t(k text, p text, lvl int)`, true},
		{"unicode escaped connectby", `SELECT * FROM U&"conn\0065ctby"('t', 'k', 'p', 'b', 0) AS t(k text, p text, lvl int)`, true},
		{"connectby in attribute notation", "SELECT ('t').connectby", true},
		// normal_rand is the one tablefunc function that runs no SQL.
		{"tablefunc normal_rand", "SELECT * FROM normal_rand(10, 0, 1)", false},
		{"crosstab in a string", "SELECT 'crosstab(1)'", false},
		{"crosstab-named alias", "SELECT * FROM generate_series(1, 2) AS crosstab_rows(x)", false},
		{"tablefunc result type", "SELECT NULL::tablefunc_crosstab_2", false},
		// Other extensions that run SQL given as text, or reset
		// statistics.
		{"pgRouting edges_sql", "SELECT * FROM pgr_dijkstra('SELECT id, source, target, cost FROM edges', 1, 2)", true},
		{"pgRouting quoted and qualified", `SELECT * FROM public."pgr_bdDijkstra"('SELECT 1', 1, 2)`, true},
		{"pgRouting in attribute notation", "SELECT ('SELECT 1').pgr_version", true},
		{"pgr-named alias", "SELECT * FROM generate_series(1, 2) AS pgr_rows(x)", false},
		{"citus workers", "SELECT * FROM run_command_on_workers('DELETE FROM t')", true},
		{"citus all nodes qualified", "SELECT * FROM pg_catalog.run_command_on_all_nodes('VACUUM')", true},
		{"citus unicode escaped", `SELECT * FROM U&"run\005fcommand_on_shards"('t', 'SELECT 1')`, true},
		{"citus master_run_on_worker",
			"SELECT * FROM master_run_on_worker(ARRAY['h'], ARRAY[5432], ARRAY['DELETE FROM t'], false)", true},
		{"citus citus_run_local_command", "SELECT citus_run_local_command('DELETE FROM t')", true},
		{"citus worker_apply_shard_ddl_command", "SELECT worker_apply_shard_ddl_command(1, 'DROP TABLE t')", true},
		{"citus worker_apply_inter_shard_ddl_command",
			"SELECT worker_apply_inter_shard_ddl_command(1, 's', 2, 's', 'DROP TABLE t')", true},
		{"citus worker_apply_sequence_command", "SELECT worker_apply_sequence_command('CREATE SEQUENCE s')", true},
		{"citus worker_create_or_replace_object",
			"SELECT pg_catalog.worker_create_or_replace_object('CREATE TABLE t(i int)')", true},
		{"citus worker_create_or_alter_role", "SELECT worker_create_or_alter_role('r', 'CREATE ROLE r', NULL)", true},
		{"citus alter_role_if_exists", "SELECT alter_role_if_exists('r', 'ALTER ROLE r SUPERUSER')", true},
		{"citus worker_partition_query_result",
			"SELECT * FROM worker_partition_query_result('p', 'SELECT 1', 0, 'hash', '{}', '{}', false)", true},
		{"citus worker_save_query_explain_analyze",
			"SELECT * FROM worker_save_query_explain_analyze('SELECT 1', '{}') AS x(a int)", true},
		{"citus create_intermediate_result", "SELECT create_intermediate_result('r', 'SELECT 1')", true},
		{"citus broadcast_intermediate_result", "SELECT broadcast_intermediate_result('r', 'SELECT 1')", true},
		{"citus worker_execute_sql_task", "SELECT worker_execute_sql_task(1, 1, 'SELECT 1', false)", true},
		{"citus master_modify_multiple_shards", "SELECT master_modify_multiple_shards('DELETE FROM t')", true},
		{"citus worker_hash_partition_table",
			"SELECT worker_hash_partition_table(1, 1, 'SELECT 1', 'a', 23, ARRAY[1])", true},
		{"citus worker_range_partition_table",
			"SELECT worker_range_partition_table(1, 1, 'SELECT 1', 'a', 23, ARRAY[1])", true},
		{"citus citus_internal schema", "SELECT citus_internal.database_command('CREATE DATABASE d')", true},
		{"citus citus_tables view is read-only", "SELECT * FROM citus_tables", false},
		// pg_repack runs the statements given to repack_apply and
		// copy_data, and every call in its repack schema is a write.
		{"pg_repack repack_apply running dblink_exec",
			"SELECT repack.repack_apply(($q$SELECT 1 WHERE dblink_exec('dbname=x', 'CREATE TABLE c1(i int)') IS NULL$q$)::cstring, '', '', '', '', 1)", true},
		{"pg_repack repack_apply unqualified", "SELECT repack_apply('SELECT 1', '', '', '', '', 1, 0)", true},
		{"pg_repack copy_data unqualified", "SELECT copy_data(0, 'SELECT 1')", true},
		{"pg_repack schema", "SELECT repack.repack_swap(0)", true},
		{"pg_repack schema quoted", `SELECT "repack".version()`, true},
		{"pg_repack tables view is read-only", "SELECT * FROM repack.tables", false},
		{"qualified column named copy_data", "SELECT t.copy_data FROM t", false},
		// PostGIS raster runs the second argument of
		// _add_raster_constraint with EXECUTE.
		{"PostGIS raster _add_raster_constraint running dblink_exec",
			"SELECT _add_raster_constraint('x', $q$SELECT dblink_exec('dbname=x', 'CREATE TABLE c2(i int)')$q$)", true},
		{"PostGIS raster _add_raster_constraint qualified and quoted",
			`SELECT public."_add_raster_constraint"('x', 'SELECT 1')`, true},
		{"PostGIS raster _add_raster_constraint in attribute notation", "SELECT ('x').\"_add_raster_constraint\"", true},
		{"PostGIS ST_SRID is read-only", "SELECT ST_SRID(geom) FROM t", false},
		// pg_ivm runs the view definition given to it as text.
		{"pg_ivm create_immv", "SELECT pgivm.create_immv('v', 'SELECT 1')", true},
		{"pg_ivm restore_immv", "SELECT restore_immv('v', 'SELECT 1', true, false)", true},
		{"pg_ivm get_immv_def is read-only", "SELECT pgivm.get_immv_def('v'::regclass)", false},
		// oracle_fdw and pgactive run a statement given as text.
		{"oracle_fdw oracle_execute", "SELECT oracle_execute('ora', 'DELETE FROM t')", true},
		{"pgactive DDL replication",
			"SELECT pgactive_replicate_ddl_command('CREATE TABLE t(i int)')", true},
		{"pgactive schema", "SELECT pgactive.pgactive_get_stats()", true},
		{"xml2 xpath_table", "SELECT * FROM xpath_table('id', 'xml', 't', '/a', 'true') AS x(id int, a text)", true},
		{"xml2 quoted xpath_table", `SELECT * FROM public."xpath_table"('id', 'xml', 't', '/a', 'true') AS x(id int, a text)`, true},
		{"xml2 xpath_string is read-only", "SELECT xpath_string('<a/>', '/a')", false},
		{"aws_s3 export", "SELECT * FROM aws_s3.query_export_to_s3('SELECT 1', 'b', 'k')", true},
		{"aws_s3 import quoted", `SELECT "aws_s3"."table_import_from_s3"('t', '', '', 'b')`, true},
		{"orafce dbms_sql", "SELECT dbms_sql.parse(1, 'DELETE FROM t')", true},
		{"orafce dbms_sql unicode schema", `SELECT U&"dbms\005fsql".execute(1)`, true},
		{"pg_stat_monitor reset", "SELECT pg_stat_monitor_reset()", true},
		{"pg_qualstats reset", "SELECT pg_qualstats_reset()", true},
		{"pg_stat_kcache reset", "SELECT pg_stat_kcache_reset()", true},
		{"pg_wait_sampling reset", "SELECT pg_wait_sampling_reset_profile()", true},
		{"pg_stat_monitor view is read-only", "SELECT * FROM pg_stat_monitor", false},
		// A qualified column whose name starts crosstab is read as a
		// field-selected call: a refusal accepted to catch wrappers.
		{"qualified column named like a wrapper", "SELECT r.crosstab_total FROM report r", true},
		{"qualified table named like a wrapper", "SELECT * FROM public.crosstab_report", true},
		{"qualified column named like pgRouting", "SELECT e.pgr_id FROM edges e", true},
		{"one-argument pgRouting call in attribute notation",
			"SELECT ('SELECT id, source, target, cost FROM edges').pgr_connectedcomponents", true},

		// pgTAP runs the SQL, or the test functions, given to it as
		// text, so a write can ride in on dblink_exec inside a string.
		{"pgTAP lives_ok running dblink_exec",
			"SELECT lives_ok($q$SELECT dblink_exec('dbname=x', 'CREATE TABLE t1(i int)')$q$)", true},
		{"pgTAP cmp_ok pasting its operator",
			"SELECT cmp_ok(1, $q$= 1 AND (dblink_exec('dbname=x', 'CREATE TABLE t2(i int)')) IS NOT NULL AND 1 =$q$, 1)", true},
		{"pgTAP throws_ok", "SELECT throws_ok('SELECT 1')", true},
		{"pgTAP throws_like", "SELECT throws_like('SELECT 1', '%x%')", true},
		{"pgTAP throws_ilike", "SELECT throws_ilike('SELECT 1', '%x%')", true},
		{"pgTAP throws_matching", "SELECT throws_matching('SELECT 1', 'x')", true},
		{"pgTAP throws_imatching", "SELECT throws_imatching('SELECT 1', 'x')", true},
		{"pgTAP results_eq", "SELECT results_eq('SELECT 1', 'SELECT 1')", true},
		{"pgTAP results_ne", "SELECT results_ne('SELECT 1', 'SELECT 2')", true},
		{"pgTAP set_eq", "SELECT set_eq('SELECT 1', ARRAY[1])", true},
		{"pgTAP set_ne", "SELECT set_ne('SELECT 1', 'SELECT 2')", true},
		{"pgTAP set_has", "SELECT set_has('SELECT 1', 'SELECT 1')", true},
		{"pgTAP set_hasnt", "SELECT set_hasnt('SELECT 1', 'SELECT 2')", true},
		{"pgTAP bag_eq", "SELECT bag_eq('SELECT 1', 'SELECT 1')", true},
		{"pgTAP bag_ne", "SELECT bag_ne('SELECT 1', 'SELECT 2')", true},
		{"pgTAP bag_has", "SELECT bag_has('SELECT 1', 'SELECT 1')", true},
		{"pgTAP bag_hasnt", "SELECT bag_hasnt('SELECT 1', 'SELECT 2')", true},
		{"pgTAP is_empty", "SELECT is_empty('SELECT 1 WHERE false')", true},
		{"pgTAP isnt_empty", "SELECT isnt_empty('SELECT 1')", true},
		{"pgTAP row_eq", "SELECT row_eq('SELECT 1', ROW(1))", true},
		{"pgTAP performs_ok", "SELECT performs_ok('SELECT 1', 100)", true},
		{"pgTAP performs_within", "SELECT performs_within('SELECT 1', 10, 5)", true},
		{"pgTAP runtests", "SELECT * FROM runtests('pg_catalog', '^pg_reload_conf$')", true},
		{"pgTAP do_tap", "SELECT * FROM do_tap('pg_catalog', '^pg_reload_conf$')", true},
		{"pgTAP quoted and qualified", `SELECT "tap"."LIVES_OK"('SELECT 1')`, true},
		{"pgTAP unicode escaped", `SELECT U&"lives\005fok"('SELECT 1')`, true},
		{"pgTAP in attribute notation", "SELECT ('SELECT 1').is_empty", true},
		{"pgTAP helper _temptable", "SELECT _temptable('SELECT 1', 'x')", true},
		{"pgTAP helper _relcomp", "SELECT _relcomp('SELECT 1', 'SELECT 1', 'x', '')", true},
		{"pgTAP helper _relne", "SELECT _relne('SELECT 1', 'SELECT 1', 'x', '')", true},
		{"pgTAP helper _docomp", "SELECT _docomp('a', 'b', 'x', '')", true},
		{"pgTAP helper _do_ne", "SELECT _do_ne('a', 'b', 'x', '')", true},
		{"pgTAP helper _runem", "SELECT * FROM _runem(ARRAY['pg_reload_conf'], false)", true},
		{"pgTAP helper _runner",
			"SELECT * FROM _runner('{}', '{}', '{}', '{}', ARRAY['pg_reload_conf'])", true},
		{"pgTAP helper _time_trials", "SELECT * FROM _time_trials('SELECT 1', 1, 1)", true},
		{"pgTAP helper _def_is", "SELECT _def_is('1', 'int', 1, 'x')", true},
		{"pgTAP ok runs no SQL", "SELECT ok(true)", false},
		{"pgTAP is runs no SQL", "SELECT is(1, 1)", false},
		{"pgTAP name in a string", "SELECT 'lives_ok(1)'", false},

		// Field selection: PostgreSQL reads arg.func as func(arg).
		{"field selection", "SELECT (0).pg_terminate_backend", true},
		{"field selection upper case", "SELECT (0).PG_TERMINATE_BACKEND", true},
		{"field selection quoted", `SELECT (0)."pg_terminate_backend"`, true},
		{"field selection comment after dot", `SELECT (0)./**/"pg_terminate_backend"`, true},
		{"field selection newline after dot", "SELECT (0).\npg_terminate_backend", true},
		{"field selection nested comment after dot", "SELECT (0)./* a /* b */ c */pg_terminate_backend", true},
		{"field selection line comment before dot", "SELECT (0) -- c\n.pg_terminate_backend", true},
		{"field selection spaces around dot", "SELECT (0) . pg_terminate_backend", true},
		{"field selection unicode", `SELECT (0).U&"pg\005fterminate\005fbackend"`, true},
		{"field selection unicode lower prefix", `SELECT (0).u&"pg\005fterminate\005fbackend"`, true},
		{"field selection uescape", `SELECT (0).U&"pg!005fterminate!005fbackend" UESCAPE '!'`, true},
		{"field selection double parens", "SELECT ((0)).pg_terminate_backend", true},
		{"field selection cast", "SELECT (646::bigint).pg_advisory_xact_lock", true},
		{"field selection array subscript", "SELECT (ARRAY[0])[1].pg_terminate_backend", true},
		{"field selection FROM alias", "SELECT p.pg_terminate_backend FROM unnest(ARRAY[0]) p", true},
		{"field selection in TABLE ORDER BY", "TABLE t ORDER BY (0).pg_terminate_backend", true},
		{"field selection under explain analyze", "EXPLAIN ANALYZE SELECT (0).pg_terminate_backend", true},
		{"field selection prefix family", "SELECT (1).pg_advisory_unlock", true},
		{"field selection of reload", "SELECT x.pg_reload_conf FROM (SELECT 1) x", true},
		{"column sharing a listed name", "SELECT t.nextval FROM t", true},

		// Dots that are not field selection of a listed function.
		{"decimal literal", "SELECT 1.5", false},
		{"qualified columns", "SELECT t.id, t.name FROM t", false},
		{"spock subscription columns", "SELECT s.sub_name, s.sub_enabled FROM spock.subscription s", false},
		{"pg_cron schedule column", "SELECT j.schedule FROM cron.job j", false},
		{"origin status view", "SELECT * FROM pg_catalog.pg_replication_origin_status", false},
		{"alias named spock", "SELECT spock.node_id FROM t spock", false},

		// Names before a parenthesis that are not calls.
		{"CTE named like a function", "WITH schedule(id) AS (SELECT 1) SELECT * FROM schedule", false},
		{"recursive CTE", "WITH RECURSIVE pg_notify(n) AS (SELECT 1) SELECT * FROM pg_notify", false},
		{"materialized CTE", "WITH nextval(n) AS MATERIALIZED (SELECT 1) SELECT * FROM nextval", false},
		{"not materialized CTE", "WITH nextval(n) AS NOT MATERIALIZED (SELECT 1) SELECT * FROM nextval", false},
		{"second CTE", "WITH a AS (SELECT 1), setval(n) AS (SELECT 2) SELECT * FROM a, setval", false},
		{"CTE in a subquery", "SELECT * FROM (WITH schedule(id) AS (SELECT 1) SELECT * FROM schedule) s", false},
		{"CTE after explain", "EXPLAIN WITH schedule(id) AS (SELECT 1) SELECT * FROM schedule", false},
		{"alias column list", "SELECT * FROM t AS create_node(x)", false},
		{"dblink-named alias", "SELECT * FROM generate_series(1, 2) AS dblink_rows(x)", false},
		{"cast with a type modifier", "SELECT CAST(x AS nextval(10)) FROM t", false},

		// WITH lists that end before a call.
		{"call after a parenthesised main query",
			"WITH a AS (SELECT 1) (SELECT 1) ORDER BY 1, nextval('s')", true},
		{"call after WITH ORDINALITY",
			"SELECT * FROM unnest(ARRAY[1]) WITH ORDINALITY, pg_terminate_backend(0)", true},
		{"call in the main query", "WITH a AS (SELECT 1) SELECT 1, nextval('s')", true},
		{"call in a CTE body", "WITH a AS (SELECT nextval('s')) SELECT * FROM a", true},
		{"call in a CTE body under explain options",
			"EXPLAIN (ANALYZE) WITH a AS (SELECT nextval('s')) SELECT * FROM a", true},
		{"call after a second statement",
			"WITH a AS (SELECT 1) SELECT 1; SELECT nextval('s')", true},
		{"call after a CTE name and a dot", "WITH a.nextval(1) SELECT 1", true},
		{"call where a CTE name is expected", "WITH (nextval('s')) SELECT 1", true},
		{"quoted with is not a keyword", `SELECT 1 AS "with", nextval('s')`, true},

		// WITH that is not followed by a CTE definition (issue #646
		// review): the list must close, so the later call is found.
		{"with as a column label",
			"SELECT 1 AS with FROM pg_class, pg_terminate_backend(1)", true},
		{"with as a column label, chained",
			"SELECT 1 AS with FROM pg_class, pg_class c2, pg_terminate_backend(1)", true},
		{"with as a column label, in ORDER BY",
			"SELECT 1 AS with FROM pg_class ORDER BY relname, pg_terminate_backend(1)", true},
		{"with as a column label, in a subquery",
			"SELECT * FROM (SELECT 1 AS with FROM pg_class, pg_terminate_backend(1)) s", true},
		{"with as a column label, quoted call",
			`SELECT 1 AS with FROM pg_class, "pg_terminate_backend"(1)`, true},
		{"WITH TIME ZONE",
			"SELECT now()::timestamp WITH TIME ZONE, pg_terminate_backend(1)", true},
		{"CTE column list holding a literal",
			"WITH pg_terminate_backend(1) AS (SELECT 1) SELECT 1", true},
		{"CTE column list without AS", "WITH nextval(n) SELECT 1", true},
		{"CTE AS without a body", "WITH nextval(n) AS SELECT 1", true},
		{"CTE NOT without MATERIALIZED", "WITH nextval(n) AS NOT (SELECT 1) SELECT 1", true},
		{"CTE with a quoted AS", `WITH nextval(n) "as" (SELECT 1) SELECT 1`, true},
		{"CTE with a quoted MATERIALIZED",
			`WITH nextval(n) AS "materialized" (SELECT 1) SELECT 1`, true},
		{"quoted recursive is a CTE name",
			`WITH "recursive" pg_notify(n) AS (SELECT 1) SELECT 1`, true},
		{"unterminated CTE column list", "WITH nextval(n", true},
		{"CTE name at the end", "WITH nextval", false},
		{"WITH after AS is not a CTE list",
			"CREATE TABLE x AS WITH nextval(n) AS (SELECT 1) SELECT * FROM nextval", true},
		{"CTE after a semicolon",
			"SELECT 1; WITH schedule(id) AS (SELECT 1) SELECT * FROM schedule", false},
		{"call after a parenthesised CTE query",
			"SELECT (WITH a AS (SELECT 1) SELECT 1), nextval('s')", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CallsSideEffectingFunctionUnderAnyReading(tt.input)
			if got != tt.calls {
				t.Errorf("CallsSideEffectingFunctionUnderAnyReading(%q) = %v, want %v",
					tt.input, got, tt.calls)
			}
		})
	}
}

// TestCallsSideEffectingFunction_Readings shows why a caller that does
// not know standard_conforming_strings must check both readings: each
// statement hides its call inside a literal under one reading only.
func TestCallsSideEffectingFunction_Readings(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		standard bool
		escape   bool
	}{
		{"hidden under the standard reading",
			`SELECT '\'' AS c, pg_reload_conf() --'`, false, true},
		{"hidden under the escape reading",
			`SELECT 'a\' AS c, pg_reload_conf() --'`, true, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CallsSideEffectingFunction(tt.input, StandardStrings); got != tt.standard {
				t.Errorf("standard reading = %v, want %v", got, tt.standard)
			}
			if got := CallsSideEffectingFunction(tt.input, EscapeStrings); got != tt.escape {
				t.Errorf("escape reading = %v, want %v", got, tt.escape)
			}
			if !CallsSideEffectingFunctionUnderAnyReading(tt.input) {
				t.Error("CallsSideEffectingFunctionUnderAnyReading missed the call")
			}
		})
	}
}

// TestIsSideEffectingFunctionName covers the exact names, the family
// prefixes, and names that only resemble them.
func TestIsSideEffectingFunctionName(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"pg_terminate_backend", true},
		{"pg_advisory_xact_lock_shared", true},
		{"pg_try_advisory_lock", true},
		{"pg_replication_origin_session_setup", true},
		{"pg_logical_slot_peek_changes", true},
		{"pg_stat_reset_single_table_counters", true},
		{"dblink_connect_u", true},
		{"crosstab", true},
		{"crosstab4", true},
		{"crosstab_float_3_cols", true},
		{"connectby", true},
		{"normal_rand", false},
		{"tablefunc_crosstab_2", false},
		{"pgr_dijkstra", true},
		{"run_command_on_colocated_placements", true},
		{"xpath_table", true},
		{"xpath_nodeset", false},
		{"lives_ok", true},
		{"cmp_ok", true},
		{"_relcomp", true},
		{"ok", false},
		{"lives_ok_extra", false},
		{"repack_apply", true},
		{"copy_data", true},
		{"repack_swap", false},
		{"_add_raster_constraint", true},
		{"_add_raster_constraint_srid", false},
		{"create_immv", true},
		{"get_immv_def", false},
		{"master_run_on_worker", true},
		{"worker_save_query_explain_analyze", true},
		{"master_modify_multiple_shards", true},
		{"oracle_execute", true},
		{"pgactive_replicate_ddl_command", true},
		{"pg_wait_sampling_reset_profile", true},
		{"pg_wait_sampling_get_profile", false},
		{"pg_stat_statements_reset", true},
		{"pg_background_detach", true},
		{"pg_background_some_future_function", true},
		{"alter_subscription_resynchronize_table", true},
		{"wait_slot_confirm_lsn", false},
		{"pg_stat_get_activity", false},
		{"pg_backend_pid", false},
		{"current_setting", false},
		{"currval", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := isSideEffectingFunctionName(tt.name); got != tt.want {
			t.Errorf("isSideEffectingFunctionName(%q) = %v, want %v",
				tt.name, got, tt.want)
		}
	}
}

// TestDecodeUnicodeEscapes covers the escape forms of a U&"..."
// identifier and the inputs the decoder refuses.
func TestDecodeUnicodeEscapes(t *testing.T) {
	tests := []struct {
		input string
		want  string
		ok    bool
	}{
		{`plain`, "plain", true},
		{`d\0061ta`, "data", true},
		{`\+000064ata`, "data", true},
		{`a\\b`, `a\b`, true},
		{`\00e9`, "é", true},
		{`\`, "", false},
		{`\00`, "", false},
		{`\+0000`, "", false},
		{`\zzzz`, "", false},
		{`\0000`, "", false},
		{`\DFFF`, "", false},
		{`\+110000`, "", false},
	}
	for _, tt := range tests {
		got, ok := decodeUnicodeEscapes(tt.input)
		if ok != tt.ok || got != tt.want {
			t.Errorf("decodeUnicodeEscapes(%q) = (%q, %v), want (%q, %v)",
				tt.input, got, ok, tt.want, tt.ok)
		}
	}
}

// coreFunctionMinVersion holds the server_version_num of the first
// release to ship each core function added after PostgreSQL 14, the
// oldest release CI tests against. The list keeps these names because a
// monitored server may run any version, but pg_proc on an older test
// server does not have them.
var coreFunctionMinVersion = map[string]int{
	"pg_backup_start":            150000,
	"pg_backup_stop":             150000,
	"pg_stat_force_next_flush":   150000,
	"pg_log_standby_snapshot":    160000,
	"pg_sync_replication_slots":  170000,
	"pg_restore_relation_stats":  180000,
	"pg_clear_relation_stats":    180000,
	"pg_restore_attribute_stats": 180000,
	"pg_clear_attribute_stats":   180000,
}

// TestCoreFunctionMinVersion_NamesAreCore keeps coreFunctionMinVersion
// from naming a function no core family lists, which would hide nothing
// but would go stale silently.
func TestCoreFunctionMinVersion_NamesAreCore(t *testing.T) {
	core := map[string]bool{}
	for _, family := range sideEffectingFunctionFamilies {
		if family.core {
			for _, name := range family.names {
				core[name] = true
			}
		}
	}
	for name := range coreFunctionMinVersion {
		if !core[name] {
			t.Errorf("coreFunctionMinVersion names %q, which no core family lists", name)
		}
	}
}

// TestSideEffectingFunctions_CoreNamesExist checks every name in a core
// family against pg_proc on the test server, so that a misspelled name,
// which would never match a real call, fails here. A name newer than
// the server under test is skipped; it is checked on servers that have
// it.
func TestSideEffectingFunctions_CoreNamesExist(t *testing.T) {
	conn := connectSideEffectTestDB(t)
	ctx := context.Background()

	var serverVersion int
	if err := conn.QueryRow(ctx,
		"SELECT current_setting('server_version_num')::int").Scan(&serverVersion); err != nil {
		t.Fatalf("failed to read server_version_num: %v", err)
	}

	for _, family := range sideEffectingFunctionFamilies {
		if !family.core {
			continue
		}
		for _, name := range family.names {
			if minVersion, ok := coreFunctionMinVersion[name]; ok && serverVersion < minVersion {
				t.Logf("skipping %q: needs server_version_num %d, server is %d",
					name, minVersion, serverVersion)
				continue
			}
			var exists bool
			if err := conn.QueryRow(ctx,
				"SELECT EXISTS (SELECT 1 FROM pg_proc WHERE proname = $1)",
				name).Scan(&exists); err != nil {
				t.Fatalf("failed to look up %q: %v", name, err)
			}
			if !exists {
				t.Errorf("%s function %q is not in pg_proc", family.family, name)
			}
		}
	}
}

// TestSideEffectingFunctions_SpellingsMatchPostgres runs each spelling
// of a call against a real PostgreSQL server, in a transaction that is
// rolled back, and requires both that PostgreSQL accepts it as a call
// and that the classifier calls it a write. It pins the tokenizer's
// model of names, quoting and escapes to what the server does.
func TestSideEffectingFunctions_SpellingsMatchPostgres(t *testing.T) {
	conn := connectSideEffectTestDB(t)
	ctx := context.Background()

	statements := []string{
		"SELECT pg_advisory_xact_lock(646)",
		"SELECT PG_ADVISORY_XACT_LOCK(646)",
		"SELECT pg_catalog . pg_advisory_xact_lock (646)",
		`SELECT "pg_catalog"."pg_advisory_xact_lock"(646)`,
		`SELECT U&"pg\005fadvisory\005fxact\005flock"(646)`,
		`SELECT U&"pg\+00005fadvisory_xact_lock"(646)`,
		"SELECT pg_advisory_xact_lock -- c\n(646)",
		"SELECT pg_advisory_xact_lock/* a /* b */ c */(646)",
		"SELECT pg_catalog/* a */./* b */pg_advisory_xact_lock(646)",
		"SELECT set_config('work_mem', '8MB', true)",
		"SELECT * FROM ROWS FROM (pg_notify('issue646', 'x'))",
		"SELECT query_to_xml('SELECT 1', true, false, '')",
		// Field selection, which calls the function with no parenthesis.
		"SELECT (646::bigint).pg_advisory_xact_lock",
		`SELECT (646::bigint)./**/"pg_advisory_xact_lock"`,
		`SELECT (646::bigint).U&"pg\005fadvisory\005fxact\005flock"`,
		"SELECT ((646::bigint)) -- c\n.pg_advisory_xact_lock",
		"SELECT p.pg_advisory_xact_lock FROM unnest(ARRAY[646::bigint]) p",
		"WITH a AS (SELECT 1) (SELECT 1) ORDER BY 1, pg_try_advisory_xact_lock(646)",
		"SELECT * FROM unnest(ARRAY[1]) WITH ORDINALITY, pg_advisory_xact_lock(646)",
		// WITH as a column label, which must not open a CTE list.
		"SELECT 1 AS with FROM pg_class, pg_advisory_xact_lock(646) LIMIT 1",
		"SELECT 1 AS with FROM pg_class, pg_class c2, pg_advisory_xact_lock(646) LIMIT 1",
		"SELECT 1 AS with FROM pg_class ORDER BY relname, pg_try_advisory_xact_lock(646) LIMIT 1",
		"SELECT now()::timestamp WITH TIME ZONE, pg_advisory_xact_lock(646)",
	}

	for _, stmt := range statements {
		t.Run(stmt, func(t *testing.T) {
			if !CallsSideEffectingFunctionUnderAnyReading(stmt) {
				t.Errorf("no side-effecting call found in %q", stmt)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatalf("failed to begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			// The simple protocol sends the text as written, as the
			// workbench does.
			if _, err := tx.Conn().PgConn().Exec(ctx, stmt).ReadAll(); err != nil {
				t.Fatalf("PostgreSQL rejected %q: %v", stmt, err)
			}
		})
	}
}

// TestFieldSelection_NoCatalogNameMatches checks that no relation or
// column in the system catalogs or information_schema has a name that
// field selection treats as a call, so that a monitoring query such as
// SELECT s.some_column FROM pg_catalog.some_view s is never taken for
// a write. A name that fails here belongs in notFieldSelectable.
func TestFieldSelection_NoCatalogNameMatches(t *testing.T) {
	conn := connectSideEffectTestDB(t)
	ctx := context.Background()

	rows, err := conn.Query(ctx, `
		SELECT c.relname FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname IN ('pg_catalog', 'information_schema')
		  AND c.relkind IN ('r', 'v', 'm', 'p', 'f')
		UNION
		SELECT a.attname FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname IN ('pg_catalog', 'information_schema')
		  AND c.relkind IN ('r', 'v', 'm', 'p', 'f')
		  AND a.attnum > 0 AND NOT a.attisdropped`)
	if err != nil {
		t.Fatalf("failed to list catalog names: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("failed to read catalog names: %v", err)
	}
	if len(names) == 0 {
		t.Fatal("no catalog names found")
	}
	for _, name := range names {
		if isFieldSelectedFunctionName(name) {
			t.Errorf("catalog name %q is taken for a field-selected call", name)
		}
	}
}

// TestTablefunc_WritesThroughReadOnlyTransaction checks against a real
// server that tablefunc's crosstab and connectby run the SQL they are
// given, so a dblink_exec inside a string commits a write through its
// own session even from a read-only transaction. Each statement must
// both write and be classified as a write. It skips when tablefunc or
// dblink cannot be installed, or dblink cannot connect back to the test
// server.
func TestTablefunc_WritesThroughReadOnlyTransaction(t *testing.T) {
	env := setUpDblinkCanary(t, "tablefunc")
	tf := env.extensionSchema
	checkFamilyNamesExist(t, env.conn, "tablefunc", tf)

	source := fmt.Sprintf("$q$SELECT 'r'::text, 'c'::text, x FROM %s x$q$", env.write)
	// The subtests are named rather than titled with the statement,
	// which holds the connection string and any password.
	statements := []struct{ name, stmt string }{
		{"crosstab", fmt.Sprintf(
			"SELECT * FROM %s.crosstab(%s) AS ct(r text, c1 text)", tf, source)},
		{"quoted crosstab2", fmt.Sprintf(
			`SELECT * FROM %s."crosstab2"(%s)`, tf, source)},
		{"crosstab3 in attribute notation", fmt.Sprintf(
			"SELECT (%s::text).crosstab3", source)},
		{"connectby table name", fmt.Sprintf(
			"SELECT * FROM %s.connectby($q$(SELECT 'a'::text AS k, "+
				"'b'::text AS p FROM %s x) s$q$, 'k', 'p', 'b', 0) "+
				"AS t(k text, p text, lvl int)", tf, env.write)},
	}
	for _, tt := range statements {
		env.assertWritesAndIsClassified(t, tt.name, tt.stmt)
	}
}

// TestXml2_WritesThroughReadOnlyTransaction does the same for xml2's
// xpath_table, which pastes its relation and criteria arguments into a
// query it runs. It skips when xml2 or dblink cannot be installed, or
// dblink cannot connect back to the test server.
func TestXml2_WritesThroughReadOnlyTransaction(t *testing.T) {
	env := setUpDblinkCanary(t, "xml2")
	x := env.extensionSchema
	checkFamilyNamesExist(t, env.conn, "xml2", x)

	statements := []struct{ name, stmt string }{
		{"xpath_table relation", fmt.Sprintf(
			"SELECT * FROM %s.xpath_table('id', 'doc', $q$(SELECT 1 AS id, "+
				"'<a>1</a>'::text AS doc FROM %s x) s$q$, '/a', 'true') "+
				"AS t(id int, a text)", x, env.write)},
		{"quoted xpath_table criteria", fmt.Sprintf(
			`SELECT * FROM %s."xpath_table"('id', 'doc', `+
				`$q$(SELECT 1 AS id, '<a>1</a>'::text AS doc) s$q$, '/a', `+
				`$q$(SELECT count(*) FROM %s x) > 0$q$) AS t(id int, a text)`,
			x, env.write)},
	}
	for _, tt := range statements {
		env.assertWritesAndIsClassified(t, tt.name, tt.stmt)
	}
}

// TestPgTAP_WritesThroughReadOnlyTransaction does the same for pgTAP,
// whose test functions run the query they are given and whose cmp_ok
// pastes its operator into a query it runs. pgTAP cannot record a
// result in a read-only transaction, so each statement fails, but only
// after dblink has committed its write. It skips when pgTAP or dblink
// cannot be installed, or dblink cannot connect back to the test server.
func TestPgTAP_WritesThroughReadOnlyTransaction(t *testing.T) {
	env := setUpDblinkCanary(t, "pgtap")
	env.mayBeRejected = true
	checkFamilyNamesExist(t, env.conn, "pgTAP", env.extensionSchema)

	statements := []struct{ name, stmt string }{
		{"lives_ok", fmt.Sprintf(
			"SELECT %s.lives_ok($q$SELECT %s$q$)", env.extensionSchema, env.write)},
		{"cmp_ok operator", fmt.Sprintf(
			"SELECT %s.cmp_ok(1, $q$= 1 AND (%s) IS NOT NULL AND 1 =$q$, 1)",
			env.extensionSchema, env.write)},
	}
	for _, tt := range statements {
		env.assertWritesAndIsClassified(t, tt.name, tt.stmt)
	}
}

// dblinkCanary is a schema holding an extension under test, dblink and
// a canary table, with write a dblink_exec call that inserts a row
// into the canary through dblink's own session. mayBeRejected accepts
// an error from a statement, which must still have written.
type dblinkCanary struct {
	conn            *pgx.Conn
	schema          string
	extensionSchema string
	dblinkSchema    string
	write           string
	mayBeRejected   bool
}

// setUpDblinkCanary creates a schema holding extension, dblink and a
// canary table, dropping it when the test ends. It skips the test when
// either extension cannot be installed or dblink cannot connect back to
// the test server.
func setUpDblinkCanary(t *testing.T, extension string) dblinkCanary {
	t.Helper()
	conn := connectSideEffectTestDB(t)
	ctx := context.Background()

	var available int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_available_extensions
		WHERE name IN ($1, 'dblink')`, extension).Scan(&available); err != nil {
		t.Fatalf("failed to list available extensions: %v", err)
	}
	if available != 2 {
		t.Skipf("%s or dblink is not available on the test server", extension)
	}

	schema := fmt.Sprintf("sidefx_%s_%d", extension, time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("failed to create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	})
	env := dblinkCanary{
		conn:            conn,
		schema:          schema,
		extensionSchema: installTestExtension(t, conn, extension, schema),
		dblinkSchema:    installTestExtension(t, conn, "dblink", schema),
	}
	if _, err := conn.Exec(ctx, "CREATE TABLE "+schema+".canary (v int)"); err != nil {
		t.Fatalf("failed to create canary table: %v", err)
	}

	connStr := dblinkConnString(conn.Config())
	if _, err := conn.Exec(ctx, "SELECT * FROM "+env.dblinkSchema+
		".dblink($1, 'SELECT 1') AS t(a int)", connStr); err != nil {
		t.Skipf("dblink cannot connect back to the test server: %v", err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	env.write = fmt.Sprintf("%s.dblink_exec(%s, %s)", env.dblinkSchema,
		quote(connStr), quote("INSERT INTO "+schema+".canary VALUES (1)"))
	return env
}

// checkFamilyNamesExist checks that every name in the families whose
// name starts with prefix is a function in the schema holding the
// extension, since a name that does not exist could never match.
func checkFamilyNamesExist(t *testing.T, conn *pgx.Conn, prefix, schema string) {
	t.Helper()
	checked := 0
	for _, family := range sideEffectingFunctionFamilies {
		if !strings.HasPrefix(family.family, prefix) {
			continue
		}
		for _, name := range family.names {
			checked++
			var exists bool
			if err := conn.QueryRow(context.Background(),
				`SELECT EXISTS (SELECT 1 FROM pg_proc
				WHERE proname = $1 AND pronamespace = $2::regnamespace)`,
				name, schema).Scan(&exists); err != nil {
				t.Fatalf("failed to look up %q: %v", name, err)
			}
			if !exists {
				t.Errorf("%s function %q is not in pg_proc", prefix, name)
			}
		}
	}
	if checked == 0 {
		t.Fatalf("no %s family is listed", prefix)
	}
}

// assertWritesAndIsClassified runs stmt in a read-only transaction, in
// a subtest called name, and checks both that it wrote to the canary
// and that it is classified as calling a side-effecting function.
func (env dblinkCanary) assertWritesAndIsClassified(t *testing.T, name, stmt string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		ctx := context.Background()
		if !CallsSideEffectingFunctionUnderAnyReading(stmt) {
			t.Error("no side-effecting call found")
		}
		before := countCanaryRows(t, env.conn, env.schema)
		tx, err := env.conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatalf("failed to begin: %v", err)
		}
		// Field selection finds the function through search_path.
		_, err = tx.Exec(ctx, "SET LOCAL search_path = "+
			env.extensionSchema+", "+env.dblinkSchema)
		if err == nil {
			_, err = tx.Conn().PgConn().Exec(ctx, stmt).ReadAll()
		}
		_ = tx.Rollback(ctx)
		if err != nil && !env.mayBeRejected {
			t.Fatalf("PostgreSQL rejected the statement: %v", err)
		}
		if after := countCanaryRows(t, env.conn, env.schema); after <= before {
			t.Errorf("expected a write through dblink, rows %d -> %d",
				before, after)
		}
	})
}

// installTestExtension returns the schema holding extension name,
// creating it in schema when it is not installed, and skips the test
// when it cannot be created.
func installTestExtension(t *testing.T, conn *pgx.Conn, name, schema string) string {
	t.Helper()
	ctx := context.Background()
	var existing string
	err := conn.QueryRow(ctx, `SELECT n.nspname FROM pg_extension e
		JOIN pg_namespace n ON n.oid = e.extnamespace
		WHERE e.extname = $1`, name).Scan(&existing)
	if err == nil {
		return pgx.Identifier{existing}.Sanitize()
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("failed to look up extension %s: %v", name, err)
	}
	if _, err := conn.Exec(ctx,
		"CREATE EXTENSION "+name+" SCHEMA "+schema); err != nil {
		t.Skipf("cannot install %s: %v", name, err)
	}
	return schema
}

// dblinkConnString builds a libpq keyword/value string that reaches the
// same server and database as cfg.
func dblinkConnString(cfg *pgx.ConnConfig) string {
	quote := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	parts := []string{
		fmt.Sprintf("host='%s'", quote.Replace(cfg.Host)),
		fmt.Sprintf("port=%d", cfg.Port),
		fmt.Sprintf("user='%s'", quote.Replace(cfg.User)),
		fmt.Sprintf("dbname='%s'", quote.Replace(cfg.Database)),
	}
	if cfg.Password != "" {
		parts = append(parts, fmt.Sprintf("password='%s'", quote.Replace(cfg.Password)))
	}
	return strings.Join(parts, " ")
}

// countCanaryRows counts the rows of the canary table in schema.
func countCanaryRows(t *testing.T, conn *pgx.Conn, schema string) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(context.Background(),
		"SELECT count(*) FROM "+schema+".canary").Scan(&n); err != nil {
		t.Fatalf("failed to count canary rows: %v", err)
	}
	return n
}

// connectSideEffectTestDB connects to the test database, skipping the
// test when none is configured.
func connectSideEffectTestDB(t *testing.T) *pgx.Conn {
	t.Helper()
	if os.Getenv("SKIP_DB_TESTS") != "" {
		t.Skip("Skipping database test (SKIP_DB_TESTS is set)")
	}
	connStr := os.Getenv("TEST_AI_WORKBENCH_SERVER")
	if connStr == "" {
		t.Skip("TEST_AI_WORKBENCH_SERVER not set, skipping database test")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, connStr)
	if err != nil {
		t.Skipf("Could not connect to test database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}
