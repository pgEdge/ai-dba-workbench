/*-----------------------------------------------------------
 *
 * pgEdge AI DBA Workbench - Transaction Rollback Contexts
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-----------------------------------------------------------
 */

# Rolling Back pgx Transactions

This document records the project-wide rule for rolling back pgx
transactions, settled by GitHub issue #381 and reworked in PR #420.
Every rollback in the tree goes through the shared package
`github.com/pgedge/ai-workbench/pkg/rollback`; the rationale lives in
that package's doc comment and is summarised here, not repeated at each
call site.

## The Rule

A rollback is an unwind path, not part of the caller's work, so it must
not inherit the caller's cancellation, but it must still be bounded:

```go
tx, err := pool.Begin(ctx)
if err != nil {
    return fmt.Errorf("begin transaction: %w", err)
}
defer rollback.Tx(ctx, tx) //nolint:errcheck // no-op after commit
```

`rollback.Tx(ctx, tx)` calls `tx.Rollback` on a context built by
`rollback.Context(ctx)`, which is
`context.WithTimeout(context.WithoutCancel(ctx), rollback.Timeout)`
with `Timeout` fixed at five seconds. The timeout starts when the
helper runs, so a deferred `rollback.Tx` is correct however long the
transaction lasts; never build the rollback context at `Begin` time.
`Tx` returns the underlying error, so an inline error path that wants
to log a failed rollback can still do so from the returned value; the
collector's `Migrate` in `collector/src/database/schema.go` is the one
remaining caller that does. `StoreMetrics` in
`collector/src/probes/storage.go` used to as well, but its guard tested
an `err` that every later failure path shadowed, so the rollback never
ran; issue #424 replaced the whole block with the deferred one-liner
above.

Savepoint unwinds use `rollback.ToSavepoint(ctx, tx, name)`, which
issues `ROLLBACK TO SAVEPOINT <name>` on the same bounded context and
rejects any name that is not a plain unquoted SQL identifier. The
matching `SAVEPOINT` and `RELEASE SAVEPOINT` statements are the
caller's work and keep the caller's `ctx`. There are three users:
`runSavepointed` in `collector/src/database/schema.go`;
`validateStatement` in `server/src/internal/api/query_handlers.go`,
which takes a savepoint around each `EXPLAIN` so that one rejected
statement does not abort validation of the rest; and `TestQueryTool` in
`server/src/internal/tools/test_query.go`, which unwinds to a savepoint
after the whole-query `EXPLAIN` fails on a multiple-statement query
before retrying statement by statement.

A caller that drives a connection over the simple query protocol has
no `pgx.Tx` and no `Rollback` method, only a raw `*pgconn.PgConn`, so
it unwinds with `rollback.Simple(ctx, exec)`: `exec` is a
`func(context.Context, string) error` that issues the statement, and
`Simple` calls it with `sqlmarker.Tag("ROLLBACK")` on
`rollback.Context(ctx)`. The statement text stays inside `pkg/rollback`
so that every other rollback in the tree has to go through the
package. `rollbackSimple`
in `server/src/internal/api/query_handlers.go`, added for issue #530,
is the only user; it wraps `pgConn.Exec(ctx, sql).Close()`.

`tools.BeginReadOnlyTx`, which `query_database`, `execute_explain`,
`count_rows`, `test_query` and `query_datastore` use to run SQL, has no
commit: it starts the transaction with `database.BeginRollbackOnlyTx`
and its cleanup always ends it with `database.EndRollbackOnlyTx`, so
nothing a statement creates in it persists. Do not add a commit to it.

