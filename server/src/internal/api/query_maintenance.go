/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/sqllex"
)

// Request deadlines for executeQuery (issue #955).
const (
	// queryTimeout bounds a request made up of ordinary statements.
	queryTimeout = 30 * time.Second

	// maintenanceQueryTimeout bounds a request that contains a
	// maintenance statement (see isMaintenanceStatement), which can
	// legitimately run for minutes on a large table. It is
	// database.ConnectionDeleteTimeout, the longest budget the server
	// grants any request, which leaves time within the HTTP server's 300
	// second WriteTimeout for queryCancelGrace and
	// invalidIndexCheckTimeout after it and for writing the response.
	maintenanceQueryTimeout = database.ConnectionDeleteTimeout

	// queryCancelGrace is how long a statement canceled at the request
	// deadline has to stop after the cancel request is sent before the
	// connection is closed under it (see queryContextWatcher).
	queryCancelGrace = 5 * time.Second

	// invalidIndexCheckTimeout bounds each catalog read made to find the
	// INVALID indexes a failed concurrent index build left behind.
	invalidIndexCheckTimeout = 10 * time.Second
)

// queryContextWatcher makes a statement that outlives its context get
// canceled with a PostgreSQL cancel request, falling back to closing
// the connection only if the server has not stopped it within
// queryCancelGrace. pgx's default closes the connection at once, which
// leaves nothing to ask afterwards what the canceled statement left
// behind (see reportInvalidIndexes). pgx installs this only once a
// connection has finished starting up and uses a deadline-only watcher
// while connecting, so the connect timing ConnectMonitored relies on is
// unchanged.
func queryContextWatcher(pgConn *pgconn.PgConn) ctxwatch.Handler {
	return &pgconn.CancelRequestContextWatcherHandler{
		Conn:          pgConn,
		DeadlineDelay: queryCancelGrace,
	}
}

// requestQueryTimeout returns the deadline for a request running
// statements: maintenanceQueryTimeout when any of them is a maintenance
// statement, and queryTimeout otherwise.
func requestQueryTimeout(statements []string) time.Duration {
	for _, stmt := range statements {
		if isMaintenanceStatement(stmt) {
			return maintenanceQueryTimeout
		}
	}
	return queryTimeout
}

// leadingSQLWords returns the identifier-character runs of stmt in
// upper case, with its comments, quoted literals and quoted identifiers
// left out, so that a comment between keywords such as CREATE INDEX
// /* build */ CONCURRENTLY does not hide them. The statements it
// classifies carry no string literal before their keywords, so the
// standard string reading is enough.
func leadingSQLWords(stmt string) []string {
	return sqlWords(strings.ToUpper(
		sqllex.MaskNonCode(stmt, sqllex.StandardStrings)))
}

// isMaintenanceStatement reports whether stmt is a maintenance statement
// whose running time grows with the size of the table it works on:
// CREATE INDEX, REINDEX, VACUUM, ANALYZE, CLUSTER or REFRESH
// MATERIALIZED VIEW. The result only chooses a longer deadline, so a
// misreading costs a request some time and never any access.
func isMaintenanceStatement(stmt string) bool {
	words := leadingSQLWords(stmt)
	if len(words) == 0 {
		return false
	}
	switch words[0] {
	case "VACUUM", "ANALYZE", "ANALYSE", "CLUSTER", "REINDEX": //nolint:misspell // PostgreSQL accepts both spellings
		return true
	case "REFRESH":
		return len(words) > 1 && words[1] == "MATERIALIZED"
	case "CREATE":
		return createIndexKeyword(words) > 0
	}
	return false
}

// createIndexKeyword returns the position of INDEX in the words of a
// CREATE [UNIQUE] INDEX statement, or zero for any other statement.
func createIndexKeyword(words []string) int {
	if len(words) < 2 || words[0] != "CREATE" {
		return 0
	}
	if words[1] == "INDEX" {
		return 1
	}
	if len(words) > 2 && words[1] == "UNIQUE" && words[2] == "INDEX" {
		return 2
	}
	return 0
}

// isConcurrentIndexBuild reports whether stmt is CREATE INDEX
// CONCURRENTLY or REINDEX ... CONCURRENTLY, which commit the new index
// before building it and so leave it behind, marked INVALID, when the
// build fails or is canceled. REINDEX accepts CONCURRENTLY both before
// the object name and in its option list, so any CONCURRENTLY word
// counts; a false match only costs reportInvalidIndexes a catalog read.
func isConcurrentIndexBuild(stmt string) bool {
	words := leadingSQLWords(stmt)
	if pos := createIndexKeyword(words); pos > 0 {
		return len(words) > pos+1 && words[pos+1] == "CONCURRENTLY"
	}
	return len(words) > 0 && words[0] == "REINDEX" &&
		slices.Contains(words[1:], "CONCURRENTLY")
}

