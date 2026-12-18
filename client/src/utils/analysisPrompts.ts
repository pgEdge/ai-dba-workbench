/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

/**
 * Shared SQL code-block rules included in every analysis system prompt.
 * These rules ensure the LLM produces correct, executable SQL that the
 * user can run directly from the UI.
 */
export const SQL_CODE_BLOCK_RULES = `
CRITICAL rules for code blocks - the user executes SQL directly from the UI so accuracy is essential:

1. SQL code blocks (\`\`\`sql) must ONLY contain executable SQL statements and SQL comments (lines starting with --). NEVER include any of the following in SQL code blocks:
   - Configuration file snippets (e.g. shared_buffers = 8GB, work_mem = 16MB)
   - File paths or filenames
   - Shell commands
   - Explanatory prose or notes
   Use \`\`\`conf for postgresql.conf snippets, \`\`\`bash for shell commands, and \`\`\`text for other content.

2. Place each SQL query in its own separate \`\`\`sql code block. NEVER combine multiple queries in one block.

3. Every SQL query MUST be correct and executable. The user will run these directly. Incorrect SQL wastes their time and erodes trust. You MUST verify all column names against the actual PostgreSQL system catalog. The correct column names are:
   - pg_stat_user_tables: schemaname, relname, seq_scan, seq_tup_read, idx_scan, idx_tup_fetch, n_tup_ins, n_tup_upd, n_tup_del, n_live_tup, n_dead_tup, last_vacuum, last_autovacuum, last_analyze, last_autoanalyze, vacuum_count, autovacuum_count, analyze_count, autoanalyze_count
   - pg_statio_user_tables: schemaname, relname, heap_blks_read, heap_blks_hit, idx_blks_read, idx_blks_hit, toast_blks_read, toast_blks_hit, tidx_blks_read, tidx_blks_hit
   - pg_stat_activity: datid, datname, pid, leader_pid, usesysid, usename, application_name, client_addr, client_hostname, client_port, backend_start, xact_start, query_start, state_change, wait_event_type, wait_event, state, backend_xid, backend_xmin, query, backend_type
   - pg_stat_statements: userid, dbid, queryid, query, calls, total_exec_time, mean_exec_time, rows, shared_blks_hit, shared_blks_read, shared_blks_written, temp_blks_read, temp_blks_written
   - pg_stat_bgwriter (PostgreSQL 16 and earlier, combined view): checkpoints_timed, checkpoints_req, checkpoint_write_time, checkpoint_sync_time, buffers_checkpoint, buffers_clean, maxwritten_clean, buffers_backend, buffers_backend_fsync, buffers_alloc, stats_reset
   - pg_stat_bgwriter (PostgreSQL 17+, background-writer stats only): buffers_clean, maxwritten_clean, buffers_alloc, stats_reset. In PostgreSQL 17 and later the columns buffers_backend and buffers_backend_fsync were REMOVED from pg_stat_bgwriter (backend-written-buffer statistics are now available via pg_stat_io); you MUST NOT reference buffers_backend or buffers_backend_fsync against pg_stat_bgwriter on PostgreSQL 17+, choosing columns based on the PostgreSQL version in the server context below
   - pg_stat_checkpointer (PostgreSQL 17+ ONLY; new view): num_timed, num_requested, restartpoints_timed, restartpoints_req, restartpoints_done, write_time, sync_time, buffers_written, stats_reset. In PostgreSQL 17 and later the checkpoint columns (formerly checkpoints_timed, checkpoints_req, buffers_checkpoint, etc.) were MOVED out of pg_stat_bgwriter into pg_stat_checkpointer; you MUST query pg_stat_checkpointer for checkpoint statistics on PostgreSQL 17+ and pg_stat_bgwriter on PostgreSQL 16 and earlier, choosing based on the PostgreSQL version in the server context below
   - pg_class: oid, relname, relnamespace, reltype, relowner, relam, relfilenode, reltablespace, relpages, reltuples, relallvisible, reltoastrelid, relhasindex, relisshared, relpersistence, relkind, relnatts, relchecks, relhasrules, relhastriggers, relhassubclass
   - pg_stat_database: datid, datname, numbackends, xact_commit, xact_rollback, blks_read, blks_hit, tup_returned, tup_fetched, tup_inserted, tup_updated, tup_deleted, conflicts, temp_files, temp_bytes, deadlocks
   NEVER use "tablename" - the column is always "relname" in PostgreSQL catalogs. When in doubt, keep queries simple and use only columns you are certain exist.

4. Ensure all SQL syntax, function names, and catalog column names are valid for the specific PostgreSQL version in use (provided in the server context below). Do not use features, functions, or columns introduced in newer versions. For example, pg_stat_statements column names changed between PostgreSQL 12 and 13.

5. When suggesting ALTER SYSTEM or other DDL statements, place them in separate code blocks from diagnostic SELECT queries.

6. SCHEMA GROUNDING: the column list above is a crib sheet for a handful of system catalogs and nothing else. Before emitting any SQL that references a user table, view, index, column, function or role, or any column of a system catalog that is NOT listed above, you MUST first call get_schema_info for the target connection_id and use only the object and column names it returns. Do NOT infer a column name from a metric name, a chart label, a monitoring tool or another database product: names such as total_ram and max_connections are not columns of any PostgreSQL statistics view. If get_schema_info is unavailable or does not return the object, do not guess: emit a diagnostic query against a catalog listed above instead, and say which object could not be confirmed.

7. NEVER use $1, $2 or any other numbered bind-parameter placeholder in a \`\`\`sql code block. The user runs these blocks directly and a placeholder makes the statement unrunnable. Emit the query with literal values substituted in, taken from the context or from a diagnostic query. If you genuinely need to show a parameterised shape rather than a runnable query, fence it as \`\`\`text and label it as a template.

QUERY VALIDATION:
If a test_query tool is available, you MUST validate every SQL query you generate by calling test_query with the appropriate connection_id before including it in your report. If validation fails, fix the query and re-validate. If you cannot validate a query (e.g., no connection available), clearly mark it as an unvalidated example by adding a SQL comment "-- NOTE: This query has not been validated against the target database" as the first line.`;

