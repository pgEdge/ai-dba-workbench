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
	"strconv"
	"strings"
)

// This file finds calls to functions that change server, session or
// database state from inside a query that otherwise only reads, so that
// the query endpoint (isReadOnlyStatement in package api) and the MCP
// query tools (package tools) can classify such a query as a write
// (issue #646). Most of these functions work inside a read-only
// transaction (pg_terminate_backend, pg_reload_conf, set_config and the
// advisory locks among them), so the read-only transaction both open
// does not stop them; the classification is what puts them behind the
// write-access check, and on the query endpoint the confirmation prompt.
//
// The lists below were built from the PostgreSQL 18 documentation (the
// System Administration Functions chapter, the sequence, large object,
// text search, XML and statistics function tables, and the contrib
// module pages), from the PostgreSQL 9.6 and 14 documentation for the
// names older servers still use, and from the Spock 3.3, 4.0, 4.1, 5.0
// and 6.0 install scripts, the pg_cron README, the pglogical 2
// documentation and the pg_background README, with later additions from
// the tablefunc, xml2, pgTAP, pg_repack, PostGIS, pg_ivm, oracle_fdw
// and pgactive install scripts, the pgRouting, aws_s3, orafce,
// pg_stat_monitor, pg_qualstats, pg_stat_kcache and pg_wait_sampling
// documentation, and the Citus install scripts. The match errs towards
// calling a query a write: a false positive costs one confirmation
// click, whereas a false negative runs the function without one.
//
// What this cannot see: a user-defined function, view, operator or cast
// that calls one of these functions internally. Those are reached
// through a name that is not on any list, and only the database knows
// what they do.
//
// These checks are guardrails, not a security boundary. SQL built at
// runtime, such as a user-defined function that runs its argument with
// PL/pgSQL EXECUTE, cannot be caught by any check on the statement
// text. The real control is the monitored connection's role: one with
// no write privileges, and with EXECUTE revoked on dblink, tablefunc
// and the server-side file functions.

