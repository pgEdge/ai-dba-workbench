/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

// Package rowcap holds the helpers that bound how many rows a caller's
// SQL statement can return: appending a LIMIT that a trailing comment
// cannot swallow, and stopping a statement whose result has already
// reached the cap rather than reading the rest of its rows. The MCP
// query tools and the web client's query endpoint share them.
package rowcap

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// DrainGrace is how long closing a capped result may spend reading the
// rows beyond the cap before the statement is canceled. A statement
// bounded by an appended LIMIT has at most the one extra row the cap
// has already read, so it finishes well inside the grace and keeps its
// connection; one without, such as a caller's LIMIT 50000000, is
// stopped rather than run to completion. Tests may shorten or lengthen
// it.
var DrainGrace = 200 * time.Millisecond

// Stop runs closeResult, which finishes reading a result whose row cap
// has been reached, and cancels the statement's context if closing has
// not finished within DrainGrace. pgx's result close reads every
// remaining row, and pgx answers the cancellation by setting an
// immediate deadline on the socket, which ends the read and closes the
// connection; the server abandons the statement when it can no longer
// send rows. Callers check the connection afterwards, because a closed
// connection cannot run anything else.
func Stop(closeResult func(), cancelQuery context.CancelFunc) {
	timer := time.AfterFunc(DrainGrace, cancelQuery)
	closeResult()
	timer.Stop()
}

// TrimTerminator drops the trailing semicolons and whitespace from
// sqlQuery, because a clause appended after a statement's terminating
// semicolon is a syntax error. A semicolon that ends a trailing --
// comment is dropped with it, which leaves the comment's meaning
// unchanged.
func TrimTerminator(sqlQuery string) string {
	return strings.TrimRight(sqlQuery, "; \t\r\n")
}

// AppendLimit returns sqlQuery with a LIMIT of n on a line of its own,
// so that a trailing -- comment in sqlQuery cannot comment it out.
func AppendLimit(sqlQuery string, n int) string {
	return fmt.Sprintf("%s\nLIMIT %d", TrimTerminator(sqlQuery), n)
}
