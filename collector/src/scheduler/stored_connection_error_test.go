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

// fakeTimers stands in for time.AfterFunc, so that tests fire a
// deferred failed-connect write when they choose rather than wait for it.
type fakeTimers struct {
	mu     sync.Mutex
	timers []*fakeTimer
}

type fakeTimer struct {
	d       time.Duration
	f       func()
	stopped bool
	fired   bool
}

// afterFunc records the timer and returns a stop that, like
// time.Timer.Stop, reports whether it stopped the timer before it fired.
func (ft *fakeTimers) afterFunc(d time.Duration, f func()) func() bool {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	tm := &fakeTimer{d: d, f: f}
	ft.timers = append(ft.timers, tm)
	return func() bool {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		if tm.stopped || tm.fired {
			return false
		}
		tm.stopped = true
		return true
	}
}

// all returns a copy of the timers created so far.
func (ft *fakeTimers) all() []fakeTimer {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	out := make([]fakeTimer, len(ft.timers))
	for i, tm := range ft.timers {
		out[i] = *tm
	}
	return out
}

// expire marks timer i as fired, so that stopping it fails as it does
// for a real timer whose function has started, and returns its function
// without running it.
func (ft *fakeTimers) expire(t *testing.T, i int) func() {
	t.Helper()
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if i >= len(ft.timers) {
		t.Fatalf("timer %d was never created (%d timers)", i, len(ft.timers))
	}
	tm := ft.timers[i]
	if tm.stopped {
		t.Fatalf("timer %d was stopped", i)
	}
	tm.fired = true
	return tm.f
}

// waitGroupDone fails the test if wg does not reach zero within ten
// seconds, which means a deferred write was left counted in it.
func waitGroupDone(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a deferred failed-connect write was left in the wait group")
	}
}

// TestScheduleFailedConnect_RefusedDialIsNotStoredSooner runs a probe
// against a closed loopback port, which fails within milliseconds, under
// a fake clock on which the dial took 100ms, with one global probe slot.
// The scheduler must defer the connection_error write until the rest of
// failedConnectFloor has passed, so that a refused port is stored no
// sooner than a filtered one, which fails only when connect_timeout
// expires. Whilst it waits, the probe must have given its slots back, so
// that probes on other connections are not held up behind it; the error
// is still NULL until the timer fires, and stored once it has.
func TestScheduleFailedConnect_RefusedDialIsNotStoredSooner(t *testing.T) {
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
	ps := NewProbeScheduler(f.ds, pm, schedulerConfig{
		datastoreMaxWait:    5,
		monitoredMaxWait:    5,
		maxConcurrentProbes: 1,
		maxProbesPerConn:    1,
	}, testServerSecret)
	t.Cleanup(ps.cancel)

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	calls := 0
	ps.failedConnectFloor = productionFailedConnectFloor
	ps.now = func() time.Time {
		calls++
		if calls == 1 {
			return start
		}
		return start.Add(100 * time.Millisecond)
	}
	timers := &fakeTimers{}
	ps.afterFunc = timers.afterFunc

	ps.executeProbeForConnection(context.Background(), &failingProbe{}, conn)

	want := productionFailedConnectFloor - 100*time.Millisecond
	if got := timers.all(); len(got) != 1 || got[0].d != want {
		t.Fatalf("deferred writes = %+v, want one of %v", got, want)
	}
	if connErr, _ := storedConnectionState(t, f, conn.ID); connErr.Valid {
		t.Errorf("connection_error = %q was stored before the hold ended", connErr.String)
	}

	// With max_concurrent_probes at 1, a probe on another connection
	// gets the global slot whilst the failure waits.
	acquired := make(chan func(), 1)
	go func() {
		release, ok := ps.acquireProbeSlot(conn.ID + 1)
		if !ok {
			release = nil
		}
		acquired <- release
	}()
	select {
	case release := <-acquired:
		if release == nil {
			t.Fatal("acquireProbeSlot refused another connection's probe")
		}
		release()
	case <-time.After(10 * time.Second):
		t.Fatal("a held failed connect kept the only probe slot from another connection")
	}

	timers.expire(t, 0)()
	if connErr, _ := storedConnectionState(t, f, conn.ID); !connErr.Valid || connErr.String != database.StoredConnectionError {
		t.Errorf("connection_error = %+v, want %q after the hold", connErr, database.StoredConnectionError)
	}
	waitGroupDone(t, &ps.wg)
}

