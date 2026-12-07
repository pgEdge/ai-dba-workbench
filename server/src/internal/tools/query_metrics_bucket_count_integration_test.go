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
		// wantLead is how far before time_start the first bucket
		// starts, so that the last one ends at time_end.
		wantLead time.Duration
	}{
		{"500 over an hour", time.Hour, 500, 450, 8 * time.Second, 0},
		{"7 over an hour", time.Hour, 7, 7, 515 * time.Second, 5 * time.Second},
		{"1 over an hour", time.Hour, 1, 1, time.Hour, 0},
		{"default over an hour", time.Hour, 0, 60, time.Minute, 0},
		{"default over a week", 7 * 24 * time.Hour, 0, 56, 3 * time.Hour, 0},
		{"500 over a week", 7 * 24 * time.Hour, 500, 500, 1210 * time.Second, 200 * time.Second},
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
			first := start.Add(-tt.wantLead)
			if !times[0].Equal(first) {
				t.Errorf("first bucket at %s, want %s", times[0], first)
			}
			// The header's window starts where the buckets do.
			if want := "| Time: " + first.Format(time.RFC3339) + " to "; !strings.Contains(text, want) {
				t.Errorf("header does not contain %q:\n%s", want, text)
			}
			// The header's width is the width the SQL binned by.
			for i := 1; i < len(times); i++ {
				if gap := times[i].Sub(times[i-1]); gap != width {
					t.Fatalf("bucket %d is %v after the last, header says %v",
						i, gap, width)
				}
			}
			last := times[len(times)-1]
			if !last.Add(width).Equal(end) {
				t.Errorf("last bucket [%s, %s) does not end the window at %s",
					last, last.Add(width), end)
			}
		})
	}

	// 4,560 seconds in 150 buckets is 148 of 31 seconds. Counted from
	// time_start the last would be 13:15:57 to 13:16:00 (here 01:00:27
	// to 01:00:30), too short to hold a sample; counted back from
	// time_end it is a full 31 seconds holding the 01:00:00 sample.
	t.Run("uneven window ends in a full bucket with its sample", func(t *testing.T) {
		end := start.Add(time.Hour + 30*time.Second)
		text, isErr := toolText(t, tool, map[string]any{
			"connection_id": float64(f.live),
			"probe_name":    "pg_sys_load_avg_info",
			"metrics":       "load_avg_one_minute",
			"time_start":    end.Add(-4560 * time.Second).Format(time.RFC3339),
			"time_end":      end.Format(time.RFC3339),
			"buckets":       float64(150),
		})
		if isErr {
			t.Fatalf("query_metrics error: %s", text)
		}
		times := seriesBucketTimes(t, text)
		if len(times) != 148 {
			t.Fatalf("got %d buckets, want 148", len(times))
		}
		last := times[len(times)-1]
		if want := end.Add(-31 * time.Second); !last.Equal(want) {
			t.Errorf("last bucket at %s, want %s", last, want)
		}
		_, body, _ := strings.Cut(text, "bucket_time\t")
		rows := strings.Split(strings.TrimSpace(strings.Split(body, "\n\n")[0]), "\n")
		if lastRow := rows[len(rows)-1]; !strings.HasSuffix(lastRow, "\t0.5") {
			t.Errorf("last bucket row %q, want the 01:00:00 sample 0.5", lastRow)
		}
	})

	// A 206-year window once overflowed the bucket count and reported
	// no data; in 2 buckets the second holds the samples.
	t.Run("a 206-year window finds the samples", func(t *testing.T) {
		end := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
		text, isErr := toolText(t, tool, map[string]any{
			"connection_id": float64(f.live),
			"probe_name":    "pg_sys_load_avg_info",
			"metrics":       "load_avg_one_minute",
			"time_start":    "1820-01-06T00:00:00Z",
			"time_end":      end.Format(time.RFC3339),
			"buckets":       float64(2),
		})
		if isErr || strings.HasPrefix(text, "No metrics data found") {
			t.Fatalf("query_metrics = %s", text)
		}
		times := seriesBucketTimes(t, text)
		if len(times) != 2 {
			t.Fatalf("got %d buckets, want 2", len(times))
		}
		if times[0].After(end) {
			t.Errorf("first bucket %s is after the end %s", times[0], end)
		}
	})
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
