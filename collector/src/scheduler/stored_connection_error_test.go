/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package scheduler

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pgedge/ai-workbench/collector/src/database"
	"github.com/pgedge/ai-workbench/pkg/crypto"
)

// closedLoopbackPort returns a loopback TCP port that nothing listens on,
// so a connection to it is refused at once.
func closedLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to reserve a loopback port: %v", err)
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address %v is not a TCP address", ln.Addr())
	}
	port := addr.Port
	if err := ln.Close(); err != nil {
		t.Fatalf("failed to release the loopback port: %v", err)
	}
	return port
}

// TestConnectFailure_StoresGenericMessage dials a closed loopback port,
// which pgx reports as a refused connection naming the address and port,
// and checks that the message the scheduler stores in
// connections.connection_error is the fixed StoredConnectionError, with
// neither the address nor the reason, whilst the collector log keeps the
// full error for operators.
func TestConnectFailure_StoresGenericMessage(t *testing.T) {
	port := closedLoopbackPort(t)
	conn := database.MonitoredConnection{
		ID:           99_201,
		Name:         "refused",
		Host:         "127.0.0.1",
		Port:         port,
		DatabaseName: "postgres",
		Username:     "postgres",
		SSLMode:      sql.NullString{String: "disable", Valid: true},
	}
	portText := strconv.Itoa(port)

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	checkMessage := func(t *testing.T, msg string, connErr bool) {
		t.Helper()
		if !connErr {
			t.Fatal("expected a connection error")
		}
		if msg != database.StoredConnectionError {
			t.Errorf("stored message: got %q, want %q", msg, database.StoredConnectionError)
		}
		for _, leak := range []string{"127.0.0.1", portText, "refused", "dial"} {
			if strings.Contains(msg, leak) {
				t.Errorf("stored message %q reveals %q", msg, leak)
			}
		}
	}

	t.Run("server-wide", func(t *testing.T) {
		pm := database.NewMonitoredConnectionPoolManager(1, 5)
		ps := NewProbeScheduler(nil, pm, testConfig{monitoredMaxWait: 5}, "")
		t.Cleanup(ps.cancel)

		_, connErr, msg, _, _ := ps.executeProbeForServerWide(context.Background(), &failingProbe{}, conn)
		checkMessage(t, msg, connErr)
	})

	t.Run("database-scoped", func(t *testing.T) {
		pm := database.NewMonitoredConnectionPoolManager(1, 5)
		ps := NewProbeScheduler(nil, pm, testConfig{monitoredMaxWait: 5}, "")
		t.Cleanup(ps.cancel)

		_, _, connErr, msg, _, _ := ps.executeProbeForAllDatabases(context.Background(), &failingProbe{dbScoped: true}, conn)
		checkMessage(t, msg, connErr)
	})

	// A probe whose context has already ended never dials, so it must not
	// report a connection failure or store a message either.
	t.Run("database-scoped canceled", func(t *testing.T) {
		pm := database.NewMonitoredConnectionPoolManager(1, 5)
		ps := NewProbeScheduler(nil, pm, testConfig{monitoredMaxWait: 5}, "")
		t.Cleanup(ps.cancel)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, connErr, msg, _, _ := ps.executeProbeForAllDatabases(ctx, &failingProbe{dbScoped: true}, conn)
		if connErr || msg != "" {
			t.Errorf("got connErr=%v msg=%q, want no connection error", connErr, msg)
		}
	})

	logged := buf.String()
	if !strings.Contains(logged, "127.0.0.1:"+portText) {
		t.Errorf("collector log does not carry the full connection error; got:\n%s", logged)
	}
}

