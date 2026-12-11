/*-----------------------------------------------------------
 *
 * pgEdge AI DBA Workbench - SQL Read/Write Classification
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-----------------------------------------------------------
 */

# Classifying User SQL as a Read or a Write

Several server paths run SQL that a user or an LLM supplies, and each
must decide whether a statement only reads. A first-keyword check is
not enough: `SELECT pg_terminate_backend(...)`, `SELECT set_config(...)`
and `SELECT nextval(...)` start with `SELECT` but change server state,
and most of them work inside a read-only transaction (issue #646).

## The Shared Package

`server/src/internal/sqllex` holds the one lexer and side-effect check;
do not copy either into another package.

- `lexer.go`: string, quoted-identifier, dollar-quote and comment
  skipping (`SkipNonCode`, `MaskNonCode`, `SkipQuoted`), identifier
  helpers, and `StringReading` for the two ways a server may read
  `'...\'...'` (`standard_conforming_strings` on or off). A `--`
  comment ends at `\n` or `\r`, as in PostgreSQL (`IsSQLNewline`).
- `statements.go`: `SplitStatements`, `FirstKeyword`,
  `StripLeadingComments`, `HasOnlyComments` and `PlainExplainPrefix`.
  Both `api` and `tools` split and read first keywords through these;
  do not write another splitter or comment skipper.
- `classify.go`: `ClassifyReadStatement(sql, allowed...)`, the one
  statement guard for tools that run user SQL. It refuses, in order:
  input that splits into more than one statement under either
  `StringReading` (a trailing semicolon and comments after it do not
  count); a first keyword (`FirstKeyword`, so leading comments are
  skipped) outside the caller's upper-case `allowed` set, including no
  keyword at all; and a `WITH` statement whose code, masked with
  `MaskNonCode` under each reading, holds INSERT, UPDATE, DELETE, MERGE,
  DROP, ALTER, TRUNCATE or CREATE as a whole word. It returns a
  `Refusal` and the keyword, and leaves message wording and the
  side-effect check to the caller. The word check is lexical, so an
  unquoted column named `update` in a `WITH` query is refused too.
- `side_effects.go`: `CallsSideEffectingFunction(sql, reading)` and
  `CallsSideEffectingFunctionUnderAnyReading(sql)`. Matching ignores
  case, `pg_catalog.` or other schema qualification, double-quoted and
  `U&"..."` names, and whitespace or comments before `(`; names inside
  literals and comments do not match. Field selection is a call too:
  PostgreSQL reads `arg.func` as `func(arg)`, so a listed name after a
  `.` with no `(` matches (`(pid).pg_terminate_backend`,
  `alias.pg_reload_conf`), which also makes a column such as `t.nextval`
  a write. `notFieldSelectable` exempts listed names that are real
  column or catalog relation names (`schedule`,
  `pg_replication_origin_status`); a database test fails when a
  `pg_catalog` or `information_schema` relation or column name matches.
  `namesThatAreNotCalls` skips a name before `(` that the grammar never
  calls: the name after `AS` (alias column list, type modifier) and a
  CTE name, tracked per parenthesis depth so that a list ends at the
  first token a definition cannot hold there, which keeps `WITH a AS
  (...) (SELECT 1) ORDER BY 1, nextval('s')` a write. A name counts as a
  CTE name only when `[ (cols) ] AS [[NOT] MATERIALIZED] (` follows it
  (`isCTEDefinitionAt`), and `AS` is not a WITH opener, because `SELECT
  1 AS with FROM t, pg_terminate_backend(1)` is a column label followed
  by a call. The function lists come from the PostgreSQL, Spock,
  pg_cron, pglogical, pg_background, tablefunc and pgTAP documentation
  and install scripts. A database test checks the "core" family against
  `pg_proc`, skipping names in `coreFunctionMinVersion` that are newer
  than the server under test; add an entry there for any core name added
  after PostgreSQL 14. Any function that runs SQL given as text must be
  listed, because `dblink_exec` inside the string commits through its
  own session: `query_to_xml`, `ts_stat` and the like (core), and
  tablefunc's `crosstab*` and `connectby*` (prefixes, so user C wrappers
  such as `crosstab_float_3_cols` match), xml2's `xpath_table`, pgTAP's
  test functions and underscore helpers that run text (by name, from the
  1.3.4 install script; `cmp_ok` pastes its operator into `EXECUTE`),
  pgRouting's `pgr_` and Citus's `run_command_on_` (prefixes), Citus's
  other text-running functions (`master_run_on_worker`,
  `master_modify_multiple_shards`, the `worker_apply_*` and
  `worker_*_partition_*` helpers, intermediate results and the like),
  pg_repack's `repack_apply` and `copy_data` (both C functions that run
  SQL through SPI; `copy_data` is only on pg_repack's master branch so
  far), PostGIS raster's `_add_raster_constraint`, pg_ivm's
  `create_immv` and `restore_immv`, oracle_fdw's `oracle_execute` and
  pgactive's `pgactive_replicate_ddl_command` (by name), and the
  `aws_s3`, orafce `dbms_sql`, `repack`, `citus_internal` and `pgactive`
  schemas (every call qualified with them). Prefixes apply after a dot
  too, so `public.crosstab_report` counts as a write: deliberate, since
  one-argument wrappers and `pgr_` functions run their argument in
  field-selection notation. Third-party
  statistics resets (pg_stat_monitor, pg_qualstats, pg_stat_kcache,
  pg_wait_sampling) are listed by name. The `TestTablefunc_`,
  `TestXml2_` and `TestPgTAP_WritesThroughReadOnlyTransaction` tests
  check their family's names against `pg_proc` and prove the write and
  the classification when the extension and dblink can be installed;
  pgTAP always errors in a read-only transaction, after dblink has
  written, so that test sets `mayBeRejected`. Other non-core families
  are not checked against `pg_proc`.

