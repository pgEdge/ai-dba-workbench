/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package engine

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/pgedge/ai-workbench/alerter/internal/database"
)

// TestEngine_TriggerThresholdAlert_RefreshesObjectName checks that an
// open alert on a pg_stat_connection_security session count takes the
// session summary of each new violating value, since the offending
// sessions change whilst the alert stays open (GitHub issue #985), and
// that any other metric keeps the object the alert was raised with.
func TestEngine_TriggerThresholdAlert_RefreshesObjectName(t *testing.T) {
	engine, ds, pool, cleanup := newEngineSpockTestEnv(t)
	defer cleanup()
	ctx := context.Background()

	tests := []struct {
		name   string
		metric string
		before *string
		next   *string
		want   *string
	}{
		{"session summary changes",
			"pg_stat_connection_security.tls_below_13_count",
			strPtr("pid 1 via TLSv1.2"), strPtr("pid 2 via TLSv1.2"),
			strPtr("pid 2 via TLSv1.2")},
		{"session summary unchanged",
			"pg_stat_connection_security.unencrypted_network_count",
			strPtr("app_user@192.0.2.1"), strPtr("app_user@192.0.2.1"),
			strPtr("app_user@192.0.2.1")},
		{"session summary set on an alert that had none",
			"pg_stat_connection_security.unencrypted_network_count",
			nil, strPtr("app_user@192.0.2.1"), strPtr("app_user@192.0.2.1")},
		{"other metrics keep their object",
			"spock_exception_log.recent_count",
			strPtr("first_object"), strPtr("second_object"),
			strPtr("first_object")},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ruleName := fmt.Sprintf("object_name_refresh_%d", i)
			ruleID := insertTestAlertRule(t, pool, ruleName, tt.metric, ">", 0, "info")
			connID := insertTestConnection(t, pool, ruleName)

			value, threshold, operator := 1.0, 0.0, ">"
			alert := &database.Alert{
				AlertType:      "threshold",
				RuleID:         &ruleID,
				ConnectionID:   connID,
				ObjectName:     tt.before,
				MetricName:     strPtr(tt.metric),
				MetricValue:    &value,
				ThresholdValue: &threshold,
				Operator:       &operator,
				Severity:       "info",
				Title:          ruleName,
				Description:    "test",
				Status:         "active",
				TriggeredAt:    time.Now(),
			}
			if err := ds.CreateAlert(ctx, alert); err != nil {
				t.Fatalf("create alert: %v", err)
			}

			rule := &database.AlertRule{ID: ruleID, Name: ruleName, MetricName: tt.metric}
			engine.triggerThresholdAlert(ctx, rule,
				thresholdViolation{2, threshold, operator, "info"},
				connID, nil, tt.next, true)

			var got sql.NullString
			if err := pool.QueryRow(ctx,
				`SELECT object_name FROM alerts WHERE id = $1`,
				alert.ID).Scan(&got); err != nil {
				t.Fatalf("read object_name: %v", err)
			}
			switch {
			case tt.want == nil && got.Valid:
				t.Errorf("object_name = %q, want NULL", got.String)
			case tt.want != nil && (!got.Valid || got.String != *tt.want):
				t.Errorf("object_name = %v, want %q", got, *tt.want)
			}
		})
	}
}

// TestEngine_TriggerThresholdAlert_ObjectNameRefreshFailure checks that a
// failed object_name write leaves the rest of the update in place: a
// trigger rejects any UPDATE that sets object_name, which
// UpdateAlertValues does not.
func TestEngine_TriggerThresholdAlert_ObjectNameRefreshFailure(t *testing.T) {
	engine, ds, pool, cleanup := newEngineSpockTestEnv(t)
	defer cleanup()
	ctx := context.Background()

	// The drop is deferred after cleanup, so it runs first, whilst the
	// pool is still open; a t.Cleanup would run after cleanup had closed
	// the pool and leave the function behind for the next run.
	defer func() {
		if _, err := pool.Exec(context.Background(), `
			DROP TRIGGER IF EXISTS reject_object_name ON alerts;
			DROP FUNCTION IF EXISTS reject_object_name();
		`); err != nil {
			t.Logf("drop trigger: %v", err)
		}
	}()
	if _, err := pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION reject_object_name() RETURNS trigger
		LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'object_name is read-only in this test';
		END $$;
		CREATE OR REPLACE TRIGGER reject_object_name
		BEFORE UPDATE OF object_name
		ON alerts FOR EACH ROW EXECUTE FUNCTION reject_object_name();
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	metric := "pg_stat_connection_security.tls_below_13_count"
	ruleID := insertTestAlertRule(t, pool, "object_name_refresh_failure", metric, ">", 0, "info")
	connID := insertTestConnection(t, pool, "object-name-refresh-failure")
	value, threshold, operator := 1.0, 0.0, ">"
	alert := &database.Alert{
		AlertType:      "threshold",
		RuleID:         &ruleID,
		ConnectionID:   connID,
		ObjectName:     strPtr("pid 1 via TLSv1.2"),
		MetricName:     strPtr(metric),
		MetricValue:    &value,
		ThresholdValue: &threshold,
		Operator:       &operator,
		Severity:       "info",
		Title:          "object_name_refresh_failure",
		Description:    "test",
		Status:         "active",
		TriggeredAt:    time.Now(),
	}
	if err := ds.CreateAlert(ctx, alert); err != nil {
		t.Fatalf("create alert: %v", err)
	}

	rule := &database.AlertRule{ID: ruleID, Name: "object_name_refresh_failure", MetricName: metric}
	engine.triggerThresholdAlert(ctx, rule,
		thresholdViolation{3, threshold, operator, "info"},
		connID, nil, strPtr("pid 2 via TLSv1.2"), true)

	var object string
	var got float64
	if err := pool.QueryRow(ctx,
		`SELECT object_name, metric_value FROM alerts WHERE id = $1`,
		alert.ID).Scan(&object, &got); err != nil {
		t.Fatalf("read alert: %v", err)
	}
	if object != "pid 1 via TLSv1.2" {
		t.Errorf("object_name = %q, want the original", object)
	}
	if got != 3 {
		t.Errorf("metric_value = %v, want 3", got)
	}
}

// TestSameObjectName covers the nullable comparison the refresh relies on.
func TestSameObjectName(t *testing.T) {
	a, b := "a", "b"
	tests := []struct {
		x, y *string
		want bool
	}{
		{nil, nil, true},
		{&a, nil, false},
		{nil, &a, false},
		{&a, strPtr("a"), true},
		{&a, &b, false},
	}
	for _, tt := range tests {
		if got := sameObjectName(tt.x, tt.y); got != tt.want {
			t.Errorf("sameObjectName(%v, %v) = %v, want %v", tt.x, tt.y, got, tt.want)
		}
	}
}