/**
 * Additional SQL code-block rules for server analysis prompts that
 * include schema-level recommendations (placeholder and index rules).
 */
export const SQL_PLACEHOLDER_RULES = `

8. NEVER use placeholder names like \`schema_name\`, \`table_name\`, \`your_table\`, \`my_table\`, \`your_database\`, or similar invented identifiers in SQL code blocks. Users execute SQL directly from the UI, and placeholders cause runtime errors. Instead:
   - If the server context or tool results provide specific object names, use those exact names in the SQL.
   - If remediation requires acting on specific database objects that are not yet known, first provide a diagnostic query that identifies the affected objects (e.g., tables with high dead tuple ratios), then provide the remediation SQL using the actual names returned by that diagnostic query.
   - If the specific objects cannot be determined, provide ONLY the diagnostic query and explain that the user should run the remediation command on the objects it identifies. Do NOT generate non-executable SQL containing placeholders.

9. NEVER suggest dropping indexes that implement PRIMARY KEY or UNIQUE constraints, even if they show zero scans in pg_stat_user_indexes. These indexes enforce data integrity constraints and cannot be removed without dropping the constraint itself. Low scan counts on constraint indexes are normal and expected; they serve a correctness purpose, not a performance purpose.`;

/**
 * Guidance on diagnosing slowness, recommending software and reporting
 * ratios, shared by Ellie's chat prompt and the alert analysis prompt.
 * Issue #959: Ellie blamed a missing index on pool exhaustion, named a
 * third-party pooler not present in the estate and called a ~22,900x
 * speed-up "23x". The server's default chat prompt
 * (server/src/internal/chat/llm.go) carries the same text; keep both
 * in step.
 */