// sideEffectingFunctionFamilies holds the exact names, lower case, of
// the functions that make a query a write, grouped by the family each
// belongs to. Every family named "core" lists functions shipped with
// current PostgreSQL, which a database test checks against pg_proc.
var sideEffectingFunctionFamilies = []struct {
	family string
	core   bool
	names  []string
}{
	{"server signaling", true, []string{
		"pg_cancel_backend", "pg_terminate_backend", "pg_reload_conf",
		"pg_rotate_logfile", "pg_log_backend_memory_contexts",
	}},
	{"server signaling before PostgreSQL 17", false, []string{
		"pg_rotate_logfile_old",
	}},
	{"configuration settings", true, []string{"set_config"}},
	{"backup and WAL control", true, []string{
		"pg_create_restore_point", "pg_switch_wal", "pg_backup_start",
		"pg_backup_stop",
	}},
	{"backup and WAL control before PostgreSQL 15", false, []string{
		"pg_start_backup", "pg_stop_backup", "pg_switch_xlog",
	}},
	{"recovery control", true, []string{
		"pg_promote", "pg_wal_replay_pause", "pg_wal_replay_resume",
	}},
	{"recovery control before PostgreSQL 10", false, []string{
		"pg_xlog_replay_pause", "pg_xlog_replay_resume",
	}},
	{"snapshot synchronization", true, []string{
		"pg_log_standby_snapshot", "pg_export_snapshot",
	}},
	{"replication slots", true, []string{
		"pg_create_physical_replication_slot",
		"pg_create_logical_replication_slot", "pg_drop_replication_slot",
		"pg_copy_physical_replication_slot",
		"pg_copy_logical_replication_slot", "pg_replication_slot_advance",
		"pg_sync_replication_slots", "pg_logical_emit_message",
	}},
	{"statistics manipulation", true, []string{
		"pg_restore_relation_stats", "pg_clear_relation_stats",
		"pg_restore_attribute_stats", "pg_clear_attribute_stats",
		"pg_stat_force_next_flush",
	}},
	{"index maintenance", true, []string{
		"brin_summarize_new_values", "brin_summarize_range",
		"brin_desummarize_range", "gin_clean_pending_list",
	}},
	{"collation management", true, []string{"pg_import_system_collations"}},
	{"transaction ID assignment", true, []string{
		"pg_current_xact_id", "txid_current",
	}},
	{"notifications", true, []string{"pg_notify"}},
	{"sequences", true, []string{"nextval", "setval"}},
	{"large objects", true, []string{
		"lo_creat", "lo_create", "lo_from_bytea", "lo_import", "lo_export",
		"lo_open", "lo_put", "lo_truncate", "lo_truncate64", "lo_unlink",
		"lowrite",
	}},
	{"functions that run a query given as text", true, []string{
		"query_to_xml", "query_to_xmlschema", "query_to_xml_and_xmlschema",
		"cursor_to_xml", "cursor_to_xmlschema", "ts_stat", "ts_rewrite",
	}},
	// tablefunc's crosstab functions run the query passed to them, and
	// connectby pastes its table and column arguments into a query it
	// runs, so either can call dblink_exec from inside a string. The
	// extension has shipped these names unchanged as version 1.0 since
	// PostgreSQL 9.1. See also the crosstab and connectby prefixes.
	{"tablefunc, which runs a query given as text", false, []string{
		"crosstab", "crosstab2", "crosstab3", "crosstab4", "connectby",
	}},
	// xml2's xpath_table pastes its relation and criteria arguments into
	// a query it runs, as connectby does.
	{"xml2, which runs a query built from text", false, []string{
		"xpath_table",
	}},
	// pgTAP's test functions run the query, or call the test functions,
	// given to them as text, and cmp_ok pastes its operator argument into
	// a query it runs. The underscore helpers are installed in the same
	// schema, are callable directly, and run text passed to them. Taken
	// from the pgTAP 1.3.4 install script.
	{"pgTAP, which runs a query given as text", false, []string{
		"lives_ok", "throws_ok", "throws_like", "throws_ilike",
		"throws_matching", "throws_imatching",
		"results_eq", "results_ne", "set_eq", "set_ne", "set_has",
		"set_hasnt", "bag_eq", "bag_ne", "bag_has", "bag_hasnt",
		"is_empty", "isnt_empty", "row_eq", "performs_ok",
		"performs_within", "cmp_ok", "runtests", "do_tap",
		"_temptable", "_relcomp", "_relne", "_docomp", "_do_ne",
		"_runem", "_runner", "_time_trials", "_def_is",
	}},
	// pg_repack's repack_apply runs the statements given to it as its
	// first five arguments, and copy_data, which so far exists only on
	// pg_repack's master branch, runs its second. Both live in the repack
	// schema, which sideEffectingSchemas also lists; the names catch a
	// call that relies on search_path. The other functions in the 1.5.3
	// install script take no SQL text.
	{"pg_repack, which runs a query given as text", false, []string{
		"repack_apply", "copy_data",
	}},
	// PostGIS raster's _add_raster_constraint runs its second argument
	// with PL/pgSQL EXECUTE, and PUBLIC can execute it. A scan of the
	// PostGIS, raster and topology install scripts for EXECUTE of a
	// parameter found no other such function: the rest quote the names
	// they are given, or are upgrade helpers dropped after the upgrade.
	{"PostGIS raster, which runs a query given as text", false, []string{
		"_add_raster_constraint",
	}},
	// pg_ivm's create_immv and restore_immv run the view definition
	// given to them as text; they are in the pgivm schema from 1.10 and
	// in pg_catalog before it.
	{"pg_ivm, which runs a query given as text", false, []string{
		"create_immv", "restore_immv",
	}},
	// Citus functions in pg_catalog that run a command or query given to
	// them as text, besides the run_command_on_ prefix, taken from the
	// Citus install and upgrade scripts; some exist only in older
	// releases. The citus_internal schema is in sideEffectingSchemas.
	{"Citus, which runs a command given as text", false, []string{
		"master_run_on_worker", "citus_run_local_command",
		"worker_apply_shard_ddl_command",
		"worker_apply_inter_shard_ddl_command",
		"worker_apply_sequence_command", "worker_create_or_replace_object",
		"worker_create_or_alter_role", "alter_role_if_exists",
		"worker_partition_query_result",
		"worker_save_query_explain_analyze",
		"create_intermediate_result", "broadcast_intermediate_result",
		"worker_execute_sql_task", "worker_hash_partition_table",
		"worker_range_partition_table", "master_modify_multiple_shards",
	}},
	// oracle_fdw's oracle_execute runs a statement on the Oracle server,
	// and pgactive's DDL replication function runs its argument locally
	// before replicating it.
	{"other extensions that run a statement given as text", false, []string{
		"oracle_execute", "pgactive_replicate_ddl_command",
	}},
	{"third-party statistics resets", false, []string{
		"pg_stat_monitor_reset", "pg_qualstats_reset",
		"pg_stat_kcache_reset", "pg_wait_sampling_reset_profile",
	}},
	{"contrib modules", false, []string{
		"pg_stat_statements_reset",
		"pg_buffercache_evict", "pg_buffercache_evict_relation",
		"pg_buffercache_evict_all",
		"pg_prewarm", "autoprewarm_start_worker", "autoprewarm_dump_now",
		"heap_force_kill", "heap_force_freeze",
		"pg_truncate_visibility_map",
		"postgres_fdw_disconnect", "postgres_fdw_disconnect_all",
		"pg_file_write", "pg_file_sync", "pg_file_rename", "pg_file_unlink",
		"pg_logfile_rotate",
		// pg_cron, for a call that relies on search_path rather than
		// naming the cron schema.
		"schedule", "schedule_in_database", "unschedule", "alter_job",
		// pglogical management, likewise. The show_* status functions
		// and the wait_* functions, which only block, are left out.
		"create_node", "drop_node",
		"alter_node_add_interface", "alter_node_drop_interface",
		"create_subscription", "drop_subscription",
		"alter_subscription_disable", "alter_subscription_enable",
		"alter_subscription_interface",
		"alter_subscription_synchronize",
		"alter_subscription_resynchronize_table",
		"alter_subscription_add_replication_set",
		"alter_subscription_remove_replication_set",
		"create_replication_set", "alter_replication_set",
		"drop_replication_set",
		"replication_set_add_table", "replication_set_add_all_tables",
		"replication_set_remove_table",
		"replication_set_add_sequence", "replication_set_add_all_sequences",
		"replication_set_remove_sequence",
		"synchronize_sequence", "replicate_ddl_command",
	}},
	{"Spock management", false, []string{
		"cleanup_resolutions", "convert_column_to_int8",
		"convert_sequence_to_snowflake",
		"node_add_interface", "node_alter", "node_create", "node_drop",
		"node_drop_interface", "node_info_apply", "node_info_emit",
		"node_refresh_info", "node_refresh_info_one",
		"pause_apply_workers", "resume_apply_workers", "repair_mode",
		"replicate_ddl",
		"repset_add_all_seqs", "repset_add_all_tables",
		"repset_add_partition", "repset_add_seq", "repset_add_table",
		"repset_alter", "repset_create", "repset_drop",
		"repset_remove_partition", "repset_remove_seq",
		"repset_remove_table",
		"reserved_object_add", "reserved_object_remove",
		"reset_channel_stats", "reset_subscription_stats",
		"slot_enable_failover",
		"sub_add_repset", "sub_alter_interface", "sub_alter_options",
		"sub_alter_skiplsn", "sub_alter_sync", "sub_create", "sub_disable",
		"sub_drop", "sub_enable", "sub_remove_repset", "sub_resync_table",
		"sync_event", "sync_seq", "terminate_active_transactions",
		// Spock 3.3 only.
		"set_cluster_readonly", "unset_cluster_readonly",
		"prune_conflict_tracking",
	}},
}

