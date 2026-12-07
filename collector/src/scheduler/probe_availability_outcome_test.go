/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

// Tests covering how a probe run that failed to execute or to store its
// metrics is recorded in probe_availability: it must not advance
// last_collected, which the alerter reads as the probe's data being
// current (#950).
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pgedge/ai-workbench/collector/src/database"
	"github.com/pgedge/ai-workbench/collector/src/probes"
)

// errSynthetic is the failure the probe below reports.
var errSynthetic = errors.New("synthetic failure")

// outcomeProbe is a probe that depends on no extension. Its Execute
// returns one row, nil (no rows) when emptyResult is set, or
// errSynthetic when failExecute is set; okDatabase, when not empty,
// limits the failure to every other database. Its Store returns
// storeErr.
type outcomeProbe struct {
	probes.BaseMetricsProbe
	probeName   string
	dbScoped    bool
	failExecute bool
	okDatabase  string
	emptyResult bool
	storeErr    error
}

func (p *outcomeProbe) GetName() string        { return p.probeName }
func (p *outcomeProbe) GetTableName() string   { return p.probeName }
func (p *outcomeProbe) GetQuery() string       { return "" }
func (p *outcomeProbe) IsDatabaseScoped() bool { return p.dbScoped }
func (p *outcomeProbe) GetConfig() *probes.ProbeConfig {
	return &probes.ProbeConfig{Name: p.probeName}
}

func (p *outcomeProbe) Execute(_ context.Context, _ string, conn *pgxpool.Conn, _ int) ([]map[string]any, error) {
	if p.failExecute && (p.okDatabase == "" || conn.Conn().Config().Database != p.okDatabase) {
		return nil, errSynthetic
	}
	if p.emptyResult {
		return nil, nil
	}
	return []map[string]any{{"value": 1}}, nil
}

func (p *outcomeProbe) Store(_ context.Context, _ *pgxpool.Conn, _ int, _ time.Time, _ []map[string]any) error {
	return p.storeErr
}

func (p *outcomeProbe) EnsurePartition(_ context.Context, _ *pgxpool.Conn, _ time.Time) error {
	return nil
}

// TestExecuteProbeForConnection_RunOutcome seeds an availability row
// collected an hour ago, runs a probe with no extension whose execution
// or store succeeds or fails, and checks the row: a run that collected
// what there was advances last_collected, whilst a failed execution or
// store leaves the whole row as it was, neither re-confirming the
// probe's data nor marking the probe unavailable.
func TestExecuteProbeForConnection_RunOutcome(t *testing.T) {
	f := setupIntegration(t)
	ps := NewProbeScheduler(f.ds, f.pool, integrationTestConfig(), testServerSecret)
	defer ps.Stop()

	cases := []struct {
		name         string
		probe        outcomeProbe
		wantAdvanced bool
	}{
		{"server-wide stored", outcomeProbe{}, true},
		{"server-wide store fails", outcomeProbe{storeErr: errSynthetic}, false},
		{"server-wide execute fails", outcomeProbe{failExecute: true}, false},
		{"server-wide no rows", outcomeProbe{emptyResult: true}, true},
		{"database-scoped stored", outcomeProbe{dbScoped: true}, true},
		{"database-scoped store fails",
			outcomeProbe{dbScoped: true, storeErr: errSynthetic}, false},
		{"database-scoped execute fails everywhere",
			outcomeProbe{dbScoped: true, failExecute: true}, false},
		{"database-scoped execute succeeds in one database",
			outcomeProbe{dbScoped: true, failExecute: true, okDatabase: "postgres"}, true},
		{"database-scoped no rows",
			outcomeProbe{dbScoped: true, emptyResult: true}, true},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probe := tc.probe
			probe.probeName = fmt.Sprintf("run-outcome-%d", i)
			seeded := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)

			dsConn, err := f.ds.GetConnection()
			if err != nil {
				t.Fatalf("GetConnection: %v", err)
			}
			_, err = dsConn.Exec(context.Background(), `
				INSERT INTO probe_availability
				    (connection_id, database_name, probe_name, is_available,
				     last_checked, last_collected)
				VALUES ($1, '', $2, TRUE, $3, $3)`,
				f.connID, probe.probeName, seeded)
			f.ds.ReturnConnection(dsConn)
			if err != nil {
				t.Fatalf("seed probe_availability: %v", err)
			}
			t.Cleanup(func() { deleteAvailability(t, f, probe.probeName) })

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			ps.executeProbeForConnection(ctx, &probe, makeMonitoredConn(f))

			dsConn, err = f.ds.GetConnection()
			if err != nil {
				t.Fatalf("GetConnection: %v", err)
			}
			defer f.ds.ReturnConnection(dsConn)
			var available bool
			var lastChecked, lastCollected time.Time
			err = dsConn.QueryRow(context.Background(), `
				SELECT is_available, last_checked, last_collected
				FROM probe_availability
				WHERE connection_id = $1 AND probe_name = $2`,
				f.connID, probe.probeName).Scan(&available, &lastChecked, &lastCollected)
			if err != nil {
				t.Fatalf("read probe_availability: %v", err)
			}

			if !available {
				t.Error("is_available = false, want true")
			}
			if advanced := lastCollected.After(seeded); advanced != tc.wantAdvanced {
				t.Errorf("last_collected = %v (seeded %v), advanced = %v, want %v",
					lastCollected, seeded, advanced, tc.wantAdvanced)
			}
			if advanced := lastChecked.After(seeded); advanced != tc.wantAdvanced {
				t.Errorf("last_checked = %v (seeded %v), advanced = %v, want %v",
					lastChecked, seeded, advanced, tc.wantAdvanced)
			}
		})
	}
}

