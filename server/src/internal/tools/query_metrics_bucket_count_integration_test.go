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
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// queryMetricsHeaderBuckets matches the bucket count and width in a
// query_metrics header line.
var queryMetricsHeaderBuckets = regexp.MustCompile(`\| Buckets: (\d+) x (\S+) \|`)

// TestQueryMetricsBucketCountIntegration checks that query_metrics
// returns the requested number of buckets (or fewer, when the width is
// rounded up to whole seconds) covering [time_start, time_end), and that
// the header's width is the spacing of the bucket times the SQL returned.
// The probe has one sample a minute from 00:00 to 01:00 inclusive.
func TestQueryMetricsBucketCountIntegration(t *testing.T) {
	f := newMarkedFixture(t)
	ctx := context.Background()

	for _, sql := range []string{
		`DROP TABLE IF EXISTS metrics.pg_sys_load_avg_info`,
		`CREATE TABLE metrics.pg_sys_load_avg_info (connection_id integer NOT NULL,
            collected_at timestamptz NOT NULL, load_avg_one_minute double precision,
            load_avg_five_minutes double precision)`,
	} {
		if _, err := f.pool.Exec(ctx, sql); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO metrics.pg_sys_load_avg_info
        SELECT $1, '2026-01-05T00:00:00Z'::timestamptz + n * interval '1 minute', 0.5, 0.25
        FROM generate_series(0, 60) n`, f.live); err != nil {
		t.Fatalf("seed samples: %v", err)
	}
	t.Cleanup(func() {
		if _, err := f.pool.Exec(context.Background(),
			`DROP TABLE IF EXISTS metrics.pg_sys_load_avg_info`); err != nil {
			t.Logf("drop pg_sys_load_avg_info: %v", err)
		}
	})

	stubInterval(t, time.Minute, nil)
	tool := asSuperuser(QueryMetricsTool(f.pool, testRBACChecker(t), nil))

	start := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		span      time.Duration
		buckets   int // zero leaves the default
		wantCount int
		wantWidth time.Duration
	}{
		{"500 over an hour", time.Hour, 500, 450, 8 * time.Second},
		{"7 over an hour", time.Hour, 7, 7, 515 * time.Second},
		{"1 over an hour", time.Hour, 1, 1, time.Hour},
		{"default over an hour", time.Hour, 0, 60, time.Minute},
		{"default over a week", 7 * 24 * time.Hour, 0, 56, 3 * time.Hour},
		{"500 over a week", 7 * 24 * time.Hour, 500, 500, 1210 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			end := start.Add(tt.span)
			args := map[string]any{
				"connection_id": float64(f.live),
				"probe_name":    "pg_sys_load_avg_info",
				"metrics":       "load_avg_one_minute",
				"time_start":    start.Format(time.RFC3339),
				"time_end":      end.Format(time.RFC3339),
			}
			if tt.buckets > 0 {
				args["buckets"] = float64(tt.buckets)
			}
			text, isErr := toolText(t, tool, args)
			if isErr {
				t.Fatalf("query_metrics error: %s", text)
			}

			m := queryMetricsHeaderBuckets.FindStringSubmatch(text)
			if m == nil {
				t.Fatalf("no bucket count in the header:\n%s", text)
			}
			count, err := strconv.Atoi(m[1])
			if err != nil {
				t.Fatalf("header count %q: %v", m[1], err)
			}
			width, err := time.ParseDuration(m[2])
			if err != nil {
				t.Fatalf("header width %q: %v", m[2], err)
			}
			if count != tt.wantCount || width != tt.wantWidth {
				t.Errorf("header = %d x %v, want %d x %v",
					count, width, tt.wantCount, tt.wantWidth)
			}
			if tt.buckets > 0 && count > tt.buckets {
				t.Errorf("%d buckets for %d requested", count, tt.buckets)
			}

			times := seriesBucketTimes(t, text)
			if len(times) != count {
				t.Fatalf("series has %d rows, header says %d", len(times), count)
			}
			if !times[0].Equal(start) {
				t.Errorf("first bucket at %s, want the start %s", times[0], start)
			}
			// The header's width is the width the SQL binned by.
			for i := 1; i < len(times); i++ {
				if gap := times[i].Sub(times[i-1]); gap != width {
					t.Fatalf("bucket %d is %v after the last, header says %v",
						i, gap, width)
				}
			}
			last := times[len(times)-1]
			if !last.Before(end) || last.Add(width).Before(end) {
				t.Errorf("last bucket [%s, %s) does not end the window at %s",
					last, last.Add(width), end)
			}
		})
	}
}

// seriesBucketTimes returns the bucket times of a query_metrics series,
// parsed as instants so that the zone they print in does not matter.
func seriesBucketTimes(t *testing.T, text string) []time.Time {
	t.Helper()
	_, body, ok := strings.Cut(text, "bucket_time\t")
	if !ok {
		t.Fatalf("no series in the result:\n%s", text)
	}
	lines := strings.Split(body, "\n")[1:]
	var times []time.Time
	for _, line := range lines {
		if line == "" {
			break
		}
		field, _, _ := strings.Cut(line, "\t")
		bt, err := time.Parse(time.RFC3339, field)
		if err != nil {
			t.Fatalf("bucket time %q: %v", field, err)
		}
		times = append(times, bt)
	}
	return times
}
