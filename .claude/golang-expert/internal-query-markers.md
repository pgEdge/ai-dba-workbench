/*-----------------------------------------------------------
 *
 * pgEdge AI DBA Workbench - Internal Query Markers
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-----------------------------------------------------------
 */

# Marking Workbench-Internal SQL

The Top Queries panel reads `metrics.pg_stat_statements`, which holds
instance-wide activity for a monitored server. The Workbench's own
datastore usually lives on that same PostgreSQL instance, so its
overhead lands in the same view as the user's workload. Two markers
distinguish Workbench traffic, and the panel's "Hide monitoring
queries" toggle filters on both.

## The Two Markers

The collector wraps every read-only probe query that runs against a
monitored database with a synthetic column alias:

- `ai_dba_wb_probe`, injected by `WrapQuery` in
  `collector/src/probes/base.go`.

The statements the collector and the alerter run against the
Workbench's own datastore carry an in-statement comment instead,
because those statements are inserts, deletes, DDL, and multi-column
reads whose shape must not change:

- `ai_dba_wb_internal`, injected by `Tag` in `pkg/sqlmarker`.

The server filters on both in `excludeWorkbenchQueriesClause` in
`server/src/internal/api/perf_summary_handlers.go`. That clause is a
compile-time constant built from `sqlmarker.Marker` and
`sqlmarker.ProbeAlias`; both values live in `pkg/sqlmarker`, which the
collector, server and alerter all import.

The filter is deliberately per-statement. Excluding the whole datastore
database was rejected: users legitimately run other tools against that
database and expect to see them in the panel.

## Marker Placement Is Not Negotiable

PostgreSQL does not preserve a comment in every position when it
normalises a statement for `pg_stat_statements`. Measured on
PostgreSQL 18:

| Placement                          | Survives? |
|------------------------------------|-----------|
| `/* m */ INSERT INTO t ...`        | No        |
| `INSERT /* m */ INTO t ...`        | Yes       |
| `INSERT INTO t VALUES (1) /* m */` | Yes       |
| `INSERT INTO t VALUES (1); -- m`   | No        |