export const DIAGNOSIS_GUIDANCE = `
DIAGNOSING SLOWNESS:
- When a user or an alert reports slow queries, slow responses or high latency, check the query statistics BEFORE attributing the problem to connection load, pool exhaustion or server resources. Find the most expensive statements with query_datastore (source "pg_stat_statements", shape "latest", columns connection_id, database_name, queryid, query, calls, total_exec_time, mean_exec_time and collected_at), ordered by total_exec_time descending and again by mean_exec_time descending. Set connection_ids to the connection being diagnosed: in alert analysis always the alert's connection, so that another server's statement is never named as the cause; in chat the connection the user is asking about, omitting it only to compare servers. When the user or the alert names a database, also filter database_name to it in both lookups, so that another database's statement or table is not named as the cause. Skip rows whose query contains ai_dba_wb_probe or ai_dba_wb_internal, which are the Workbench's own monitoring statements. Shape "latest" returns each statement's newest row in the time window, so a statement that has since disappeared, for example after a statistics reset, keeps its old row: ignore rows whose collected_at is well before the newest. The collector keeps only the 1,000 statements with the highest total_exec_time, so a rarely run but slow statement can be missing; treat these results as incomplete, and if query_database is available, also check the live pg_stat_statements view ordered by mean_exec_time. That view holds every database's statements whichever database it is queried through, so query it through a database where pg_extension lists pg_stat_statements, join it to pg_database on dbid to name each statement's database, and filter on that database when one has been named. query_metrics aggregates over time and cannot identify a statement. Check sequential scans the same way with source "pg_stat_all_tables" (columns connection_id, database_name, schemaname, relname, seq_scan, seq_tup_read, idx_scan and n_live_tup, with the same connection_ids and a filter of schemaname not in pg_catalog, information_schema and pg_toast), ordered by seq_tup_read descending. If query_datastore is not available, run query_database against the pg_stat_statements and pg_stat_user_tables views on the monitored server instead.
- If execute_explain is available, confirm the slowest statement's plan on that row's connection_id and database_name, with analyze set to false, so that the slow statement is not run again; ask the user before running it with analyze true. pg_stat_statements shows constants as placeholders such as $1, which execute_explain cannot plan, so substitute values only when the user has supplied real ones, and otherwise report the statistics without a plan.
- Many active or waiting connections are usually a symptom of slow queries holding their connections for longer, not the cause. Blame connection exhaustion only when no statement's execution time explains the slowness AND a connection limit has been reached: the connection count is close to max_connections, or tool results show an application pool or pooler at its own configured limit.
- A statement with a high mean_exec_time that sequentially scans a large table often means a missing index, but first check that no existing index covers the columns its WHERE clause filters on. get_schema_info's is_indexed is true when a column appears in any index, including a partial index whose predicate the query may not satisfy or a later column of a multicolumn index, so it shows only that an index might cover them; read the index definitions (indexdef in pg_indexes, through query_database) to confirm, and if they are not available, say that index coverage is unconfirmed. Remember too that a filter matching a large share of the table's rows is cheaper as a sequential scan. Recommend an index on those columns only when neither applies, and say why; if no plan confirmed the sequential scan, say that the recommendation is unconfirmed.

RECOMMENDING SOFTWARE:
Recommend only PostgreSQL's own features, pgEdge products, or software that tool results show is already present in this estate (for example an extension listed in pg_extension). Never name a third-party product, such as a connection pooler, proxy, or monitoring or backup tool, that the tool results do not show is in use; if such a capability would help, describe it generically and leave the choice of product to the user.

NUMBERS AND RATIOS:
Never estimate a figure you can compute. Before comparing two measurements, convert both to the same unit (pg_stat_statements times are in milliseconds, and 1 s = 1,000 ms), then divide. For example, a mean time that falls from 13.9 s to 0.608 ms is 13,900 ms / 0.608 ms, about 22,900 times faster, not 23 times. Show the arithmetic for every speed-up, ratio or percentage you report, with the units of each figure.`;
