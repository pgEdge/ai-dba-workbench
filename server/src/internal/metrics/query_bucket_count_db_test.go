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
	"context"
	"fmt"
	"testing"
	"time"
)

// TestMetricsQueryBucketRows_Integration runs the raw and derived query
// builders over bucketCountCases and checks the rows PostgreSQL returns:
// BucketCount of them, the first at AlignedWindowStart, each one
// BucketWidth after the last, and the last a full width ending exactly
// at the window end, with no bucket at the end itself.
func TestMetricsQueryBucketRows_Integration(t *testing.T) {
	pool, closePool := newLatestRowsTestPool(t)
	defer closePool()
	_, cleanup := setupTimeSeriesFixture(t, pool)
	defer cleanup()
	ctx := context.Background()

	start := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	derived := []DerivedMetric{{
		OutputName: "seq_scan_delta", BaseColumn: "seq_scan",
		Kind: DerivedDelta,
	}}

	for _, tt := range bucketCountCases {
		end := start.Add(tt.span)
		raw, rawArgs, err := BuildMetricsQuery(timeSeriesTestProbe,
			[]string{"n_live_tup"}, map[string]string{"n_live_tup": "bigint"},
			1, start, end, tt.buckets, "avg", MetricFilters{})
		if err != nil {
			t.Fatalf("%s: BuildMetricsQuery: %v", tt.name, err)
		}
		der, derArgs, err := BuildDerivedMetricsQuery(timeSeriesTestProbe,
			derived, nil, nil, 1, start, end, tt.buckets, "avg",
			MetricFilters{}, time.Hour)
		if err != nil {
			t.Fatalf("%s: BuildDerivedMetricsQuery: %v", tt.name, err)
		}

		for _, q := range []struct {
			kind string
			sql  string
			args []any
		}{{"raw", raw, rawArgs}, {"derived", der, derArgs}} {
			t.Run(tt.name+"/"+q.kind, func(t *testing.T) {
				// The interval the SQL binds is the width the response
				// reports.
				if want := fmt.Sprintf("%d seconds",
					int(tt.wantWidth.Seconds())); q.args[0] != want {
					t.Errorf("bucket interval = %v, want %q", q.args[0], want)
				}

				rows, err := pool.Query(ctx, q.sql, q.args...)
				if err != nil {
					t.Fatalf("query: %v", err)
				}
				defer rows.Close()
				var times []time.Time
				for rows.Next() {
					vals, err := rows.Values()
					if err != nil {
						t.Fatalf("values: %v", err)
					}
					bt, ok := vals[0].(time.Time)
					if !ok {
						t.Fatalf("bucket_time is %T, want time.Time", vals[0])
					}
					times = append(times, bt)
				}
				if err := rows.Err(); err != nil {
					t.Fatalf("rows: %v", err)
				}

				if len(times) != tt.wantCount {
					t.Fatalf("got %d rows, want %d", len(times), tt.wantCount)
				}
				// The buckets are counted back from the end, so an even
				// window starts at its start and an uneven one up to a
				// width before it.
				if want := start.Add(-tt.wantLead); !times[0].Equal(want) {
					t.Errorf("first bucket at %s, want %s", times[0], want)
				}
				for i := 1; i < len(times); i++ {
					if gap := times[i].Sub(times[i-1]); gap != tt.wantWidth {
						t.Fatalf("bucket %d is %v after the last, want %v",
							i, gap, tt.wantWidth)
					}
				}
				last := times[len(times)-1]
				if !last.Before(end) {
					t.Errorf("last bucket at %s, want it before the end %s", last, end)
				}
				if !last.Add(tt.wantWidth).Equal(end) {
					t.Errorf("last bucket [%s, %s) does not end at the end %s",
						last, last.Add(tt.wantWidth), end)
				}
			})
		}
	}
}