`sqlmarker.Tag` therefore inserts the comment immediately after the
leading keyword token. Never "tidy" the marker to the front of the
string; it will be stripped and the filter will silently stop working.
`Tag` is idempotent, tolerates leading whitespace and newlines, and
returns its input unchanged when there is no leading alphabetic
keyword (a parenthesised sub-select, or SQL already prefixed with a
comment). It treats SQL as already tagged only when the comment sits
straight after the leading keyword; the marker anywhere else (a user
query's trailing comment or string literal inside an `EXPLAIN`) does
not stop it tagging.

## Where the Tagging Lives

Every recurring query the collector issues must carry a marker.
`TestCollectorSQLIsTagged` in
`collector/src/sql_marker_coverage_test.go` checks the SQL-bearing calls
described below, subject to the limitations that follow; it does not
inspect calls that carry no SQL argument, such as `Begin` and `Commit`.
The test parses the collector's non-test source and fails on any
`Query`, `QueryRow`, `Exec`, `Prepare` or `Batch.Queue` call whose SQL
argument it cannot trace back to `sqlmarker.Tag` or `probes.WrapQuery`
(matched by package qualifier, so another package's `Tag`, or a local
that shadows the package or function name, does not count; where `Tag`'s
argument is a string literal, the test runs `Tag` on it and requires the
marker in the result, since `Tag` leaves SQL that does not start with a
keyword unchanged), following a local variable through its declaring
assignment, a package-level variable through its declaration, and a
package-level builder function through every one of its `return`
statements. A function parameter, a string concatenation or a bare
literal fails. A non-literal argument to `Tag` is taken on trust, so the
test cannot rule out a `Tag` call on SQL that begins with a comment,
which `Tag` returns unmarked. `TestSQLMarkerScanner_Classification` pins
the scanner's own verdicts so that it cannot quietly become a no-op.

The scanner exempts four files in `collector/src/database/`, listed in
`untaggedSQLExemptFiles`: `schema.go` (one-off migrations) and the
three ColdFront setup files `coldfront_schema.go`, `coldfront_check.go`
and `coldfront_insert.go`. Add a file there only for statements that
run once per startup or upgrade, never for recurring traffic.

So a new collector statement is tagged either by wrapping its literal
in `sqlmarker.Tag` where it is declared (`query := sqlmarker.Tag(...)`
or a package-level `var`), or by building it through one of the
existing chokepoints:

- `buildMetricsInsert` in `collector/src/probes/storage.go`, through
  which every probe's bulk metric writes pass.
- `HasDataChanged` in `collector/src/probes/change_tracking.go`, which
  tags the caller-supplied stored-snapshot query.
- The partition maintenance builders in
  `collector/src/probes/partition.go`; see `partitioning.md` for the
  identifier-quoting and suppression rules they carry.

Tagging the literal turns a `const` into a `var`, which is harmless:
`sqlmarker.Tag` runs once at package initialisation, or once per call
for a local, and costs a short byte scan.

The collector's capability checks against monitored databases
(`CheckViewExists`, `CheckExtensionExists`, the per-probe view and
column checks, `pg_is_in_recovery()`, `current_database()`, the version
query in `DetectAndCacheVersion`, the connectivity `SELECT 1`) and the
`pg_node_role` probe's counts all carry `ai_dba_wb_internal`, because
their result shape must not change and `WrapQuery` would add a column
(issue #912). A probe's main collection query uses `WrapQuery` and so
carries `ai_dba_wb_probe` instead; do not tag it with both.

In the alerter, `queryTagged` in
`alerter/src/internal/database/metric_queries.go`, reached through the
`Datastore.queryInternal` method, executes every `metricRegistry`
statement; the registry holds over a hundred SQL literals and tagging
them individually would guarantee the next addition went untagged.
`queryTagged` takes a `rowQuerier` interface rather than the pool so
that the tagging can be asserted with a fake, without a database. The
alerter has no source scanner.

## The Server's Statements Against Monitored Databases

The server tags the statements it composes around the query tool's
Run and Validate actions and Ask Ellie's database tools (issue #960):
`BEGIN`, `COMMIT` and `ROLLBACK` (through `database.BeginTaggedTx`,
`BeginRollbackOnlyTx` and the `TaggedBegin`, `TaggedCommit` and
`TaggedRollback` strings in `server/src/internal/database/tagged_tx.go`),
`SET TRANSACTION READ ONLY`, `SET LOCAL statement_timeout`, the
savepoint statements, and the `EXPLAIN` commands built by
`test_query`, `execute_explain` and validation. The client's Query
Plan panel puts the marker after `EXPLAIN` itself
(`WORKBENCH_SQL_MARKER` in `client/src/hooks/useQueryPlan.ts`). The
statements Run and Ellie execute for the user are deliberately left
untagged, since they are the user's workload. The Run path's
read-only transaction ends with the tagged `COMMIT` on every path,
including a failed `SET TRANSACTION READ ONLY`, because pgx's
`Tx.Rollback` always sends a bare `rollback`.

`pg_stat_statements` gives every `BEGIN`, every `COMMIT` and every
`ROLLBACK` from one role in one database a single shared `queryid`
whatever its text, and keeps the first text seen; `BEGIN READ ONLY`
differs from `BEGIN`. Those three rows are hidden only where the
Workbench's tagged form was recorded first for that role and database.
That applies from PostgreSQL 16, which jumbles utility statements by
parse tree and normalises `EXPLAIN` constants. PostgreSQL 15 and older
hash a utility statement's text, so `begin`, `BEGIN` and the tagged
`BEGIN` are three rows (measured on 15): the tagged forms always hide,
and a user's `EXPLAIN` never folds into the Workbench's entry.

The server also tags `DISCARD ALL` (`discardAllSQL` in
`server/src/internal/database/session_reset.go`, run when a monitored
pool takes a connection back), `listDatabasesQuery` in
`connection_queries.go`, `metadataQuery` in `connection.go` (run by
`LoadMetadataForContext` each time `ClientManager` creates a client),
`systemInfoQuery` in
`server/src/internal/resources/pg_system_info.go`, and the INVALID
index catalog reads (`invalidIndexesQuery` in
`server/src/internal/api/query_maintenance.go`) that run before and
after a `CREATE INDEX CONCURRENTLY` or `REINDEX ... CONCURRENTLY`
from the query tool (issue #955).

The filter matches on text: any statement containing `Marker` anywhere
is hidden, a user's included. The user guide says so.

## Still Untagged

These classes of Workbench traffic remain untagged and therefore still
appear in the Top Queries panel with the toggle on; do not describe the
tagging as complete:

- The `deallocate all` that pgx's `DeallocateAll` sends in the
  server's `resetSessionOnRelease`, after the tagged `DISCARD ALL`, each
  time a monitored pool takes a connection back. pgx hard-codes its
  text, and it is still needed to clear pgx's statement caches.
- The collector's transaction control statements: pgx's `Begin` and
  `Commit` send a bare `begin` and `commit`, which recur on every
  datastore write (over 200 calls each in a 150-second run at 10-second
  intervals). Tagging them means calling `BeginTx` with
  `pgx.TxOptions` whose `BeginQuery` and `CommitQuery` are tagged, which
  keeps the `pgx.Tx` handle the writes, commit and deferred rollback
  use.
- The collector's once-per-startup statements in the files that
  `untaggedSQLExemptFiles` exempts, such as the `schema_version` reads
  in `schema.go` and the ColdFront checks in `coldfront_check.go`.
- The server's own traffic against the datastore (sessions, RBAC,
  conversations, timeline, and the API handlers generally). It needs a
  sweep across many handler-level chokepoints and is tracked
  separately from issue #364.
- Most of the alerter's datastore traffic outside the metric registry.
  Registry metric reads, latest and historical alike, run through
  `queryInternal` in `alerter/src/internal/database/metric_queries.go`,
  as do `GetClusterPeers` and `GetConnectionsWithExtension` (#409); the
  direct `pool.Query`, `QueryRow` and `Exec` sites across
  `alert_queries.go`, `anomaly_queries.go`, `notification_queries.go`
  and `queries.go` are untagged, and they run on the 60-second
  evaluation cycle so they are prominent in the panel.
  Tagging them needs `QueryRow` and `Exec` twins of `queryInternal`,
  since the existing helper only wraps `Query`.

## Tagging Does Not Hide an Entry That Already Exists

This is the trap that matters on upgrade, and it is the same mechanism
as the testing note below, seen from the operator's side.

Adding a marker to an existing statement does not hide it from a
deployment that has already been running. `pg_stat_statements` keys on
the parse tree, which ignores comments, so the tagged form collapses
onto the untagged entry that is already there, and that entry keeps the
untagged text it was first recorded with. The Workbench's own
statements run every collection cycle, so they are never evicted
either. The filter matches on text, so it never matches, and the panel
looks exactly as it did before the upgrade.

Measured on PostgreSQL 18: five untagged executions followed by 25
tagged ones leave one row, 30 calls, still showing the untagged text.

Two consequences worth remembering:

- Only statements first seen after the upgrade are hidden. Operators
  need a one-off `SELECT pg_stat_statements_reset()` on the monitored
  instance for the filter to cover what is already recorded, and both
  the changelog and the dashboard documentation must say so.
- A statement whose parse tree changed in the same release is exempt,
  because it gets a fresh `queryid`. That is why
  `loadPartitionCandidates` was hidden immediately: it gained a `$1`
  bind in the same change.

## Testing Notes for pg_stat_statements

Writing an integration test that reads a statement back out of
`pg_stat_statements` is the only real proof that a marker survives. Two
traps make naive tests useless:

- `queryid` is computed from the parse tree, which ignores both
  comments and column aliases, and the view keeps the text of whichever
  form of a statement it saw first. A statement that differs from an
  existing entry only by a comment or an alias therefore collapses onto
  that entry and the new text is never stored.
- Literals are normalised into `$n` placeholders, so a unique string
  constant cannot be used to identify a statement either.

Use a uniquely named relation to give the statement its own `queryid`,
and match on that relation name. Do not call
`pg_stat_statements_reset()`; it discards the whole instance's history,
including whatever the developer was looking at.

A third trap is environmental, and it broke CI once already:
`CREATE EXTENSION pg_stat_statements` succeeds on a server that does
not list the library in `shared_preload_libraries`, and every read of
the view then fails with SQLSTATE 55000. The CI PostgreSQL containers
are configured exactly that way, so a test that only guards on
`CREATE EXTENSION` fails on every matrix job. Guard by attempting the
read and skipping on any error, which also covers the extension being
absent or unprivileged:

- `requirePgStatStatementsReadable` in
  `collector/src/probes/integration_helpers_test.go`.
- `requirePgStatStatements` in
  `alerter/src/internal/database/sql_marker_test.go`.

Because those end-to-end tests skip wherever the extension is not
loaded, the tagging itself must also be asserted by tests that need no
database at all, so that CI still proves the behavior: see
`TestBuildMetricsInsert_Tagged` and the partition builder tests in
`collector/src/probes/sql_marker_test.go`, and
`TestQueryTagged_TagsSQL` with
`TestQueryTagged_TagsEveryRegistryStatement` in the alerter. Never
weaken or skip those.
