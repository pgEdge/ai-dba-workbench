/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

package metrics

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBuildMetricsPeakQuery(t *testing.T) {
	start := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	cols := []string{"numbackends", "replay_lag"}
	types := map[string]string{"numbackends": "integer", "replay_lag": "interval"}
	filters := MetricFilters{DatabaseName: "app", DatabaseColumn: "datname"}

	plain, plainArgs, err := BuildMetricsQuery("pg_stat_database", cols, types,
		1, start, end, 48, "avg", filters)
	if err != nil {
		t.Fatalf("BuildMetricsQuery: %v", err)
	}
	peak, peakArgs, err := BuildMetricsPeakQuery("pg_stat_database", cols, types,
		1, start, end, 48, "avg", filters)
	if err != nil {
		t.Fatalf("BuildMetricsPeakQuery: %v", err)
	}

	if strings.Contains(plain, "peak:") {
		t.Errorf("plain query selects peaks:\n%s", plain)
	}
	if !reflect.DeepEqual(plainArgs, peakArgs) {
		t.Errorf("args differ: plain %v, peak %v", plainArgs, peakArgs)
	}

	// The peak query is the plain one with each column's max appended
	// after the aggregated columns, in both the CTE and the result; an
	// interval's max stays an interval, as aggregation max gives it.
	want := strings.Replace(plain,
		`AS "replay_lag"
`, `AS "replay_lag", max("numbackends") AS "peak:numbackends", max("replay_lag") AS "peak:replay_lag"
`, 1)
	want = strings.Replace(want,
		`data_buckets."replay_lag"
`, `data_buckets."replay_lag", data_buckets."peak:numbackends", data_buckets."peak:replay_lag"
`, 1)
	if want == plain {
		t.Fatalf("plain query lacks the expected column lists:\n%s", plain)
	}
	if peak != want {
		t.Errorf("peak query =\n%s\nwant\n%s", peak, want)
	}
	// The peaks cover the same half-open window as the bucket values.
	for _, bound := range []string{"collected_at < $4", "g.bucket_time < $4::timestamptz"} {
		if !strings.Contains(peak, bound) {
			t.Errorf("peak query lacks %q:\n%s", bound, peak)
		}
	}

	t.Run("refuses an unvalidated aggregation", func(t *testing.T) {
		_, _, err := BuildMetricsPeakQuery("pg_stat_database", cols, types,
			1, start, end, 48, "avg); --", filters)
		if err == nil || !strings.Contains(err.Error(), "invalid aggregation") {
			t.Errorf("error = %v, want an invalid aggregation", err)
		}
	})
}
