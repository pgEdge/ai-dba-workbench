/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package tools

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
)

// The tests in this file cover the EXPLAIN (GENERIC_PLAN) path without
// a PostgreSQL 16 server, so it is covered on every CI matrix entry
// rather than only where the integration tests in
// test_query_generic_plan_test.go can run. explainGenericPlan talks to
// the wire protocol through pgconn, so the connection is a real
// *pgx.Conn speaking to a scripted backend on a loopback listener.

// genericPlanBackendFailParse and genericPlanBackendFailExecute are
// markers that make the scripted backend fail a statement at the
// Parse or the Execute step respectively.
const (
	genericPlanBackendFailParse   = "no_such_table"
	genericPlanBackendFailExecute = "fail_at_execute"
)

// genericPlanBind records one Bind message the scripted backend saw.
type genericPlanBind struct {
	params  int
	allNull bool
}

// genericPlanBackend is a minimal PostgreSQL backend that answers the
// extended query protocol messages explainGenericPlan sends.
type genericPlanBackend struct {
	mu     sync.Mutex
	parsed []string
	binds  []genericPlanBind
}

// queries returns the SQL of every Parse message received so far.
func (b *genericPlanBackend) queries() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.parsed...)
}

// bound returns every Bind message received so far.
func (b *genericPlanBackend) bound() []genericPlanBind {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]genericPlanBind(nil), b.binds...)
}

// maxParamNumber returns the highest $N placeholder number in sql.
func maxParamNumber(sql string) int {
	highest := 0
	for i := 0; i < len(sql); i++ {
		if sql[i] != '$' {
			continue
		}
		n := 0
		for j := i + 1; j < len(sql) && sql[j] >= '0' && sql[j] <= '9'; j++ {
			n = n*10 + int(sql[j]-'0')
		}
		if n > highest {
			highest = n
		}
	}
	return highest
}

// serve runs the protocol for one client connection until it
// terminates or the connection fails.
func (b *genericPlanBackend) serve(conn net.Conn) {
	defer conn.Close()
	be := pgproto3.NewBackend(conn, conn)

	if _, err := be.ReceiveStartupMessage(); err != nil {
		return
	}
	be.Send(&pgproto3.AuthenticationOk{})
	be.Send(&pgproto3.BackendKeyData{ProcessID: 1, SecretKey: []byte{0, 0, 0, 1}})
	be.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	if be.Flush() != nil {
		return
	}

	planColumn := &pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{
		Name:         []byte("QUERY PLAN"),
		DataTypeOID:  25,
		DataTypeSize: -1,
		TypeModifier: -1,
	}}}
	var query string
	failed := false
	for {
		msg, err := be.Receive()
		if err != nil {
			return
		}
		switch m := msg.(type) {
		case *pgproto3.Parse:
			query = m.Query
			b.mu.Lock()
			b.parsed = append(b.parsed, query)
			b.mu.Unlock()
			if strings.Contains(query, genericPlanBackendFailParse) {
				be.Send(&pgproto3.ErrorResponse{
					Severity: "ERROR",
					Code:     "42P01",
					Message:  `relation "no_such_table" does not exist`,
				})
				failed = true
				continue
			}
			be.Send(&pgproto3.ParseComplete{})
		case *pgproto3.Describe:
			if failed {
				continue
			}
			if m.ObjectType == 'S' {
				oids := make([]uint32, maxParamNumber(query))
				for i := range oids {
					oids[i] = 25
				}
				be.Send(&pgproto3.ParameterDescription{ParameterOIDs: oids})
			}
			be.Send(planColumn)
		case *pgproto3.Bind:
			if failed {
				continue
			}
			allNull := true
			for _, p := range m.Parameters {
				if p != nil {
					allNull = false
				}
			}
			b.mu.Lock()
			b.binds = append(b.binds, genericPlanBind{
				params: len(m.Parameters), allNull: allNull,
			})
			b.mu.Unlock()
			be.Send(&pgproto3.BindComplete{})
		case *pgproto3.Execute:
			if failed {
				continue
			}
			if strings.Contains(query, genericPlanBackendFailExecute) {
				be.Send(&pgproto3.ErrorResponse{
					Severity: "ERROR",
					Code:     "XX000",
					Message:  "planning failed at execute",
				})
				failed = true
				continue
			}
			be.Send(&pgproto3.DataRow{Values: [][]byte{
				[]byte("Result  (cost=0.00..0.01 rows=1 width=4)"),
			}})
			be.Send(&pgproto3.CommandComplete{CommandTag: []byte("EXPLAIN")})
		case *pgproto3.Sync:
			failed = false
			be.Send(&pgproto3.ReadyForQuery{TxStatus: 'T'})
			if be.Flush() != nil {
				return
			}
		case *pgproto3.Terminate:
			return
		}
	}
}

// newGenericPlanBackend starts the scripted backend on a loopback
// listener with an ephemeral port and returns a pgx connection to it.
func newGenericPlanBackend(t *testing.T) (*genericPlanBackend, *pgx.Conn) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	backend := &genericPlanBackend{}
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go backend.serve(conn)
		}
	}()

	cfg, err := pgx.ParseConfig("postgres://tester@" + ln.Addr().String() +
		"/fake?sslmode=disable")
	if err != nil {
		t.Fatalf("failed to parse the connection string: %v", err)
	}
	conn, err := pgx.ConnectConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("failed to connect to the scripted backend: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	return backend, conn
}