// shadowRoleConn creates a login role whose search_path puts a schema of
// its own ahead of pg_catalog. That schema holds a current_setting(text)
// returning non-numeric text, so version detection fails, and a
// pg_database view whose datname comes from a plpgsql function with the
// supplied body, so the database list query runs that body. It returns a
// monitored connection that logs in as the role; cleanup drops both.
func shadowRoleConn(t *testing.T, f *integrationFixture, id int, refuseBody string) database.MonitoredConnection {
	t.Helper()
	ctx := context.Background()

	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatalf("failed to generate a role suffix: %v", err)
	}
	role := "sched_shadow_" + hex.EncodeToString(suffix)
	pw := make([]byte, 16)
	if _, err := rand.Read(pw); err != nil {
		t.Fatalf("failed to generate a role password: %v", err)
	}
	password := hex.EncodeToString(pw)

	admin, err := f.ds.GetConnection()
	if err != nil {
		t.Fatalf("failed to get an admin connection: %v", err)
	}
	defer f.ds.ReturnConnection(admin)

	setup := fmt.Sprintf(`
		CREATE ROLE %[1]s LOGIN PASSWORD '%[2]s';
		CREATE SCHEMA %[1]s;
		GRANT USAGE ON SCHEMA %[1]s TO %[1]s;
		CREATE FUNCTION %[1]s.current_setting(text) RETURNS text
		    LANGUAGE sql AS $$SELECT 'not-a-number'::text$$;
		CREATE FUNCTION %[1]s.refuse() RETURNS name
		    LANGUAGE plpgsql AS $$%[3]s$$;
		CREATE VIEW %[1]s.pg_database AS
		    SELECT %[1]s.refuse() AS datname, true AS datallowconn,
		           false AS datistemplate;
		GRANT SELECT ON %[1]s.pg_database TO %[1]s;
		ALTER ROLE %[1]s SET search_path = %[1]s, pg_catalog`, role, password, refuseBody)
	t.Cleanup(func() {
		c, cerr := f.ds.GetConnection()
		if cerr != nil {
			t.Logf("cleanup: failed to get a connection: %v", cerr)
			return
		}
		defer f.ds.ReturnConnection(c)
		if _, cerr := c.Exec(context.Background(), fmt.Sprintf(
			`DROP SCHEMA IF EXISTS %[1]s CASCADE; DROP ROLE IF EXISTS %[1]s`, role)); cerr != nil {
			t.Logf("cleanup: failed to drop role %s: %v", role, cerr)
		}
	})
	if _, err := admin.Exec(ctx, setup); err != nil {
		t.Fatalf("failed to create the shadowing role: %v", err)
	}

	enc, err := crypto.EncryptPassword(password, testServerSecret)
	if err != nil {
		t.Fatalf("failed to encrypt the role password: %v", err)
	}
	conn := makeMonitoredConn(f)
	conn.ID = id
	conn.Username = role
	conn.PasswordEncrypted = sql.NullString{String: enc, Valid: true}
	return conn
}

// newShadowScheduler returns a scheduler with a pool manager of its own,
// so no version cached by another test hides a detection failure.
func newShadowScheduler(t *testing.T, f *integrationFixture) *ProbeScheduler {
	t.Helper()
	pm := database.NewMonitoredConnectionPoolManager(1, 5)
	t.Cleanup(func() { _ = pm.Close() })
	ps := NewProbeScheduler(f.ds, pm, integrationTestConfig(), testServerSecret)
	t.Cleanup(ps.cancel)
	return ps
}

// TestPostConnectQueryFailure_IsNotAConnectionError makes version
// detection and the database list query fail, or time out, after the
// connection succeeds. None of these is a connection failure, so no path
// may report one or store any message.
func TestPostConnectQueryFailure_IsNotAConnectionError(t *testing.T) {
	f := setupIntegration(t)
	ctx := context.Background()
	conn := shadowRoleConn(t, f, 99_202, `BEGIN RAISE EXCEPTION 'refused'; END`)

	t.Run("server-wide", func(t *testing.T) {
		ps := newShadowScheduler(t, f)
		_, connErr, msg, _, _ := ps.executeProbeForServerWide(ctx, &failingProbe{}, conn)
		if connErr || msg != "" {
			t.Errorf("got connErr=%v msg=%q, want no connection error", connErr, msg)
		}
	})

	t.Run("database-scoped", func(t *testing.T) {
		ps := newShadowScheduler(t, f)
		_, dbs, connErr, msg, _, _ := ps.executeProbeForAllDatabases(ctx, &failingProbe{dbScoped: true}, conn)
		if connErr || msg != "" {
			t.Errorf("got connErr=%v msg=%q, want no connection error", connErr, msg)
		}
		if len(dbs) != 0 {
			t.Errorf("got databases %v, want none when the list query fails", dbs)
		}
	})

	t.Run("database-scoped list timeout", func(t *testing.T) {
		slow := shadowRoleConn(t, f, 99_203, `BEGIN PERFORM pg_sleep(30); RETURN NULL; END`)
		ps := newShadowScheduler(t, f)
		tctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()

		_, dbs, connErr, msg, _, _ := ps.executeProbeForAllDatabases(tctx, &failingProbe{dbScoped: true}, slow)
		if tctx.Err() == nil {
			t.Fatal("the database list query returned before the deadline")
		}
		if connErr || msg != "" {
			t.Errorf("got connErr=%v msg=%q, want no connection error", connErr, msg)
		}
		if len(dbs) != 0 {
			t.Errorf("got databases %v, want none when the list query times out", dbs)
		}
	})
}