// TestScheduleFailedConnect covers the deferred write's bookkeeping
// without a datastore: none of these cases may write, so a write would
// fail on the nil datastore.
func TestScheduleFailedConnect(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	newHeldScheduler := func(t *testing.T) (*ProbeScheduler, *fakeTimers) {
		t.Helper()
		ps := NewProbeScheduler(nil, nil, testConfig{monitoredMaxWait: 1}, "")
		t.Cleanup(ps.cancel)
		ps.failedConnectFloor = 10 * time.Second
		ps.now = func() time.Time { return start.Add(time.Second) }
		timers := &fakeTimers{}
		ps.afterFunc = timers.afterFunc
		return ps, timers
	}
	pending := func(ps *ProbeScheduler) int {
		ps.pendingFailuresMutex.Lock()
		defer ps.pendingFailuresMutex.Unlock()
		return len(ps.pendingFailures)
	}

	t.Run("repeated failures share one write", func(t *testing.T) {
		t.Parallel()
		ps, timers := newHeldScheduler(t)
		ps.scheduleFailedConnect(1, start, "a")
		ps.scheduleFailedConnect(1, start, "b")
		ps.scheduleFailedConnect(2, start, "a")
		if got := timers.all(); len(got) != 2 || got[0].d != 9*time.Second {
			t.Errorf("deferred writes = %+v, want two of 9s", got)
		}
		if n := pending(ps); n != 2 {
			t.Errorf("pending writes = %d, want 2", n)
		}
	})

	t.Run("a connected probe cancels the write", func(t *testing.T) {
		t.Parallel()
		ps, timers := newHeldScheduler(t)
		ps.scheduleFailedConnect(1, start, "a")
		ps.cancelFailedConnect(1)
		ps.cancelFailedConnect(2)
		if got := timers.all(); len(got) != 1 || !got[0].stopped {
			t.Errorf("deferred writes = %+v, want one, stopped", got)
		}
		if n := pending(ps); n != 0 {
			t.Errorf("pending writes = %d, want 0", n)
		}
		waitGroupDone(t, &ps.wg)
	})

	t.Run("a timer stopped as it fires does not write", func(t *testing.T) {
		t.Parallel()
		ps, timers := newHeldScheduler(t)
		ps.scheduleFailedConnect(1, start, "a")
		fire := timers.expire(t, 0)
		ps.cancelFailedConnect(1)
		fire()
		waitGroupDone(t, &ps.wg)
	})

	t.Run("a timer firing during shutdown does not write", func(t *testing.T) {
		t.Parallel()
		ps, timers := newHeldScheduler(t)
		ps.scheduleFailedConnect(1, start, "a")
		fire := timers.expire(t, 0)
		ps.cancel()
		fire()
		if n := pending(ps); n != 0 {
			t.Errorf("pending writes = %d, want 0", n)
		}
		waitGroupDone(t, &ps.wg)
	})

	t.Run("Stop drops waiting writes", func(t *testing.T) {
		t.Parallel()
		ps, timers := newHeldScheduler(t)
		ps.scheduleFailedConnect(1, start, "a")
		ps.scheduleFailedConnect(2, start, "a")
		stopped := make(chan struct{})
		go func() {
			ps.Stop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(10 * time.Second):
			t.Fatal("Stop waited on a deferred failed-connect write")
		}
		for i, tm := range timers.all() {
			if !tm.stopped {
				t.Errorf("timer %d was not stopped", i)
			}
		}
		if n := pending(ps); n != 0 {
			t.Errorf("pending writes = %d, want 0", n)
		}

		ps.scheduleFailedConnect(3, start, "a")
		if got := timers.all(); len(got) != 2 {
			t.Errorf("a failure after Stop deferred a write: %+v", got)
		}
	})
}

// TestExecuteProbeForConnection_CancelsHeldFailure checks how a probe
// run treats a failed-connect write still waiting on its timer: a probe
// that connects and executes on the server cancels it, since the server
// can be reached after all, whilst a probe skipped before it could
// connect (here because its context ended whilst it waited for a
// per-server slot) leaves it waiting, since the skip says nothing about
// whether the server can be reached.
func TestExecuteProbeForConnection_CancelsHeldFailure(t *testing.T) {
	f := setupIntegration(t)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	newHeld := func(t *testing.T, maxConns int) (*ProbeScheduler, *fakeTimers) {
		t.Helper()
		pm := database.NewMonitoredConnectionPoolManager(maxConns, 5)
		t.Cleanup(func() { _ = pm.Close() })
		ps := NewProbeScheduler(f.ds, pm, schedulerConfig{
			datastoreMaxWait:    5,
			monitoredMaxWait:    5,
			maxConcurrentProbes: 1,
			maxProbesPerConn:    1,
		}, testServerSecret)
		t.Cleanup(ps.Stop)
		ps.failedConnectFloor = 10 * time.Second
		ps.now = func() time.Time { return start }
		timers := &fakeTimers{}
		ps.afterFunc = timers.afterFunc
		return ps, timers
	}
	reachable := func(t *testing.T, name string) database.MonitoredConnection {
		t.Helper()
		return database.MonitoredConnection{
			ID:           seedTestConnection(t, f, fmt.Sprintf("%s-%d", name, time.Now().UnixNano())),
			Name:         name,
			Host:         "127.0.0.1",
			Port:         5432,
			DatabaseName: "postgres",
			Username:     "postgres",
			SSLMode:      sql.NullString{String: "disable", Valid: true},
			UpdatedAt:    time.Now(),
		}
	}

	t.Run("a probe that executes cancels the write", func(t *testing.T) {
		ps, timers := newHeld(t, 1)
		conn := reachable(t, "cancel-held")
		ps.scheduleFailedConnect(conn.ID, start, database.StoredConnectionError)

		probe := &outcomeProbe{
			probeName:   fmt.Sprintf("cancel-held-%d", time.Now().UnixNano()),
			emptyResult: true,
		}
		ps.executeProbeForConnection(context.Background(), probe, conn)

		if got := timers.all(); len(got) != 1 || !got[0].stopped {
			t.Errorf("deferred writes = %+v, want one, stopped", got)
		}
		ps.pendingFailuresMutex.Lock()
		_, waiting := ps.pendingFailures[conn.ID]
		ps.pendingFailuresMutex.Unlock()
		if waiting {
			t.Error("the write is still pending after a probe executed")
		}
	})

	t.Run("a probe that did not run leaves the write", func(t *testing.T) {
		// No per-server slot is ever free, and the context has ended,
		// so the probe gives up waiting for one without connecting.
		ps, timers := newHeld(t, 0)
		conn := reachable(t, "keep-held")
		ps.scheduleFailedConnect(conn.ID, start, database.StoredConnectionError)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		ps.executeProbeForConnection(ctx, &failingProbe{}, conn)

		if got := timers.all(); len(got) != 1 || got[0].stopped {
			t.Errorf("deferred writes = %+v, want one, still running", got)
		}
		ps.pendingFailuresMutex.Lock()
		_, waiting := ps.pendingFailures[conn.ID]
		ps.pendingFailuresMutex.Unlock()
		if !waiting {
			t.Error("a skipped probe dropped the pending write")
		}
	})
}