## Prefixing EXPLAIN

Never build `"EXPLAIN " + userSQL`: a statement that starts with
`ANALYZE`, `VERBOSE` or `(ANALYZE)` turns that into an EXPLAIN ANALYZE
that runs it. Use `sqllex.PlainExplainPrefix` (`EXPLAIN (COSTS TRUE) `)
or another closed option list (`execute_explain`'s
`buildExplainCommand` always includes `COSTS TRUE`), after which those
are a syntax error.

Use `CallsSideEffectingFunctionUnderAnyReading` unless the caller
already knows the session's string reading; it fails closed.

## Callers

- `api.isReadOnlyStatement` (`query_handlers.go`): a side-effecting
  call makes the statement a write, so it needs write access and the
  confirmation prompt.
- `tools.queryDatabaseGuardError` (`sql_helpers.go`):
  `ClassifyReadStatement` with SELECT, SHOW, VALUES, TABLE, EXPLAIN and
  WITH, then the side-effect check under any reading; `isSelectQuery`
  is "no refusal". `query_database`, which is read-only for every
  caller (#663), refuses before resolving a connection, so the guard
  does not depend on the pgx exec mode (the extended protocol's
  one-command rule) or the read-only transaction, and
  `injectLimitOffset` injects no `LIMIT` into a refused statement.
  Nor does it for `SHOW`, which rejects one, or `EXPLAIN`, where one
  would change the plan (`isPagedInGo`); `query_database` pages both in
  Go (`readCapWithOffset`, `skipRows`).
- `tools.explainGuardError` (`execute_explain.go`):
  `ClassifyReadStatement` with SELECT, WITH, VALUES and TABLE; the
  handler then refuses a side-effecting call only when `analyze` is
  true, since plain EXPLAIN only plans.
- `test_query`: refuses when the statement, or any statement in it,
  does not start with a keyword EXPLAIN only plans (`explainOnlyPlans`),
  as a second guard behind `PlainExplainPrefix`.
- `count_rows` (`validateWhereClause`): refuses. `query_datastore`
  takes no SQL since #566, so it needs no check.

Any new path that classifies user SQL by its first keyword must use
`ClassifyReadStatement` or `SplitStatements`, and must also call the
side-effect check.

## Limits

A user-defined function, view, operator or cast that calls one of
these functions internally is not detected; only the database knows
what it does. The checks are guardrails, not a security boundary (SQL
built at runtime by PL/pgSQL `EXECUTE` is invisible to them); the
monitored role's privileges are the real control, and code comments
on the read-only entry points say so.
