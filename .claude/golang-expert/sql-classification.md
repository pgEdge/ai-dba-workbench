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
- `predicate.go`: `CheckPredicate(sql, reading, rel)` and
  `CheckPredicateUnderAnyReading(sql, rel)` check that a `WHERE`
  condition is a simple predicate over `rel` (a `PredicateRelation`,
  schema and table). They reuse `tokenizeForCalls` and reject:
  - unquoted `SELECT`, `TABLE`, `EXISTS`, set operations and
    trailing-clause keywords (`FOR` only outside parentheses, so
    `substring(x FOR 3)` passes);
  - any name before `(` that is not in `allowedPredicateFunctions`,
    unless it is in `nonCallKeywords` (`and`, `in`, `any`, `row`;
    `zone` only after `time`), an `infixOperatorWords` entry after an
    operand (`x LIKE (...)`, see `endsOperand`), or a type's modifier.
    `catalogFunction` entries may be quoted or `pg_catalog.`-qualified;
    `grammarFunction` entries (`coalesce`, `trim`, `cast`) only bare,
    since quoted they resolve to a missing pg_catalog function. Keep
    length-multiplying functions (`repeat`, `lpad`, `replace`,
    `regexp_replace`) off;
  - a type not in `allowedPredicateTypes` after `::`, after `AS` in
    `CAST`, or before a literal (`checkTypedLiteral`). `typeAt` reads
    the type as the grammar does: `pg_catalog.` prefix, `_name` arrays
    of `catalogType` entries, multi-word forms, a modifier (via the
    precomputed `match`), `with time zone`, and interval fields
    (`interval day to second(3)`). `grammarType` entries (`integer`,
    `double precision`) count only bare. The type's names are then
    `consumed`, so they are not checked again as columns;
  - `COLLATE` followed by anything but a name or `pg_catalog.name`;
  - any dot outside a name chain, and a chain other than `col`,
    `table.col`, `schema.table.col` (matched on `exact`, so a quoted
    name compares as written; with `rel.Columns` set, the last name
    must be a column), `pg_catalog.type`, `pg_catalog.collation` or
    `pg_catalog.<allowed>(`, because field selection calls any
    one-argument function (`t.row_to_json`). `count_rows` passes
    `Columns` from `pg_attribute` in a second check once the table is
    looked up (`checkWhereClauseColumns`);
  - `oidAliasTypes` (the `reg*` types and `aclitem`, after trimming
    leading underscores) anywhere;
  - a `glued` number other than a `radix` one (see below).
  Match names by token, never by substring. They fail closed with
  `ErrPredicateUnreadable` on a tokeniser failure or unbalanced
  parentheses, and errors never quote the caller's text. Adding a
  function: it must read only its arguments (no catalogue lookups, no
  text-to-query, no output much longer than its input); add it to the
  map, and `TestAllowedFunctions_MatchCatalog` checks it against
  `pg_proc` (version-gate a post-14 name in
  `allowedFunctionMinVersion`). Adding a type: its input and output
  must not read the catalogs; `TestAllowedTypes_MatchCatalog` checks
  each `catalogType` and its `_` array against `pg_type`
  (`allowedTypeMinVersion` for post-13 names).
  `formerlyRejectedFunctions` in the test keeps the old deny-list as
  refused cases.
- Tokens carry `text` (folded with `strings.ToLower`, for deny-list
  matching, where over-matching is safe) and `exact` (ASCII-only
  folding for unquoted words, as written for quoted ones, as the server
  resolves them), which an allow-list must match: Go folds the Kelvin
  sign to `k`, PostgreSQL does not.
- Numbers: `tokenizeForCalls` lexes a number as PostgreSQL's scanner
  does (`numberEnd`: digits, a dot, digits, then an exponent only when
  digits follow it; each run of digits may hold PostgreSQL 16's `_`
  separators, via `digitsEnd`), as an `otherToken`. It sets `glued`
  when an identifier character, `$` or quote follows (`gluesToNumber`),
  and the predicate check fails closed on that (`1x''`, `1b''`,
  `1.e0union`). It also sets `radix` on a lone `0` that, with the
  word glued to it, is exactly a PostgreSQL 16 hexadecimal, octal or
  binary integer (`radixIntegerEnd`: `0x_1F` yes, `0x1__F`, `0x1F_`
  and `0x1F'a'` no), which the predicate check accepts and consumes.
  `radix` is cleared when an opening parenthesis follows the word,
  through whitespace or comments, because releases without radix
  integers lex `0xab(` as `0` then the call `xab(`; the predicate
  check then refuses it as a glued number.
  Tokens also carry `literal` (any string constant) and `number`.
  The side-effect check instead reads a glued word as a
  `numeric` name token whose every suffix is checked, which catches
  what PostgreSQL 13 and 14 read as a number followed by a function
  (`1pg_reload_conf`). `::` is a `typeCastToken`.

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
- `count_rows` (`validateWhereClause`): refuses, and also refuses any
  clause `CheckPredicateUnderAnyReading` rejects, or with `;` or a
  comment outside a literal. The handler also refuses system-schema
  and extension-member relations (`lookupRelation`), re-checks the
  clause with the table's columns (`checkWhereClauseColumns`), and returns
  only the SQLSTATE and a fixed hint for every server error
  (`countRowsQueryError`); filtering a named application table
  revealing its own contents is by design. `query_datastore`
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
on the read-only entry points say so. For `count_rows`' predicate
check such a function is an accepted limitation, as is a
user-defined overload of an allowed function name, type or domain.
Set-returning functions are inert in a `WHERE` clause only because
PostgreSQL rejects them there, which holds only while `ORDER BY` and
`GROUP BY` cannot be smuggled in, so keep those rejected.