// sideEffectingFunctionPrefixes are the name prefixes of whole families
// of side-effecting functions, so that a member added in a later release
// is caught too. Read-only members of a family, such as
// pg_replication_origin_oid, are caught along with the rest, which is
// the safe direction.
var sideEffectingFunctionPrefixes = []string{
	"pg_advisory_",           // advisory locks (session and transaction)
	"pg_try_advisory_",       // advisory locks
	"pg_replication_origin_", // replication origins
	"pg_logical_slot_",       // logical decoding, which consumes changes
	"pg_stat_reset",          // statistics resets
	"dblink",                 // dblink, which can run SQL anywhere
	"pg_background_",         // pg_background, which runs SQL in a worker
	// tablefunc: the documentation has users declare their own C
	// wrappers around crosstab, such as crosstab_float_3_cols, which
	// run the query given to them just as crosstab does.
	"crosstab",
	"connectby",
	"pgr_",            // pgRouting, whose functions run an edges_sql query
	"run_command_on_", // Citus, which runs a command on other nodes
}

// The prefixes apply after a dot too (see CallsSideEffectingFunction),
// so a qualified table or column such as public.crosstab_report or
// r.pgr_id is taken for a call. That is deliberate: a one-argument
// crosstab wrapper, or a pgRouting function such as
// pgr_connectedComponents(edges_sql), runs its argument when called in
// field-selection notation, and exact names would miss both.

// sideEffectingSchemas are the schemas in which every function call is
// taken as a write: those of the replication and job-scheduling
// extensions, whose functions mostly reconfigure the cluster or run SQL
// later, aws_s3, whose query_export_to_s3 runs a query given as text
// and table_import_from_s3 writes, orafce's dbms_sql, which runs
// dynamic SQL, pg_repack's repack, whose functions rebuild tables and
// run the statements given to them, Citus's citus_internal, which holds
// its metadata functions and database_command, which runs a command
// given as text, and pgactive, a replication extension. A call
// qualified with one of these schemas is a write whatever the function
// is called.
var sideEffectingSchemas = map[string]bool{
	"spock":          true,
	"pglogical":      true,
	"cron":           true,
	"aws_s3":         true,
	"dbms_sql":       true,
	"repack":         true,
	"citus_internal": true,
	"pgactive":       true,
}

// sideEffectingFunctions is the union of the family lists, built once.
var sideEffectingFunctions = func() map[string]bool {
	names := make(map[string]bool)
	for _, family := range sideEffectingFunctionFamilies {
		for _, name := range family.names {
			names[name] = true
		}
	}
	return names
}()