// silentLoopbackListener returns the port of a loopback listener that
// accepts connections and never answers, so a dial to it neither fails
// nor completes until the caller's deadline or connect_timeout.
func silentLoopbackListener(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen on loopback: %v", err)
	}
	var mu sync.Mutex
	var held []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address %v is not a TCP address", ln.Addr())
	}
	return addr.Port
}

// storedConnectionState reads a connection's connection_error and
// whether probe_availability holds a row for the failing probe on it.
func storedConnectionState(t *testing.T, f *integrationFixture, id int) (sql.NullString, bool) {
	t.Helper()
	c, err := f.ds.GetConnection()
	if err != nil {
		t.Fatalf("failed to get a connection: %v", err)
	}
	defer f.ds.ReturnConnection(c)
	var connErr sql.NullString
	var recorded bool
	if err := c.QueryRow(context.Background(), `
		SELECT connection_error,
		       EXISTS (SELECT 1 FROM probe_availability
		               WHERE connection_id = $1 AND probe_name = 'failing-probe')
		FROM connections WHERE id = $1`, id).Scan(&connErr, &recorded); err != nil {
		t.Fatalf("failed to read connection %d: %v", id, err)
	}
	return connErr, recorded
}

// TestProbeDeadline_StoresConnectionErrorOnlyBeforeConnecting runs
// probes whose monitored_max_wait_seconds expires. When it expires
// whilst the dial is still waiting for the server, no connection was
// ever established, so the scheduler stores StoredConnectionError as for
// any other connect failure, and the connection shows as offline rather
// than initializing. When it expires after the connection succeeded, the
// probe is only recorded as timed out and connection_error stays NULL.
func TestProbeDeadline_StoresConnectionErrorOnlyBeforeConnecting(t *testing.T) {
	f := setupIntegration(t)
	cfg := schedulerConfig{datastoreMaxWait: 5, monitoredMaxWait: 1}
	newScheduler := func(t *testing.T) *ProbeScheduler {
		t.Helper()
		pm := database.NewMonitoredConnectionPoolManager(1, 5)
		t.Cleanup(func() { _ = pm.Close() })
		ps := NewProbeScheduler(f.ds, pm, cfg, testServerSecret)
		t.Cleanup(ps.cancel)
		return ps
	}

	for _, dbScoped := range []bool{false, true} {
		t.Run(fmt.Sprintf("dial outlasts the deadline/database-scoped=%v", dbScoped), func(t *testing.T) {
			conn := database.MonitoredConnection{
				ID:           seedTestConnection(t, f, fmt.Sprintf("deadline-dial-%v-%d", dbScoped, time.Now().UnixNano())),
				Name:         "deadline-dial",
				Host:         "127.0.0.1",
				Port:         silentLoopbackListener(t),
				DatabaseName: "postgres",
				Username:     "postgres",
				SSLMode:      sql.NullString{String: "disable", Valid: true},
				UpdatedAt:    time.Now(),
			}
			newScheduler(t).executeProbeForConnection(context.Background(), &failingProbe{dbScoped: dbScoped}, conn)

			connErr, recorded := storedConnectionState(t, f, conn.ID)
			if !connErr.Valid || connErr.String != database.StoredConnectionError {
				t.Errorf("connection_error = %+v, want %q", connErr, database.StoredConnectionError)
			}
			if recorded {
				t.Error("a probe that never connected was recorded as timed out")
			}
		})
	}

	t.Run("query outlasts the deadline", func(t *testing.T) {
		id := seedTestConnection(t, f, fmt.Sprintf("deadline-query-%d", time.Now().UnixNano()))
		slow := shadowRoleConn(t, f, id, `BEGIN PERFORM pg_sleep(30); RETURN NULL; END`)
		newScheduler(t).executeProbeForConnection(context.Background(), &failingProbe{dbScoped: true}, slow)

		connErr, recorded := storedConnectionState(t, f, id)
		if connErr.Valid {
			t.Errorf("connection_error = %q, want NULL after a connected probe timed out", connErr.String)
		}
		if !recorded {
			t.Error("the timed-out probe was not recorded in probe_availability")
		}
	})
}

