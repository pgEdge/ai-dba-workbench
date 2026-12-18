/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package database

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/pgedge/ai-workbench/pkg/rollback"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
)

// The transaction control statements the server sends to a monitored
// database around the statements it runs there (the query tool's Run
// and Validate actions and Ask Ellie's tools). They carry
// sqlmarker.Comment so that the Top Queries panel's "Hide monitoring
// queries" filter hides them along with the collector's own traffic
// (GitHub issue #960). pgx would otherwise send a bare begin, commit
// and rollback, indistinguishable from the user's own.
//
// Note that, from PostgreSQL 16, pg_stat_statements gives every BEGIN,
// every COMMIT and every ROLLBACK run by one role in one database the
// same queryid, whatever its text, and keeps the text it saw first; see
// sqlmarker.Tag. These
// rows are therefore hidden only where the Workbench's own statement
// was the first of its kind for the role, which is the usual case when
// the Workbench connects with a role of its own.
var (
	// TaggedBegin starts a transaction.
	TaggedBegin = sqlmarker.Tag("BEGIN")

	// TaggedCommit commits a transaction.
	TaggedCommit = sqlmarker.Tag("COMMIT")

	// TaggedRollback rolls a transaction back.
	TaggedRollback = sqlmarker.Tag("ROLLBACK")
)

// TxBeginner is the part of *pgxpool.Pool, *pgxpool.Conn and *pgx.Conn
// that starts a transaction.
type TxBeginner interface {
	BeginTx(ctx context.Context, txOptions pgx.TxOptions) (pgx.Tx, error)
}

// BeginTaggedTx starts a transaction whose BEGIN, and whose COMMIT when
// the caller commits it, carry sqlmarker.Comment. A rollback through
// pkg/rollback still sends pgx's bare rollback; use
// BeginRollbackOnlyTx for a transaction that is always rolled back.
func BeginTaggedTx(ctx context.Context, db TxBeginner) (pgx.Tx, error) {
	return db.BeginTx(ctx, pgx.TxOptions{
		BeginQuery:  TaggedBegin,
		CommitQuery: TaggedCommit,
	})
}

// BeginRollbackOnlyTx starts a transaction that can only ever be rolled
// back, with a BEGIN and a ROLLBACK that both carry sqlmarker.Comment.
// End it with EndRollbackOnlyTx.
//
// pgx hard-codes the text of the rollback that Tx.Rollback sends, but
// lets the caller choose what Tx.Commit sends, so this transaction's
// "commit" is a tagged ROLLBACK: pgx runs it, sees the ROLLBACK command
// tag, releases the connection exactly as a commit would, and reports
// pgx.ErrTxCommitRollback, which EndRollbackOnlyTx treats as success.
// A caller that calls Commit on it therefore rolls back too, so nothing
// the transaction does can outlive it whichever way it is ended.
func BeginRollbackOnlyTx(ctx context.Context, db TxBeginner) (pgx.Tx, error) {
	return db.BeginTx(ctx, pgx.TxOptions{
		BeginQuery:  TaggedBegin,
		CommitQuery: TaggedRollback,
	})
}

// EndRollbackOnlyTx rolls back a transaction started by
// BeginRollbackOnlyTx, sending the tagged ROLLBACK. Like rollback.Tx it
// runs on rollback.Context, so a canceled request still unwinds the
// transaction cleanly and the pooled connection survives. A failed
// rollback closes the connection, as pgx does for its own. Ending a
// transaction that is already closed returns pgx.ErrTxClosed, which
// deferred callers ignore as they do for rollback.Tx.
func EndRollbackOnlyTx(ctx context.Context, tx pgx.Tx) error {
	rbCtx, cancel := rollback.Context(ctx)
	defer cancel()
	err := tx.Commit(rbCtx)
	if errors.Is(err, pgx.ErrTxCommitRollback) {
		return nil
	}
	if err == nil {
		// Unreachable while the transaction came from
		// BeginRollbackOnlyTx, whose commit query is a ROLLBACK; a
		// transaction from anywhere else would just have committed.
		return errors.New("transaction committed instead of rolling back: " +
			"it was not started by BeginRollbackOnlyTx")
	}
	return err
}
