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
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// IsConnectFailure reports whether err comes from connecting to a
// monitored server rather than from running a statement once connected:
// a *pgconn.ConnectError, which pgx returns for any failed connect,
// whether the dial was refused, timed out or reached a host that is not
// PostgreSQL, or a PostgreSQL error that the server raised whilst
// refusing or ending a session, meaning anything at FATAL or PANIC
// severity or a SQLSTATE in class 08 (connection exception), 28 (invalid
// authorization specification) or 3D (invalid catalog name).
//
// A pool can dial a fresh connection for any query, and if the stored
// host now resolves somewhere else, the error from that dial (a refused
// port, a timeout, a failed password, a missing pg_hba.conf entry, an
// unknown database) describes the new target. Callers that otherwise
// pass PostgreSQL messages through to the user, or tell a timeout from a
// refusal, replace these with generic text and log the detail instead.
// Callers check this before context.DeadlineExceeded, which a dial
// timeout also matches, so that it is not reported as a query timeout.
func IsConnectFailure(err error) bool {
	var connectErr *pgconn.ConnectError
	if errors.As(err, &connectErr) {
		return true
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	for _, severity := range []string{pgErr.Severity, pgErr.SeverityUnlocalized} {
		if severity == "FATAL" || severity == "PANIC" {
			return true
		}
	}
	for _, class := range []string{"08", "28", "3D"} {
		if strings.HasPrefix(pgErr.Code, class) {
			return true
		}
	}
	return false
}