// invalidIndexesFrom selects the INVALID indexes in the database, for
// the two queries below, which key each by OID and give its name quoted
// and qualified by its schema, so that the name can be pasted into DROP
// INDEX as it stands whatever search_path the batch has set.
const invalidIndexesFrom = ` FROM pg_catalog.pg_index i ` +
	`JOIN pg_catalog.pg_class c ON c.oid = i.indexrelid ` +
	`JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace ` +
	`WHERE NOT i.indisvalid`

// currentDatabaseBuilds selects the rows of pg_stat_progress_create_index
// for this database, whose OIDs are the only ones comparable with the
// catalog. A role without pg_read_all_stats still sees the database of
// another role's build, but NULL in its relid and index_relid.
const currentDatabaseBuilds = `SELECT 1 ` +
	`FROM pg_catalog.pg_stat_progress_create_index p ` +
	`WHERE p.datid = (SELECT d.oid FROM pg_catalog.pg_database d ` +
	`WHERE d.datname = pg_catalog.current_database())`

// invalidIndexesSQL lists every INVALID index in the database.
const invalidIndexesSQL = `SELECT i.indexrelid::oid::text, ` +
	`format('%I.%I', n.nspname, c.relname), false` + invalidIndexesFrom

// sameTableOrTOAST is true when the progress row p is for the table of
// the index i, or for that table's TOAST table, or i is on the TOAST
// table of p's table. REINDEX TABLE CONCURRENTLY rebuilds the TOAST
// table's index too, and its progress row names whichever table's index
// it is processing, so a table and its TOAST table count as one.
const sameTableOrTOAST = `(p.relid = i.indrelid ` +
	`OR p.relid = (SELECT t.reltoastrelid FROM pg_catalog.pg_class t ` +
	`WHERE t.oid = i.indrelid) ` +
	`OR i.indrelid = (SELECT t.reltoastrelid FROM pg_catalog.pg_class t ` +
	`WHERE t.oid = p.relid))`

// settledInvalidIndexesSQL is invalidIndexesSQL without the indexes that
// a CREATE INDEX CONCURRENTLY in another session is still creating, which
// are INVALID only until that build finishes. Its third column marks an
// index that cannot be told apart from another build still running: one
// on the same table or its TOAST table (see sameTableOrTOAST), which
// covers REINDEX CONCURRENTLY, whose progress row holds the OID of the
// index being replaced rather than of the new one it is building, and
// any build whose progress this role cannot read, since that could be
// on any table.
const settledInvalidIndexesSQL = `SELECT i.indexrelid::oid::text, ` +
	`format('%I.%I', n.nspname, c.relname), ` +
	`EXISTS (` + currentDatabaseBuilds + ` AND ` +
	`(` + sameTableOrTOAST + ` OR p.relid IS NULL))` +
	invalidIndexesFrom + ` AND NOT EXISTS (` + currentDatabaseBuilds +
	` AND p.index_relid = i.indexrelid)`

// invalidIndex is an INVALID index as an invalidIndexLister reports it.
type invalidIndex struct {
	// name is the index's name, quoted and qualified by its schema.
	name string
	// unattributable is set, in a settled read, when another concurrent
	// index build that could have left the index is still running (see
	// settledInvalidIndexesSQL).
	unattributable bool
}

// invalidIndexLister returns the INVALID indexes in the database, keyed
// by OID; with settledOnly it leaves out the indexes whose builds are
// still in progress and marks those it cannot tell apart from another
// build (see settledInvalidIndexesSQL).
type invalidIndexLister func(ctx context.Context, settledOnly bool) (map[string]invalidIndex, error)

// invalidIndexesQuery returns the catalog read for an
// invalidIndexLister: settledInvalidIndexesSQL with settledOnly and
// invalidIndexesSQL otherwise. It runs on the user's monitored
// connection around their concurrent index builds, so it carries
// sqlmarker.Comment for the Top Queries panel to hide (issue #960).
func invalidIndexesQuery(settledOnly bool) string {
	if settledOnly {
		return sqlmarker.Tag(settledInvalidIndexesSQL)
	}
	return sqlmarker.Tag(invalidIndexesSQL)
}

// listInvalidIndexes returns an invalidIndexLister that reads the
// catalog over pgConn.
func listInvalidIndexes(pgConn *pgconn.PgConn) invalidIndexLister {
	return func(ctx context.Context, settledOnly bool) (map[string]invalidIndex, error) {
		results, err := pgConn.Exec(ctx, invalidIndexesQuery(settledOnly)).ReadAll()
		if err != nil {
			return nil, err
		}
		indexes := make(map[string]invalidIndex)
		for _, result := range results {
			for _, row := range result.Rows {
				if len(row) == 3 {
					indexes[string(row[0])] = invalidIndex{
						name:           string(row[1]),
						unattributable: string(row[2]) == "t",
					}
				}
			}
		}
		return indexes, nil
	}
}

