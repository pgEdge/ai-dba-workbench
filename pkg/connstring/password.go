/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package connstring

import "os"

// PasswordKey and PassfileKey are the libpq keywords for a connection's
// password and its password file. EmptyPassfile is the password file a
// connection to a monitored server always names: the null device, which
// reads as an empty file and so matches no host.
//
// pgx, like libpq, fills a password the connection string leaves out
// from PGPASSWORD, from a service file entry chosen by PGSERVICE, or from
// the password file (PGPASSFILE, or ~/.pgpass in the home directory of
// the account running the process). The password file is looked up by
// the host name, not by the address dialled, so a user able to choose a
// monitored connection's host and hostaddr could otherwise have the
// workbench send the service account's password for one server to an
// address of the user's choosing. A monitored connection therefore
// always sets password, empty when none is stored, so that none of those
// sources supplies one, and names EmptyPassfile, so that an empty
// password is not completed from the password file either.
//
// The workbench's own datastore connection is configured by the operator
// and does not use this, so it keeps the libpq defaults.
const (
	PasswordKey   = "password"
	PassfileKey   = "passfile"
	EmptyPassfile = os.DevNull
)