// TestHoldFailedConnect_RefusedDialIsNotStoredSooner runs a probe against
// a closed loopback port, which fails within milliseconds, under a fake
// clock on which the dial took 100ms. The scheduler must wait out the
// rest of failedConnectFloor before it writes connection_error, so that
// a refused port is stored no sooner than a filtered one, which fails
// only when connect_timeout expires; the error is still NULL whilst it
// waits and stored once it has.
func TestHoldFailedConnect_RefusedDialIsNotStoredSooner(t *testing.T) {
	f := setupIntegration(t)
	conn := database.MonitoredConnection{
		ID:           seedTestConnection(t, f, fmt.Sprintf("hold-refused-%d", time.Now().UnixNano())),
		Name:         "hold-refused",
		Host:         "127.0.0.1",
		Port:         closedLoopbackPort(t),
		DatabaseName: "postgres",
		Username:     "postgres",
		SSLMode:      sql.NullString{String: "disable", Valid: true},
		UpdatedAt:    time.Now(),
	}
	pm := database.NewMonitoredConnectionPoolManager(1, 5)
	t.Cleanup(func() { _ = pm.Close() })
	ps := NewProbeScheduler(f.ds, pm, schedulerConfig{datastoreMaxWait: 5, monitoredMaxWait: 5}, testServerSecret)
	t.Cleanup(ps.cancel)

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	calls := 0
	ps.failedConnectFloor = database.MonitoredConnectTimeout
	ps.now = func() time.Time {
		calls++
		if calls == 1 {
			return start
		}
		return start.Add(100 * time.Millisecond)
	}
	var slept []time.Duration
	ps.sleep = func(_ context.Context, d time.Duration) {
		slept = append(slept, d)
		if connErr, _ := storedConnectionState(t, f, conn.ID); connErr.Valid {
			t.Errorf("connection_error = %q was stored before the hold ended", connErr.String)
		}
	}

	ps.executeProbeForConnection(context.Background(), &failingProbe{}, conn)

	want := database.MonitoredConnectTimeout - 100*time.Millisecond
	if len(slept) != 1 || slept[0] != want {
		t.Errorf("hold waits = %v, want one wait of %v", slept, want)
	}
	if connErr, _ := storedConnectionState(t, f, conn.ID); !connErr.Valid || connErr.String != database.StoredConnectionError {
		t.Errorf("connection_error = %+v, want %q after the hold", connErr, database.StoredConnectionError)
	}
}

// TestHoldFailedConnect waits only for what is left of the floor, not at
// all once the floor has passed, and ends early on shutdown.
func TestHoldFailedConnect(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		want    []time.Duration
	}{
		{"fast failure waits out the floor", 2 * time.Second, []time.Duration{8 * time.Second}},
		{"failure at the floor does not wait", 10 * time.Second, nil},
		{"failure after the floor does not wait", 12 * time.Second, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ps := NewProbeScheduler(nil, nil, testConfig{monitoredMaxWait: 1}, "")
			t.Cleanup(ps.cancel)
			ps.failedConnectFloor = 10 * time.Second
			ps.now = func() time.Time { return start.Add(tc.elapsed) }
			var slept []time.Duration
			ps.sleep = func(_ context.Context, d time.Duration) { slept = append(slept, d) }

			ps.holdFailedConnect(start)
			if fmt.Sprint(slept) != fmt.Sprint(tc.want) {
				t.Errorf("waits = %v, want %v", slept, tc.want)
			}
		})
	}

	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		ps := NewProbeScheduler(nil, nil, testConfig{monitoredMaxWait: 1}, "")
		t.Cleanup(ps.cancel)
		if ps.failedConnectFloor != defaultFailedConnectFloor || ps.now == nil || ps.sleep == nil {
			t.Errorf("NewProbeScheduler left the hold unset: floor %v", ps.failedConnectFloor)
		}
		if database.MonitoredConnectTimeout != 10*time.Second {
			t.Errorf("MonitoredConnectTimeout = %v, want the 10s connect_timeout", database.MonitoredConnectTimeout)
		}
	})

	t.Run("shutdown ends the wait", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		done := make(chan struct{})
		go func() {
			sleepContext(ctx, time.Hour)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("sleepContext did not return when its context ended")
		}
	})

	t.Run("a zero wait returns", func(t *testing.T) {
		t.Parallel()
		sleepContext(context.Background(), 0)
	})
}