// TestStoreConnectionError_WriteFailure checks that a failed write of
// the error, or of its clearing, is logged rather than fatal: an ID
// beyond the int4 range of connections.id cannot be sent, so both
// statements fail.
func TestStoreConnectionError_WriteFailure(t *testing.T) {
	f := setupIntegration(t)
	pm := database.NewMonitoredConnectionPoolManager(1, 5)
	t.Cleanup(func() { _ = pm.Close() })
	ps := NewProbeScheduler(f.ds, pm, schedulerConfig{datastoreMaxWait: 5, monitoredMaxWait: 5}, testServerSecret)
	t.Cleanup(ps.cancel)

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	const outOfRange = 1 << 40
	msg := database.StoredConnectionError
	ps.storeConnectionError(outOfRange, &msg)
	ps.storeConnectionError(outOfRange, nil)

	logged := buf.String()
	for _, want := range []string{"Failed to set connection error", "Failed to clear connection error"} {
		if !strings.Contains(logged, want) {
			t.Errorf("log does not contain %q:\n%s", want, logged)
		}
	}
}

// TestFailedConnectDelay checks that a failed connect waits only for
// what is left of the floor, and not at all once the floor has passed,
// and that the floor production uses is the monitored connect timeout.
func TestFailedConnectDelay(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		want    time.Duration
	}{
		{"fast failure waits out the floor", 2 * time.Second, 8 * time.Second},
		{"failure at the floor does not wait", 10 * time.Second, 0},
		{"failure after the floor does not wait", 12 * time.Second, -2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ps := NewProbeScheduler(nil, nil, testConfig{monitoredMaxWait: 1}, "")
			t.Cleanup(ps.cancel)
			ps.failedConnectFloor = 10 * time.Second
			ps.now = func() time.Time { return start.Add(tc.elapsed) }
			if got := ps.failedConnectDelay(start); got != tc.want {
				t.Errorf("delay = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		ps := NewProbeScheduler(nil, nil, testConfig{monitoredMaxWait: 1}, "")
		t.Cleanup(ps.cancel)
		if ps.failedConnectFloor != defaultFailedConnectFloor || ps.now == nil || ps.afterFunc == nil || ps.pendingFailures == nil {
			t.Errorf("NewProbeScheduler left the hold unset: floor %v", ps.failedConnectFloor)
		}
		// TestMain builds a scheduler before it lowers the default, so
		// this fails if either the default or NewProbeScheduler's use
		// of it changes.
		if productionFailedConnectFloor != 16*time.Second {
			t.Errorf("production floor = %v, want MonitoredLookupTimeout plus MonitoredConnectTimeout plus a 1s margin (16s)",
				productionFailedConnectFloor)
		}
		if database.MonitoredConnectTimeout != 10*time.Second {
			t.Errorf("MonitoredConnectTimeout = %v, want the 10s connect_timeout", database.MonitoredConnectTimeout)
		}
		if database.MonitoredLookupTimeout != 5*time.Second {
			t.Errorf("MonitoredLookupTimeout = %v, want the 5s lookup bound", database.MonitoredLookupTimeout)
		}
	})

	t.Run("timerAfterFunc runs the function and can be stopped", func(t *testing.T) {
		t.Parallel()
		ran := make(chan struct{})
		timerAfterFunc(0, func() { close(ran) })
		select {
		case <-ran:
		case <-time.After(10 * time.Second):
			t.Fatal("timerAfterFunc did not run its function")
		}
		if stop := timerAfterFunc(time.Hour, func() {}); !stop() {
			t.Error("stopping a timer that had not fired returned false")
		}
	})
}