`BeginRollbackOnlyTx` (`server/src/internal/database/tagged_tx.go`)
exists because pgx's `Tx.Rollback` sends a fixed, untagged `rollback`
that Top Queries cannot hide (issue #960). It sets
`pgx.TxOptions.CommitQuery` to a tagged `ROLLBACK`, so even a
`tx.Commit` rolls back and returns `pgx.ErrTxCommitRollback`;
`EndRollbackOnlyTx` calls `Commit` on `rollback.Context`, treats that
error as success, and reports an error if the commit really committed.
`validateStatements` in `server/src/internal/api/query_handlers.go`
uses the same pair. `rollback.Simple` and `rollback.ToSavepoint` send
their statements through `sqlmarker.Tag` for the same reason.

The statements inside the transaction keep using the request-derived
`ctx`; only the rollback changes. Rollbacks that take no context (the
`database/sql` transactions in `server/src/internal/auth/`) fall
outside the rule, because that API carries no context at all.

## Why Not the Request Context, and Why Not Background

pgx v5 treats a rollback issued on a cancelled context as a failed
rollback and calls `conn.die()`, discarding the pooled connection. The
server tears the open transaction down when the socket closes, so the
cost is connection churn, plus the pool losing that slot until it
redials, rather than a leak; but a browser closing a tab or an HTTP
client timing out pays it on every unwind.

`context.Background()` avoids the churn but has no deadline, and pgconn
skips its context watcher when the context is literally `Background()`,
so a peer that acknowledges the `ROLLBACK` but never answers would pin
the pool slot and the goroutine with nothing but TCP keep-alive to
break it. The four HTTP handlers that derived their `ctx` with a
thirty-second timeout used to have their rollbacks bounded by that;
the helper restores a bound. `context.WithoutCancel` rather than
`Background()` also keeps the request's values (tracing, logging).

jackc/pgx#2470, once cited as the reason for the rule, tracked a
close-of-closed-channel panic in the same `die()` path against v5.7.0
and is closed; treat it as related history, not as the justification.

## How the Rule Is Enforced

`rollback.Scan(root)` in `pkg/rollback/scan.go` parses every non-test
Go file under `root` (skipping `vendor`, `node_modules` and the
`pkg/rollback` directory itself) and returns `path:line` for two
shapes of offender: a method call named `Rollback` taking exactly one
argument, and a call to `Exec`, `Query`, `QueryRow`, `Prepare` or
their `Context` variants whose SQL argument (a string literal, or a
concatenation whose leftmost operand is a literal) starts with
`ROLLBACK` case-insensitively. `rollback.Tx` takes two arguments and is
therefore not matched, and neither is a call that passes the statement
through a variable, which is how `rollback.Simple`'s injected executor
issues it.

`Scan` cannot see rollbacks that do not look like one. The rollback-only
transactions from `database.BeginRollbackOnlyTx` roll back through
`tx.Commit`, whose commit query is the tagged `ROLLBACK`, and that
statement lives in the `database.TaggedRollback` variable; neither
shape matches. Those paths are covered by
`TestTaggedTransactionControl` and `TestEndRollbackOnlyTxTwice` in
`server/src/internal/database/tagged_tx_integration_test.go` instead,
and by `server/src/internal/api/query_tagged_tx_test.go` for the query
tool's Run and Validate setup failures.

Each module runs the scanner over its own root in a test named
`TestNoDirectRollbacksInModule`, so the check runs under whichever
path-filtered CI workflow a change triggers:

- `pkg/rollback/scan_test.go` scans `..` (the `pkg` module);
- `server/src/internal/database/rollback_convention_test.go`,
  `collector/src/database/rollback_convention_test.go` and
  `alerter/src/internal/database/rollback_convention_test.go` each
  scan `../..` from their own directory.

The module root is found relative to the test file, never by walking
up to the repository `Makefile`. Note that `pkg/` has no path-filtered
workflow of its own: the root `Makefile` runs `cd pkg && go test ./...`,
but a `pkg`-only pull request triggers only `ci-docker.yml`.

Two integration tests lock the runtime behaviour in, both using a pgx
`QueryTracer` that cancels the request context the moment a chosen
statement completes and then records the context the `ROLLBACK` runs
on: `server/src/internal/database/rollback_context_integration_test.go`
drives `UnacknowledgeAlert`, and
`server/src/internal/tools/transaction_rollback_integration_test.go`
drives `BeginReadOnlyTx`. Both assert the rollback
context is not cancelled, carries a deadline within `rollback.Timeout`
of the call, and that the pooled backend PID is unchanged afterwards.

The contributor-facing summary of the same rule lives under "Go Code"
in `docs/developer-guide/contributing.md`.