// genericPlanTx is a pgx.Tx whose connection and single-row query are
// supplied by the test; any other method panics through the nil
// embedded interface, which flags an unexpected call.
type genericPlanTx struct {
	pgx.Tx
	conn *pgx.Conn
	row  pgx.Row
}

func (tx genericPlanTx) Conn() *pgx.Conn { return tx.conn }

func (tx genericPlanTx) QueryRow(context.Context, string, ...any) pgx.Row {
	return tx.row
}

// versionRow is a pgx.Row returning a fixed server_version_num.
type versionRow struct {
	version int
	err     error
}

func (r versionRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*int) = r.version
	return nil
}

// TestValidateGenericPlan_ScriptedBackend covers validateGenericPlan
// and explainGenericPlan against the scripted backend.
func TestValidateGenericPlan_ScriptedBackend(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		query       string
		wantError   bool
		wantText    []string
		wantParsed  []string
		wantBindLen []int
	}{
		{
			name:        "single parameterised statement",
			query:       "SELECT relname FROM pg_class WHERE relname = $1",
			wantText:    []string{"Query is valid."},
			wantParsed:  []string{"EXPLAIN /* ai_dba_wb_internal */ (GENERIC_PLAN) SELECT relname FROM pg_class WHERE relname = $1"},
			wantBindLen: []int{1},
		},
		{
			name:  "each statement is planned on its own",
			query: "SELECT $1::int; SELECT $1::int + $2::int",
			wantText: []string{
				"Query is valid.",
			},
			wantParsed: []string{
				"EXPLAIN /* ai_dba_wb_internal */ (GENERIC_PLAN) SELECT $1::int",
				"EXPLAIN /* ai_dba_wb_internal */ (GENERIC_PLAN) SELECT $1::int + $2::int",
			},
			wantBindLen: []int{1, 2},
		},
		{
			name:      "prepare error names the failing statement",
			query:     "SELECT $1::int; SELECT * FROM no_such_table WHERE a = $1",
			wantError: true,
			wantText: []string{
				"Statement 2 is invalid",
				`relation "no_such_table" does not exist`,
				"Statement: SELECT * FROM no_such_table WHERE a = $1",
			},
			wantParsed: []string{
				"EXPLAIN /* ai_dba_wb_internal */ (GENERIC_PLAN) SELECT $1::int",
				"EXPLAIN /* ai_dba_wb_internal */ (GENERIC_PLAN) SELECT * FROM no_such_table WHERE a = $1",
			},
			wantBindLen: []int{1},
		},
		{
			name:      "execute error stops at the first statement",
			query:     "SELECT fail_at_execute($1); SELECT $1::int",
			wantError: true,
			wantText: []string{
				"Statement 1 is invalid",
				"planning failed at execute",
			},
			wantParsed: []string{
				"EXPLAIN /* ai_dba_wb_internal */ (GENERIC_PLAN) SELECT fail_at_execute($1)",
			},
			wantBindLen: []int{1},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			backend, conn := newGenericPlanBackend(t)
			resp, err := validateGenericPlan(context.Background(),
				genericPlanTx{conn: conn}, tt.query)
			if err != nil {
				t.Fatalf("validateGenericPlan returned an error: %v", err)
			}
			if resp.IsError != tt.wantError {
				t.Errorf("IsError = %v, want %v (%q)",
					resp.IsError, tt.wantError, responseText(resp))
			}
			text := responseText(resp)
			for _, want := range tt.wantText {
				if !strings.Contains(text, want) {
					t.Errorf("response %q does not contain %q", text, want)
				}
			}

			parsed := backend.queries()
			if len(parsed) != len(tt.wantParsed) {
				t.Fatalf("backend parsed %q, want %q", parsed, tt.wantParsed)
			}
			for i := range parsed {
				if parsed[i] != tt.wantParsed[i] {
					t.Errorf("parse %d = %q, want %q",
						i, parsed[i], tt.wantParsed[i])
				}
			}

			binds := backend.bound()
			if len(binds) != len(tt.wantBindLen) {
				t.Fatalf("backend saw %d binds, want %d",
					len(binds), len(tt.wantBindLen))
			}
			for i, bind := range binds {
				if bind.params != tt.wantBindLen[i] {
					t.Errorf("bind %d carried %d parameters, want %d",
						i, bind.params, tt.wantBindLen[i])
				}
				if !bind.allNull {
					t.Errorf("bind %d carried a non-NULL parameter", i)
				}
			}
		})
	}
}

// TestSupportsGenericPlan covers the server version check that routes
// a parameterised query onto the GENERIC_PLAN path.
func TestSupportsGenericPlan(t *testing.T) {
	t.Parallel()

	scanErr := errors.New("connection reset")
	tests := []struct {
		name    string
		row     versionRow
		want    bool
		wantErr error
	}{
		{name: "PostgreSQL 15", row: versionRow{version: 150010}, want: false},
		{name: "PostgreSQL 16", row: versionRow{version: 160000}, want: true},
		{name: "PostgreSQL 18", row: versionRow{version: 180001}, want: true},
		{name: "query error", row: versionRow{err: scanErr}, wantErr: scanErr},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := supportsGenericPlan(context.Background(),
				genericPlanTx{row: tt.row})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("supportsGenericPlan = %v, want %v", got, tt.want)
			}
		})
	}
}