// unattributedInvalidIndexNote is appended to the error of a failed
// concurrent index build when an index left INVALID while it ran cannot
// be told apart from another concurrent build that is still running, so
// is not named.
const unattributedInvalidIndexNote = "Another concurrent index build " +
	"is still running, on the same table or by a role whose builds this " +
	"check cannot see, so an INVALID index left while this statement " +
	"ran cannot be told apart from that build's and is not named here; " +
	"once that build has finished, look for one with \\d on the table " +
	"and remove it with DROP INDEX CONCURRENTLY."

// possibleInvalidIndexNote is appended to the error of a failed
// concurrent index build when the catalog could not be read to see
// whether the build left an INVALID index behind.
const possibleInvalidIndexNote = "A failed concurrent index build can " +
	"leave an INVALID index behind, which queries do not use but every " +
	"write still maintains; look for one with \\d on the table and " +
	"remove it with DROP INDEX CONCURRENTLY."

// invalidIndexNote describes the indexes that were left INVALID while a
// failed concurrent index build ran and the statements that remove them.
// Another session could have created one of them concurrently, so it
// asks the user to confirm each belongs to this operation before
// dropping it rather than claiming that it does.
func invalidIndexNote(names []string) string {
	drops := make([]string, len(names))
	for i, name := range names {
		drops[i] = "DROP INDEX CONCURRENTLY " + name + ";"
	}
	subject := "The index " + names[0] + " was"
	if len(names) > 1 {
		subject = "The indexes " + strings.Join(names, ", ") + " were"
	}
	return fmt.Sprintf("%s left INVALID while this statement ran; "+
		"queries do not use an INVALID index but every write still "+
		"maintains it. Another session could have created one "+
		"concurrently, so confirm that each belongs to this operation "+
		"(\\d on the table) before dropping it, then remove it before "+
		"retrying with: %s",
		subject, strings.Join(drops, " "))
}

// reportInvalidIndexes runs a statement through run and, when the
// statement is a concurrent index build that fails, adds to its error
// the indexes left INVALID while it ran and how to remove them (issue
// #955). It compares the INVALID indexes before and after the statement
// so that it names only the ones that appeared while it ran, which are
// probably its own but could belong to another session's concurrent
// build, so the note asks the user to confirm before dropping them; when
// either catalog read fails, it adds a general warning instead. The
// read before the statement takes every INVALID index, including those
// another session is still building, so that such a build failing while
// this statement runs is not taken for one of its own; the read after
// leaves builds still in progress out, since those are not leftovers,
// gives a general warning rather than a name for an index it cannot
// tell apart from another build still running, and gets a context of
// its own, since the request context has expired when the statement was
// canceled at its deadline.
func reportInvalidIndexes(
	ctx context.Context,
	stmt string,
	list invalidIndexLister,
	run func() statementResult,
	connectionID int,
) statementResult {
	if !isConcurrentIndexBuild(stmt) {
		return run()
	}

	beforeCtx, cancelBefore := context.WithTimeout(ctx, invalidIndexCheckTimeout)
	before, err := list(beforeCtx, false)
	cancelBefore()

	result := run()
	if result.Error == "" {
		return result
	}

	var after map[string]invalidIndex
	if err == nil {
		afterCtx, cancelAfter := context.WithTimeout(
			context.WithoutCancel(ctx), invalidIndexCheckTimeout)
		after, err = list(afterCtx, true)
		cancelAfter()
	}
	if err != nil {
		log.Printf("[WARN] Could not check for INVALID indexes after a "+
			"failed concurrent index build (connection=%d): %v",
			connectionID, err)
		result.Error += " " + possibleInvalidIndexNote
		return result
	}

	var left []string
	unattributed := false
	for oid, index := range after {
		if _, existed := before[oid]; existed {
			continue
		}
		if index.unattributable {
			unattributed = true
			continue
		}
		left = append(left, index.name)
	}
	if len(left) > 0 {
		slices.Sort(left)
		result.Error += " " + invalidIndexNote(left)
	}
	if unattributed {
		result.Error += " " + unattributedInvalidIndexNote
	}
	return result
}

// describeTimeout rewrites the error of a statement stopped by the
// request deadline, which PostgreSQL reports as a cancellation "due to
// user request" because the deadline is enforced with a cancel request,
// so that it says the statement timed out and after how long. Other
// results are returned unchanged.
func describeTimeout(ctx context.Context, result statementResult, budget time.Duration) statementResult {
	if result.Error == "" || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return result
	}
	prefix, _, _ := strings.Cut(result.Error, ": ")
	result.Error = fmt.Sprintf("%s: query timed out after %s", prefix,
		describeBudget(budget))
	if budget == maintenanceQueryTimeout {
		result.Error += ", the limit for a request containing a " +
			"maintenance statement such as CREATE INDEX, REINDEX or " +
			"VACUUM; run longer maintenance from psql."
	} else {
		result.Error += "."
	}
	return result
}

// describeBudget formats a request deadline for an error message.
func describeBudget(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", d/time.Minute)
	}
	return fmt.Sprintf("%d seconds", d/time.Second)
}
