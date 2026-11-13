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

// SSLCertModeKey is the libpq keyword that controls whether a client
// certificate is sent, and SSLCertModeDisable the value that stops pgx
// from reading or sending one.
const (
	SSLCertModeKey     = "sslcertmode"
	SSLCertModeDisable = "disable"
)

// NeedsSSLCertModeDisable reports whether a connection to a monitored
// server, whose own sslcert and sslkey settings are the given values
// ("" for unset), must carry sslcertmode=disable.
//
// pgx, like libpq, fills an unset sslcert or sslkey from PGSSLCERT and
// PGSSLKEY, or from ~/.postgresql/postgresql.crt and postgresql.key in
// the home directory of the account running the process. Monitored hosts
// are chosen by users, so without this a connection that names no client
// certificate of its own would present the service account's certificate
// to whatever host a user configured. A connection naming only one of
// the two files would likewise be completed from those defaults, so only
// a connection that names both keeps its client certificate.
//
// The workbench's own datastore connection is configured by the operator
// and does not use this, so it keeps the libpq defaults.
func NeedsSSLCertModeDisable(sslcert, sslkey string) bool {
	return sslcert == "" || sslkey == ""
}