// deleteAvailability removes every probe_availability row the run-outcome
// test seeded or wrote for probeName on the fixture's connection, so that
// the test can run again against the same database.
func deleteAvailability(t *testing.T, f *integrationFixture, probeName string) {
	t.Helper()
	dsConn, err := f.ds.GetConnection()
	if err != nil {
		t.Errorf("GetConnection for cleanup: %v", err)
		return
	}
	defer f.ds.ReturnConnection(dsConn)
	if _, err := dsConn.Exec(context.Background(),
		"DELETE FROM probe_availability WHERE connection_id = $1 AND probe_name = $2",
		f.connID, probeName); err != nil {
		t.Errorf("delete probe_availability for %s: %v", probeName, err)
	}
}

// TestShouldRecordAvailability covers which probe runs are recorded in
// probe_availability at all. An extension probe whose executions all
// failed is still recorded, because availabilityVerdict records it as
// unavailable without touching last_collected.
func TestShouldRecordAvailability(t *testing.T) {
	ext := "pg_stat_statements"
	cases := []struct {
		name     string
		connErr  bool
		executed bool
		storeErr error
		extName  *string
		want     bool
	}{
		{"executed and stored", false, true, nil, nil, true},
		{"connection error", true, false, nil, nil, false},
		{"store failed", false, true, errSynthetic, nil, false},
		{"store failed for an extension probe", false, true, errSynthetic, &ext, false},
		{"execution failed", false, false, nil, nil, false},
		{"execution failed for an extension probe", false, false, nil, &ext, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldRecordAvailability(tc.connErr, tc.executed, tc.storeErr, tc.extName); got != tc.want {
				t.Errorf("shouldRecordAvailability = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestExecutedOK covers which probe.Execute results count as a
// completed execution.
func TestExecutedOK(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"no error", nil, true},
		{"extension not installed", probes.ErrExtensionNotInstalled, true},
		{"extension not installed wrapped",
			fmt.Errorf("probe: %w", probes.ErrExtensionNotInstalled), true},
		{"other failure", errSynthetic, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := executedOK(tc.err); got != tc.want {
				t.Errorf("executedOK = %v, want %v", got, tc.want)
			}
		})
	}
}

// versionProbe is an outcomeProbe that records the server version the
// scheduler passed to Execute.
type versionProbe struct {
	outcomeProbe
	pgVersion int
}

func (p *versionProbe) Execute(ctx context.Context, name string, conn *pgxpool.Conn, pgVersion int) ([]map[string]any, error) {
	p.pgVersion = pgVersion
	return p.outcomeProbe.Execute(ctx, name, conn, pgVersion)
}

// TestExecuteProbeForServerWide_VersionUnknown covers a server whose
// version cannot be read: the probe still runs, with version 0, and the
// run counts as executed. The version query is made to fail by leaving
// the pool's only connection with a search_path that finds a
// current_setting(text) returning text that is not a number before
// pg_catalog's. A pool manager of its own keeps both that session and
// the version cache away from other tests.
func TestExecuteProbeForServerWide_VersionUnknown(t *testing.T) {
	f := setupIntegration(t)
	pm := database.NewMonitoredConnectionPoolManager(1, 5)
	defer func() { _ = pm.Close() }()
	ps := NewProbeScheduler(f.ds, pm, integrationTestConfig(), testServerSecret)
	defer ps.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	mc := makeMonitoredConn(f)
	schema := pgx.Identifier{fmt.Sprintf("version_unknown_%d", time.Now().UnixNano())}.Sanitize()

	session, err := pm.GetConnection(ctx, mc, testServerSecret)
	if err != nil {
		t.Fatalf("GetConnection: %v", err)
	}
	_, err = session.Exec(ctx, "CREATE SCHEMA "+schema+
		"; CREATE FUNCTION "+schema+".current_setting(text) RETURNS text"+
		" LANGUAGE sql AS $$SELECT 'unknown'$$"+
		"; SET search_path = "+schema+", pg_catalog")
	pm.ReturnConnection(mc.ID, session)
	if err != nil {
		t.Fatalf("prepare session: %v", err)
	}
	defer func() {
		cleanup, err := pm.GetConnection(context.Background(), mc, testServerSecret)
		if err != nil {
			t.Errorf("GetConnection for cleanup: %v", err)
			return
		}
		defer pm.ReturnConnection(mc.ID, cleanup)
		if _, err := cleanup.Exec(context.Background(),
			"RESET search_path; DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
	}()

	probe := &versionProbe{outcomeProbe: outcomeProbe{probeName: "version-unknown"}, pgVersion: -1}
	metrics, connErr, _, _, executed := ps.executeProbeForServerWide(ctx, probe, mc)
	if connErr || !executed || len(metrics) != 1 {
		t.Errorf("connection error, executed, rows = %v, %v, %d, want false, true, 1",
			connErr, executed, len(metrics))
	}
	if probe.pgVersion != 0 {
		t.Errorf("Execute saw version %d, want 0 for an unknown version", probe.pgVersion)
	}
}

// TestExecuteProbeOnDefaultDatabase_Executed covers the two early
// returns of executeProbeOnDefaultDatabase: a server with no database to
// visit has completed its run, whilst a failure to read
// current_database() has not, and stops the visit.
func TestExecuteProbeOnDefaultDatabase_Executed(t *testing.T) {
	f := setupIntegration(t)
	ps := NewProbeScheduler(f.ds, f.pool, integrationTestConfig(), testServerSecret)
	defer ps.Stop()

	endedCtx, cancel := context.WithCancel(context.Background())
	cancel()

	cases := []struct {
		name         string
		ctx          context.Context
		databases    []string
		wantExecuted bool
		wantContinue bool
	}{
		{"no database to visit", context.Background(), nil, true, true},
		{"current_database fails", endedCtx, []string{"postgres"}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mc := makeMonitoredConn(f)
			monitoredDB, err := ps.poolManager.GetConnection(context.Background(), mc, testServerSecret)
			if err != nil {
				t.Fatalf("GetConnection: %v", err)
			}
			probe := &outcomeProbe{probeName: "default-db-executed", dbScoped: true}
			metrics, _, _, executed, ok := ps.executeProbeOnDefaultDatabase(
				tc.ctx, probe, mc, monitoredDB, tc.databases, 0)
			if metrics != nil {
				t.Errorf("metrics = %v, want none", metrics)
			}
			if executed != tc.wantExecuted || ok != tc.wantContinue {
				t.Errorf("executed, carry on = %v, %v, want %v, %v",
					executed, ok, tc.wantExecuted, tc.wantContinue)
			}
		})
	}
}