// isSideEffectingFunctionName reports whether name, already folded to
// lower case, is a listed function or starts with a listed prefix.
func isSideEffectingFunctionName(name string) bool {
	if sideEffectingFunctions[name] {
		return true
	}
	for _, prefix := range sideEffectingFunctionPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// notFieldSelectable holds the names the lists above match that
// field-selection notation can never call, but that a query reads as a
// column or relation after a dot: pg_cron's cron.job table has a
// schedule column, whilst cron.schedule takes two arguments,
// pg_replication_origin_status is a catalog view that the
// pg_replication_origin_ prefix matches, and copy_data, a likely column
// name, is pg_repack's function of two arguments.
var notFieldSelectable = map[string]bool{
	"schedule":                     true,
	"pg_replication_origin_status": true,
	"copy_data":                    true,
}

// isFieldSelectedFunctionName reports whether name, already folded to
// lower case and written after a dot with no parenthesis following,
// calls a side-effecting function in field-selection notation.
func isFieldSelectedFunctionName(name string) bool {
	return !notFieldSelectable[name] && isSideEffectingFunctionName(name)
}

// callTokenKind is the kind of a token CallsSideEffectingFunction reads.
type callTokenKind int

const (
	// nameToken is an unquoted word or a quoted identifier.
	nameToken callTokenKind = iota
	// openParenToken is "(".
	openParenToken
	// closeParenToken is ")".
	closeParenToken
	// dotToken is ".".
	dotToken
	// commaToken is ",".
	commaToken
	// semicolonToken is ";".
	semicolonToken
	// typeCastToken is "::".
	typeCastToken
	// otherToken is any other operator, punctuation or literal.
	otherToken
)

// callToken is one token of a statement, as far as finding function
// calls needs: a name (folded to lower case, with a quoted identifier's
// quotes and escapes decoded), the punctuation that calls, qualified
// names and WITH lists are built from, and everything else. Whitespace
// and comments produce no token, so they are transparent between a
// name and its parenthesis, and between a dot and the name after it,
// as they are to PostgreSQL.
type callToken struct {
	kind callTokenKind
	text string
	// quoted is set for a quoted identifier, which is never a keyword.
	quoted bool
	// exact is the name as PostgreSQL resolves it: an unquoted word with
	// only ASCII letters folded to lower case, as the server folds it in
	// a multibyte encoding, and a quoted identifier exactly as written,
	// after decoding. text folds every letter, which can only make a
	// match against a list of names to refuse more likely, whilst exact
	// is what a list of names to allow must match.
	exact string
	// numeric is set for a word glued to the number before it, as in
	// 1pg_reload_conf, which PostgreSQL before 15 lexes as a number
	// followed by an identifier. Numbers themselves are otherToken
	// (see numberEnd), and every suffix of such a word is a candidate
	// name.
	numeric bool
	// glued is set on a number that an identifier character, $ or quote
	// follows directly, as in 1x'' or 1.e0union. PostgreSQL 15 and later
	// reject that as trailing junk, whilst earlier releases read the two
	// apart, in ways that differ between releases.
	glued bool
	// literal is set for a string constant in any of its forms, quoted
	// or dollar-quoted, which a type name may come before to make a
	// typed literal (date '2024-01-01').
	literal bool
	// number is set for a numeric constant.
	number bool
	// radix is set on a glued 0 that, with the word after it, makes a
	// hexadecimal, octal or binary integer as PostgreSQL 16 lexes one
	// (see radixIntegerEnd), that nothing else is glued to, and that no
	// opening parenthesis follows. Releases that do not read radix
	// integers lex 0xab( as 0 followed by the call xab(, so a radix
	// integer before a parenthesis is left unmarked, and a caller that
	// allows radix integers refuses it as a glued number whichever way
	// the server splits it.
	radix bool
}

// isKeyword reports whether tok is the unquoted word keyword, which is
// given in lower case.
func (tok callToken) isKeyword(keyword string) bool {
	return tok.kind == nameToken && !tok.quoted && tok.text == keyword
}

// CallsSideEffectingFunctionUnderAnyReading reports whether sql calls a
// side-effecting function under either reading of a plain '...'
// literal (see StringReadings). A caller that does not know the
// server's standard_conforming_strings setting uses it, because a call
// that one reading hides inside a literal is code under the other.
func CallsSideEffectingFunctionUnderAnyReading(sql string) bool {
	for _, reading := range StringReadings {
		if CallsSideEffectingFunction(sql, reading) {
			return true
		}
	}
	return false
}

// CallsSideEffectingFunction reports whether the code in sql, read under
// the given reading of a plain '...' literal, calls a side-effecting
// function. A call is either a name on the lists above, or any function
// qualified with a schema in sideEffectingSchemas, followed by an
// opening parenthesis; or a listed name written after a dot with no
// parenthesis, since PostgreSQL reads arg.func as func(arg) for any
// function of one argument (field-selection notation), so that
// (pid).pg_terminate_backend, and alias.pg_reload_conf where alias is a
// scalar FROM item, are calls too. The second form also matches a
// column or table that shares a listed name, such as t.nextval, which
// costs only a confirmation.
//
// Text inside string literals, dollar quotes and comments is never read
// as a name. A name is matched however it is written: in any case, with
// or without a schema, quoted, as a U&"..." identifier with Unicode
// escapes, and with whitespace or comments before its parenthesis or
// after its dot. A name followed by a parenthesis that the grammar
// never reads as a call is skipped (see namesThatAreNotCalls).
//
// It fails closed, reporting a call, when it cannot decode a U&"..."
// identifier or when the statement uses UESCAPE, which changes the
// escape character of such an identifier.
//
// A false result is not proof that sql only reads: this is a guardrail,
// and the monitored role's privileges are the security boundary (see
// the note at the top of this file).
func CallsSideEffectingFunction(sql string, reading StringReading) bool {
	tokens, ok := tokenizeForCalls(sql, reading)
	if !ok {
		return true
	}
	notCalls := namesThatAreNotCalls(tokens)
	for k, tok := range tokens {
		if tok.kind != nameToken {
			continue
		}
		if k+1 < len(tokens) && tokens[k+1].kind == openParenToken {
			if !notCalls[k] && callsWithParenthesis(tokens, k) {
				return true
			}
			continue
		}
		if k >= 1 && tokens[k-1].kind == dotToken &&
			isFieldSelectedFunctionName(tok.text) {
			return true
		}
	}
	return false
}

// callsWithParenthesis reports whether the name at tokens[k], which an
// opening parenthesis follows, calls a side-effecting function: it is
// qualified with a schema in sideEffectingSchemas, it is listed, or it
// is a word glued to a number with a listed suffix.
func callsWithParenthesis(tokens []callToken, k int) bool {
	tok := tokens[k]
	if k >= 2 && tokens[k-1].kind == dotToken &&
		tokens[k-2].kind == nameToken &&
		sideEffectingSchemas[tokens[k-2].text] {
		return true
	}
	if isSideEffectingFunctionName(tok.text) {
		return true
	}
	if tok.numeric {
		for i := 1; i < len(tok.text); i++ {
			if isSideEffectingFunctionName(tok.text[i:]) {
				return true
			}
		}
	}
	return false
}

// withListState is how far namesThatAreNotCalls has read into a WITH
// list of common table expressions at one parenthesis depth.
type withListState int

const (
	// noWithList: no WITH list is open at this depth.
	noWithList withListState = iota
	// expectCTEName: the next name is a common table expression's,
	// after WITH, WITH RECURSIVE or a comma that separates two of them.
	expectCTEName
	// inCTE: inside one common table expression's definition at this
	// depth, which holds no function call outside its parentheses.
	inCTE
)

// withListOpeners are the unquoted words after which WITH starts a
// list of common table expressions: the EXPLAIN forms. WITH also starts
// one at the start of a statement and after an opening parenthesis or
// a semicolon. Elsewhere it is part of another clause (WITH ORDINALITY,
// WITH TIME ZONE, WITH CHECK OPTION and so on) or a column label
// (SELECT 1 AS with), and opening a list there could hide a call after
// a later comma. AS is deliberately not an opener, because AS WITH may
// be a column label; CREATE TABLE ... AS WITH and the like lose only
// the CTE name skip, which costs a confirmation when that name is a
// listed function's.
var withListOpeners = map[string]bool{
	"explain": true, "analyze": true,
	"analyse": true, //nolint:misspell // PostgreSQL accepts ANALYSE
	"verbose": true,
}

// withListClosers are the unquoted words that start the statement a
// WITH list belongs to, and so end the list.
var withListClosers = map[string]bool{
	"select": true, "values": true, "table": true, "insert": true,
	"update": true, "delete": true, "merge": true,
}

// namesThatAreNotCalls marks the names that an opening parenthesis may
// follow but that PostgreSQL's grammar never reads as a function call,
// so that a listed name used there is not taken for one: a name directly
// after AS, which is an alias with a column list (AS t(a, b)) or a type
// with a modifier (CAST(x AS numeric(10))), and the name of a common
// table expression, which may take a column list (WITH t(a) AS (...)).
//
// A common table expression's name is the name that follows WITH, WITH
// RECURSIVE or a comma in the WITH list, at the WITH's parenthesis
// depth, and only when a definition follows it (see isCTEDefinitionAt);
// otherwise the list ends there and the name is checked like any other.
// The list stays open at that depth only through the tokens a
// definition holds there (names, commas, and the parentheses of a
// column list or a body), so a call after the list ends, such as one in
// an ORDER BY after a parenthesised main query, is never skipped.
func namesThatAreNotCalls(tokens []callToken) []bool {
	notCalls := make([]bool, len(tokens))
	w := withListTracker{lists: []withListState{noWithList}}
	for k, tok := range tokens {
		prev := callToken{kind: semicolonToken}
		if k > 0 {
			prev = tokens[k-1]
		}
		switch tok.kind {
		case nameToken:
			notCalls[k] = w.name(tokens, k, prev) || prev.isKeyword("as")
		case openParenToken:
			w.openParen(prev, k > 0 && notCalls[k-1])
		case closeParenToken:
			w.closeParen()
		case commaToken:
			w.comma()
		case semicolonToken:
			w.semicolon()
		default:
			w.set(noWithList)
		}
	}
	return notCalls
}

// withListTracker follows namesThatAreNotCalls through nested
// parentheses, holding the WITH list state at each depth.
type withListTracker struct {
	lists []withListState
	depth int
}

func (w *withListTracker) state() withListState { return w.lists[w.depth] }

func (w *withListTracker) set(s withListState) { w.lists[w.depth] = s }

// name updates the state for the name token at tokens[k] and reports
// whether the name is a common table expression's.
func (w *withListTracker) name(tokens []callToken, k int, prev callToken) bool {
	tok := tokens[k]
	state := w.state()
	switch {
	case state == expectCTEName && tok.isKeyword("recursive") &&
		prev.isKeyword("with"):
	case state == expectCTEName && isCTEDefinitionAt(tokens, k):
		w.set(inCTE)
		return true
	case state == expectCTEName:
		w.set(noWithList)
	case state == inCTE && !tok.quoted && withListClosers[tok.text]:
		w.set(noWithList)
	case tok.isKeyword("with") && opensWithList(prev):
		w.set(expectCTEName)
	}
	return false
}

// isCTEDefinitionAt reports whether the name at tokens[k] starts a
// common table expression's definition: an optional column list of
// names, then AS, an optional MATERIALIZED or NOT MATERIALIZED, and the
// opening parenthesis of the body. Nothing else may follow a CTE name,
// so a name the grammar reads any other way is never skipped.
func isCTEDefinitionAt(tokens []callToken, k int) bool {
	i := k + 1
	if i < len(tokens) && tokens[i].kind == openParenToken {
		i = skipColumnList(tokens, i+1)
		if i < 0 {
			return false
		}
	}
	if i >= len(tokens) || !tokens[i].isKeyword("as") {
		return false
	}
	i++
	if i < len(tokens) && tokens[i].isKeyword("not") {
		i++
		if i >= len(tokens) || !tokens[i].isKeyword("materialized") {
			return false
		}
	}
	if i < len(tokens) && tokens[i].isKeyword("materialized") {
		i++
	}
	return i < len(tokens) && tokens[i].kind == openParenToken
}

// skipColumnList reads a column list of names (not numbers) and commas from
// tokens[i], just after its opening parenthesis, and returns the index
// after its closing parenthesis, or -1 if anything else is found.
func skipColumnList(tokens []callToken, i int) int {
	for i < len(tokens) && ((tokens[i].kind == nameToken &&
		!tokens[i].numeric) || tokens[i].kind == commaToken) {
		i++
	}
	if i >= len(tokens) || tokens[i].kind != closeParenToken {
		return -1
	}
	return i + 1
}

// opensWithList reports whether a WITH after prev starts a list of
// common table expressions.
func opensWithList(prev callToken) bool {
	switch prev.kind {
	case openParenToken, semicolonToken:
		return true
	case nameToken:
		return !prev.quoted && withListOpeners[prev.text]
	default:
		return false
	}
}

// openParen updates the state for an opening parenthesis; prevNotCall
// is whether the name before it is one namesThatAreNotCalls skipped.
func (w *withListTracker) openParen(prev callToken, prevNotCall bool) {
	// Inside a definition, only a column list after the name or a body
	// after AS or MATERIALIZED opens a parenthesis.
	opensDefinition := prev.isKeyword("as") ||
		prev.isKeyword("materialized") ||
		(prev.kind == nameToken && prevNotCall)
	state := w.state()
	if state == expectCTEName || (state == inCTE && !opensDefinition) {
		w.set(noWithList)
	}
	w.depth++
	if w.depth == len(w.lists) {
		w.lists = append(w.lists, noWithList)
	}
	w.set(noWithList)
}

func (w *withListTracker) closeParen() {
	w.set(noWithList)
	if w.depth > 0 {
		w.depth--
	}
}

// comma moves from one common table expression to the next name, and
// ends anything else.
func (w *withListTracker) comma() {
	if w.state() == inCTE {
		w.set(expectCTEName)
	} else {
		w.set(noWithList)
	}
}

func (w *withListTracker) semicolon() {
	for d := range w.lists {
		w.lists[d] = noWithList
	}
	w.depth = 0
}

// tokenizeForCalls splits sql into the tokens CallsSideEffectingFunction
// reads, using the same lexer model as the rest of the classifier (see
// SkipNonCode). ok is false when the statement must be treated as a
// call without further reading: a U&"..." identifier that cannot be
// decoded, or a UESCAPE clause.
func tokenizeForCalls(sql string, reading StringReading) (tokens []callToken, ok bool) {
	i := 0
	for i < len(sql) {
		ch := sql[i]
		if IsSQLSpace(ch) {
			i++
			continue
		}

		if j := SkipNonCode(sql, i, reading); j != i {
			name, isIdent, decoded := quotedIdentifierAt(sql, i, j)
			switch {
			case isIdent && !decoded:
				return nil, false
			case isIdent:
				tokens = append(tokens, callToken{
					kind: nameToken, text: strings.ToLower(name),
					exact: name, quoted: true,
				})
			case isCommentStart(sql, i):
				// Comments are transparent, as whitespace is.
			default:
				tokens = append(tokens, callToken{kind: otherToken, literal: true})
			}
			i = j
			continue
		}

		if isDigit(ch) || (ch == '.' && i+1 < len(sql) && isDigit(sql[i+1])) {
			// A number, then any identifier characters that follow it,
			// which PostgreSQL before 15 lexes as a separate word: 1.e0union
			// is the number 1.e0 followed by UNION, and .5union is .5
			// followed by UNION. PostgreSQL 15 and later reject such
			// trailing junk, so reading it as a word is safe for both.
			numberStart := i
			i = numberEnd(sql, i)
			radixEnd := radixIntegerEnd(sql, numberStart)
			tokens = append(tokens, callToken{
				kind:   otherToken,
				number: true,
				glued:  i < len(sql) && gluesToNumber(sql[i]),
				radix: i == numberStart+1 && radixEnd > i && wordEnd(sql, i) == radixEnd &&
					(radixEnd == len(sql) || !gluesToNumber(sql[radixEnd])),
			})
			if i < len(sql) && (IsIdentChar(sql[i]) || sql[i] == '$') {
				start := i
				i = wordEnd(sql, i)
				word := strings.ToLower(sql[start:i])
				if word == "uescape" {
					return nil, false
				}
				// numeric marks a word glued to a number, every suffix
				// of which is a candidate name: a later release may lex
				// more of it as the number (0x1F, 1_000), and reading
				// too many candidates is the safe direction.
				tokens = append(tokens, callToken{
					kind: nameToken, text: word, exact: asciiLower(sql[start:i]),
					numeric: true,
				})
			}
			continue
		}

		if IsIdentChar(ch) {
			start := i
			i = wordEnd(sql, i)
			word := strings.ToLower(sql[start:i])
			if word == "uescape" {
				return nil, false
			}
			tokens = append(tokens, callToken{
				kind: nameToken, text: word, exact: asciiLower(sql[start:i]),
			})
			continue
		}

		if ch == ':' && i+1 < len(sql) && sql[i+1] == ':' {
			tokens = append(tokens, callToken{kind: typeCastToken})
			i += 2
			continue
		}

		tokens = append(tokens, callToken{kind: punctuationKind(ch), text: string(ch)})
		i++
	}
	// A radix integer's 0 is followed by its digits as a word, so the
	// token after that word is the one that would make it a call.
	for k := range tokens {
		if tokens[k].radix && k+2 < len(tokens) && tokens[k+2].kind == openParenToken {
			tokens[k].radix = false
		}
	}
	return tokens, true
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// gluesToNumber reports whether b, directly after a number, makes
// PostgreSQL 15 and later reject the number as trailing junk: an
// identifier character, $, or the quote that starts a literal or a
// quoted identifier.
func gluesToNumber(b byte) bool {
	return IsIdentChar(b) || b == '$' || b == '\'' || b == '"'
}

// asciiLower folds the ASCII letters of s to lower case and leaves every
// other byte alone, as PostgreSQL folds an unquoted identifier in a
// multibyte encoding.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// digitsEnd returns the index just past the run of digits starting at
// s[i], a digit, allowing the single underscores between two digits
// that PostgreSQL 16 accepts as digit separators (1_000). An underscore
// that no digit follows ends the run, so 1_x is a number glued to a
// word.
func digitsEnd(s string, i int) int {
	for i < len(s) {
		switch {
		case isDigit(s[i]):
			i++
		case s[i] == '_' && i > 0 && isDigit(s[i-1]) &&
			i+1 < len(s) && isDigit(s[i+1]):
			i++
		default:
			return i
		}
	}
	return i
}

// wordEnd returns the index just past the unquoted word starting at
// s[i]: identifier characters and $, as in PostgreSQL's ident_cont.
func wordEnd(s string, i int) int {
	for i < len(s) && (IsIdentChar(s[i]) || s[i] == '$') {
		i++
	}
	return i
}

// numberEnd returns the index just past the numeric literal starting at
// s[i], a digit or a dot before a digit, following the integer, decimal
// and real rules of PostgreSQL's lexer: digits, an optional dot and
// digits (but not a dot that another dot follows, which is decimalfail
// in scan.l), then an optional exponent of E, an optional sign and at
// least one digit. An E that no digit follows is not part of the number
// (realfail in scan.l). Each run of digits may hold PostgreSQL 16's
// digit separators (see digitsEnd). Hexadecimal, octal and binary
// integers (0x1F) are not modeled here: they read as 0 glued to a word,
// which radixIntegerEnd recognizes for a caller that allows them.
func numberEnd(s string, i int) int {
	i = digitsEnd(s, i)
	if i < len(s) && s[i] == '.' && (i+1 >= len(s) || s[i+1] != '.') {
		i = digitsEnd(s, i+1)
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < len(s) && isDigit(s[j]) {
			i = digitsEnd(s, j)
		}
	}
	return i
}

// radixIntegerEnd returns the index just past the hexadecimal, octal or
// binary integer starting at s[i], as PostgreSQL 16's lexer reads one
// (hexinteger, octinteger and bininteger in scan.l): 0, then x, o or b
// in either case, then digits of that base, each of which may follow a
// single underscore (0x_1F). It returns i when none starts there, as
// for 0x or 0b2. Releases before 16 read 0x1F as 0 followed by the word
// x1F, which no predicate can hold, so the two readings differ only in
// whether the server raises a syntax error.
func radixIntegerEnd(s string, i int) int {
	if i+1 >= len(s) || s[i] != '0' {
		return i
	}
	var inBase func(byte) bool
	switch s[i+1] {
	case 'x', 'X':
		inBase = func(b byte) bool {
			return isDigit(b) || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
		}
	case 'o', 'O':
		inBase = func(b byte) bool { return b >= '0' && b <= '7' }
	case 'b', 'B':
		inBase = func(b byte) bool { return b == '0' || b == '1' }
	default:
		return i
	}
	end := i
	for j := i + 2; ; {
		if j < len(s) && s[j] == '_' {
			j++
		}
		if j >= len(s) || !inBase(s[j]) {
			return end
		}
		j++
		end = j
	}
}

// punctuationKind is the token kind of the single character ch, which
// starts no name, literal or comment.
func punctuationKind(ch byte) callTokenKind {
	switch ch {
	case '(':
		return openParenToken
	case ')':
		return closeParenToken
	case '.':
		return dotToken
	case ',':
		return commaToken
	case ';':
		return semicolonToken
	default:
		return otherToken
	}
}

// isCommentStart reports whether a line or block comment starts at s[i].
func isCommentStart(s string, i int) bool {
	return i+1 < len(s) &&
		((s[i] == '-' && s[i+1] == '-') || (s[i] == '/' && s[i+1] == '*'))
}

// quotedIdentifierAt reports whether the non-code region s[i:end] that
// SkipNonCode found is a quoted identifier, "..." or U&"...", and if so
// returns its name as written, after decoding. decoded is false when a
// U&"..." identifier holds an escape that cannot be decoded.
func quotedIdentifierAt(s string, i, end int) (name string, isIdent, decoded bool) {
	unicode := false
	switch {
	case s[i] == '"':
	case !ContinuesIdentifier(s, i):
		length, kind := literalPrefix(s, i)
		if length == 0 || kind != quotedIdentifier {
			return "", false, false
		}
		unicode = true
		i += length
	default:
		return "", false, false
	}

	body := s[i+1 : end]
	body = strings.TrimSuffix(body, `"`)
	body = strings.ReplaceAll(body, `""`, `"`)
	if unicode {
		var ok bool
		body, ok = decodeUnicodeEscapes(body)
		if !ok {
			return "", true, false
		}
	}
	return body, true, true
}

// decodeUnicodeEscapes decodes the escapes of a U&"..." identifier body
// with the default escape character, the backslash: \\ is a backslash,
// \XXXX is a code point given as four hex digits and \+XXXXXX one given
// as six. ok is false for any other use of the backslash, an invalid
// code point, or a surrogate, all of which PostgreSQL rejects or decodes
// in ways not worth modeling here.
func decodeUnicodeEscapes(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			i++
			continue
		}
		var digits int
		switch {
		case i+1 < len(s) && s[i+1] == '\\':
			b.WriteByte('\\')
			i += 2
			continue
		case i+1 < len(s) && s[i+1] == '+':
			digits = 6
			i += 2
		default:
			digits = 4
			i++
		}
		if i+digits > len(s) {
			return "", false
		}
		code, err := strconv.ParseUint(s[i:i+digits], 16, 32)
		if err != nil || code == 0 || code > 0x10FFFF ||
			(code >= 0xD800 && code <= 0xDFFF) {
			return "", false
		}
		b.WriteRune(rune(code))
		i += digits
	}
	return b.String(), true
}
