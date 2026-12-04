/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

// Tests covering how a failure to store a probe's metrics is recorded in
// probe_availability: it must not advance last_collected, which the
// alerter reads as the probe's data being current (#950).
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pgedge/ai-workbench/collector/src/probes"
)

// storeOutcomeProbe is a probe that depends on no extension, whose
// Execute returns one row and whose Store returns storeErr.
type storeOutcomeProbe struct {
	probes.BaseMetricsProbe
	probeName string
	storeErr  error
}

func (p *storeOutcomeProbe) GetName() string        { return p.probeName }
func (p *storeOutcomeProbe) GetTableName() string   { return p.probeName }
func (p *storeOutcomeProbe) GetQuery() string       { return "" }
func (p *storeOutcomeProbe) IsDatabaseScoped() bool { return false }
func (p *storeOutcomeProbe) GetConfig() *probes.ProbeConfig {
	return &probes.ProbeConfig{Name: p.probeName}
}

func (p *storeOutcomeProbe) Execute(_ context.Context, _ string, _ *pgxpool.Conn, _ int) ([]map[string]any, error) {
	return []map[string]any{{"value": 1}}, nil
}

func (p *storeOutcomeProbe) Store(_ context.Context, _ *pgxpool.Conn, _ int, _ time.Time, _ []map[string]any) error {
	return p.storeErr
}

func (p *storeOutcomeProbe) EnsurePartition(_ context.Context, _ *pgxpool.Conn, _ time.Time) error {
	return nil
}

// TestExecuteProbeForConnection_StoreOutcome seeds an availability row
// collected an hour ago, runs a probe whose metrics are stored or not,
// and checks the row: a successful store advances last_collected, whilst
// a failed one leaves the whole row as it was, neither re-confirming the
// probe's data nor marking the probe unavailable.
func TestExecuteProbeForConnection_StoreOutcome(t *testing.T) {
	f := setupIntegration(t)
	ps := NewProbeScheduler(f.ds, f.pool, integrationTestConfig(), testServerSecret)
	defer ps.Stop()

	cases := []struct {
		name          string
		storeErr      error
		wantAdvanced  bool
		wantAvailable bool
	}{
		{"store succeeds", nil, true, true},
		{"store fails", errors.New("synthetic store failure"), false, true},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probeName := fmt.Sprintf("store-outcome-%d", i)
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
				f.connID, probeName, seeded)
			f.ds.ReturnConnection(dsConn)
			if err != nil {
				t.Fatalf("seed probe_availability: %v", err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			probe := &storeOutcomeProbe{probeName: probeName, storeErr: tc.storeErr}
			ps.executeProbeForConnection(ctx, probe, makeMonitoredConn(f))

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
				f.connID, probeName).Scan(&available, &lastChecked, &lastCollected)
			if err != nil {
				t.Fatalf("read probe_availability: %v", err)
			}

			if available != tc.wantAvailable {
				t.Errorf("is_available = %v, want %v", available, tc.wantAvailable)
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
