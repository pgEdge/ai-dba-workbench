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
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// clientCertPairOf returns the stored sslcert and sslkey of a
// connection, "" standing for NULL.
func clientCertPairOf(t *testing.T, env *connCRUDEnv, id int) (string, string) {
	t.Helper()
	var cert, key sql.NullString
	if err := env.pool.QueryRow(context.Background(),
		"SELECT sslcert, sslkey FROM connections WHERE id = $1", id).
		Scan(&cert, &key); err != nil {
		t.Fatalf("read sslcert and sslkey: %v", err)
	}
	return cert.String, key.String
}

// TestConnectionHandler_ClientCertPair checks that create and update
// refuse a connection that would hold only one of ssl_cert_path and
// ssl_key_path, judged on the values stored once the request applies,
// and accept one that names both or neither.
func TestConnectionHandler_ClientCertPair(t *testing.T) {
	const pairMsg = "ssl_cert_path and ssl_key_path must either both be set or both be empty"

	env := newTargetCRUDEnv(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env.ds.SetSSLCertDir(dir)
	cert := filepath.Join(dir, "client.crt")
	key := filepath.Join(dir, "client.key")

	refuse := func(t *testing.T, req *http.Request) {
		t.Helper()
		rec := env.serve(req)
		expectStatus(t, rec, http.StatusBadRequest)
		if !strings.Contains(rec.Body.String(), pairMsg) {
			t.Errorf("%s: body %q does not explain the pair rule", req.Method, rec.Body.String())
		}
	}

	t.Run("create", func(t *testing.T) {
		refuse(t, env.request(http.MethodPost, "/api/v1/connections",
			createBody(fmt.Sprintf(`"ssl_cert_path":%q`, cert)), true))
		refuse(t, env.request(http.MethodPost, "/api/v1/connections",
			createBody(fmt.Sprintf(`"ssl_key_path":%q`, key)), true))
		refuse(t, env.request(http.MethodPost, "/api/v1/connections",
			createBody(fmt.Sprintf(`"ssl_cert_path":%q,"ssl_key_path":""`, cert)), true))

		for _, extra := range []string{
			fmt.Sprintf(`"ssl_cert_path":%q,"ssl_key_path":%q`, cert, key),
			`"ssl_cert_path":"","ssl_key_path":""`,
			"",
		} {
			rec := env.serve(env.request(http.MethodPost, "/api/v1/connections",
				createBody(extra), true))
			expectStatus(t, rec, http.StatusCreated)
		}
	})

	t.Run("update", func(t *testing.T) {
		id := env.seed(t, env.user, "db.example.com", 5432, "app", "alice", nil)

		// Setting one field on a connection with neither.
		refuse(t, env.request(http.MethodPut, connPath(id, ""),
			fmt.Sprintf(`{"ssl_cert_path":%q}`, cert), true))
		refuse(t, env.request(http.MethodPut, connPath(id, ""),
			fmt.Sprintf(`{"ssl_key_path":%q}`, key), true))

		rec := env.serve(env.request(http.MethodPut, connPath(id, ""),
			fmt.Sprintf(`{"ssl_cert_path":%q,"ssl_key_path":%q}`, cert, key), true))
		expectStatus(t, rec, http.StatusOK)

		// Clearing one field of a stored pair, alone or as the server
		// dialog sends it.
		refuse(t, env.request(http.MethodPut, connPath(id, ""),
			`{"ssl_key_path":""}`, true))
		refuse(t, env.request(http.MethodPut, connPath(id, ""),
			dialogBody("db.example.com", "x", cert, "", ""), true))
		if gotCert, gotKey := clientCertPairOf(t, env, id); gotCert != cert || gotKey != key {
			t.Errorf("stored pair = (%q, %q) after refused updates, want (%q, %q)",
				gotCert, gotKey, cert, key)
		}

		rec = env.serve(env.request(http.MethodPut, connPath(id, ""),
			`{"ssl_cert_path":"","ssl_key_path":""}`, true))
		expectStatus(t, rec, http.StatusOK)
		if gotCert, gotKey := clientCertPairOf(t, env, id); gotCert != "" || gotKey != "" {
			t.Errorf("stored pair = (%q, %q), want both cleared", gotCert, gotKey)
		}
	})

	t.Run("legacy half pair", func(t *testing.T) {
		// A row written before the rule holds only a certificate. An
		// update that leaves it so is refused; one that completes or
		// clears the pair is accepted.
		id := env.seed(t, env.user, "db.example.com", 5432, "app", "alice", nil)
		setStoredSSLPaths(t, env, id, cert, "", "")

		refuse(t, env.request(http.MethodPut, connPath(id, ""),
			`{"description":"edited"}`, true))

		rec := env.serve(env.request(http.MethodPut, connPath(id, ""),
			fmt.Sprintf(`{"ssl_key_path":%q}`, key), true))
		expectStatus(t, rec, http.StatusOK)

		setStoredSSLPaths(t, env, id, "", key, "")
		rec = env.serve(env.request(http.MethodPut, connPath(id, ""),
			`{"ssl_key_path":""}`, true))
		expectStatus(t, rec, http.StatusOK)
	})
}
