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
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestQueryMetricsSummaryIntegration checks the summary that heads every
// query_metrics result, the default bucket count, and when the
// per-bucket series is included. pg_stat_database here has more metrics
// than queryMetricsSeriesMetrics and pg_sys_load_avg_info fewer.
func TestQueryMetricsSummaryIntegration(t *testing.T) {
	f := newMarkedFixture(t)
	ctx := context.Background()

	wideCols := []string{"numbackends", "xact_commit", "xact_rollback", "blks_read",
		"blks_hit", "tup_returned", "tup_fetched", "tup_inserted", "tup_updated"}
	for _, sql := range []string{
		`DROP TABLE IF EXISTS metrics.pg_stat_database`,
		`CREATE TABLE metrics.pg_stat_database (connection_id integer NOT NULL,
            collected_at timestamptz NOT NULL, database_name text NOT NULL, datname text,
            numbackends integer, xact_commit bigint, xact_rollback bigint, blks_read bigint,
            blks_hit bigint, tup_returned bigint, tup_fetched bigint, tup_inserted bigint,
            tup_updated bigint)`,
		`DROP TABLE IF EXISTS metrics.pg_sys_load_avg_info`,
		`CREATE TABLE metrics.pg_sys_load_avg_info (connection_id integer NOT NULL,
            collected_at timestamptz NOT NULL, load_avg_one_minute double precision,
            load_avg_five_minutes double precision)`,
		// A sample every five minutes for a day; numbackends is 10
		// except for one sample of 100 at 10:10, and xact_commit grows
		// by 5 a sample except for a jump of 500 at 15:00.
		`INSERT INTO metrics.pg_stat_database
            SELECT $1, t, 'app', 'app',
                CASE WHEN t = '2026-01-05T10:10:00Z' THEN 100 ELSE 10 END,
                1000 + 5 * n + CASE WHEN t >= '2026-01-05T15:00:00Z' THEN 500 ELSE 0 END,
                0, 0, 0, 0, 0, 0, 0
            FROM generate_series(0, 287) n,
                LATERAL (SELECT '2026-01-05T00:00:00Z'::timestamptz + n * interval '5 minutes' AS t) s`,
		`INSERT INTO metrics.pg_sys_load_avg_info
            SELECT $1, '2026-01-05T00:00:00Z'::timestamptz + n * interval '5 minutes', 0.5, 0.25
            FROM generate_series(0, 287) n`,
	} {
		var err error
		if strings.Contains(sql, "$1") {
			_, err = f.pool.Exec(ctx, sql, f.live)
		} else {
			_, err = f.pool.Exec(ctx, sql)
		}
		if err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	t.Cleanup(func() {
		for _, sql := range []string{`DROP TABLE IF EXISTS metrics.pg_stat_database`,
			`DROP TABLE IF EXISTS metrics.pg_sys_load_avg_info`} {
			if _, err := f.pool.Exec(context.Background(), sql); err != nil {
				t.Logf("%s: %v", sql, err)
			}
		}
	})

	stubInterval(t, 5*time.Minute, nil)
	tool := asSuperuser(QueryMetricsTool(f.pool, testRBACChecker(t), nil))
	day := func(extra map[string]any) map[string]any {
		a := map[string]any{"connection_id": float64(f.live), "probe_name": "pg_stat_database",
			"time_start": "2026-01-05T00:00:00Z", "time_end": "2026-01-06T00:00:00Z"}
		for k, v := range extra {
			a[k] = v
		}
		return a
	}

	// at gives the printed form of a bucket time on 2026-01-05 (UTC),
	// which pgx decodes in the local zone.
	at := func(hhmm string) string {
		bt, err := time.Parse(time.RFC3339, "2026-01-05T"+hhmm+":00Z")
		if err != nil {
			t.Fatalf("bucket time %q: %v", hhmm, err)
		}
		return bt.Local().Format(time.RFC3339)
	}

	tests := []struct {
		name       string
		args       map[string]any
		wantSeries bool
		want       []string
		notWant    []string
	}{
		{
			name: "wide probe, defaults: summary only",
			args: day(nil),
			want: []string{
				"| Buckets: 49 x 30m | Aggregation: avg\n",
				"48 of 49 buckets hold data",
				"each the avg of its samples",
				"peak: the highest single sample",
				// The 10:00 bucket averages five samples of 10 and one of
				// 100; the peak keeps the 100.
				"numbackends\t10\t" + at("00:00") + "\t25\t" + at("10:00") + "\t10.3125\t10\t15\t" + at("10:00") +
					"\t100\t" + at("10:00") + "\n",
				// 6 samples of +5 a bucket, then the jump of 500.
				"xact_commit\t1012.5\t" + at("00:00") + "\t2922.5\t" + at("23:30") + "\t",
				"\t530\t" + at("15:00") + "\t2935\t" + at("23:30") + "\n",
				"Series left out for 9 metrics",
			},
		},
		{
			name:       "wide probe, metrics named",
			args:       day(map[string]any{"metrics": "numbackends, xact_commit"}),
			wantSeries: true,
			want: []string{
				"bucket_time\tnumbackends\txact_commit\n",
				at("10:00") + "\t25\t1",
				"(49 rows)",
			},
		},
		{
			name:       "wide probe, series true",
			args:       day(map[string]any{"series": true}),
			wantSeries: true,
			want:       []string{"bucket_time\t" + strings.Join(wideCols, "\t") + "\n"},
		},
		{
			name: "explicit buckets keep their count",
			args: day(map[string]any{"buckets": float64(150), "metrics": "numbackends", "series": false}),
			want: []string{"| Buckets: 151 x 9m36s |", "numbackends\t"},
		},
		{
			name: "aggregation max: no separate peak",
			args: day(map[string]any{"metrics": "numbackends", "aggregation": "max", "series": false}),
			want: []string{
				"rise_at\n",
				"numbackends\t10\t" + at("00:00") + "\t100\t" + at("10:00") + "\t",
			},
			notWant: []string{"peak"},
		},
		{
			name: "aggregation last: peak from the same query",
			args: day(map[string]any{"metrics": "numbackends", "aggregation": "last", "series": false}),
			want: []string{
				"rise_at\tpeak\tpeak_at\n",
				"each the last of its samples",
				"\t100\t" + at("10:00") + "\n",
			},
		},
		{
			name:       "narrow probe, defaults: series",
			args:       day(map[string]any{"probe_name": "pg_sys_load_avg_info"}),
			wantSeries: true,
			want:       []string{"load_avg_one_minute\t0.5\t", "bucket_time\tload_avg_one_minute\tload_avg_five_minutes\n"},
		},
		{
			name: "narrow probe, series false",
			args: day(map[string]any{"probe_name": "pg_sys_load_avg_info", "series": false}),
			want: []string{"load_avg_five_minutes\t0.25\t"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, isErr := toolText(t, tool, tt.args)
			if isErr {
				t.Fatalf("query_metrics error: %s", text)
			}
			if !strings.HasPrefix(text, "Probe: ") {
				t.Errorf("result does not start with the header line:\n%s", text)
			}
			if got := strings.Contains(text, "bucket_time\t"); got != tt.wantSeries {
				t.Errorf("series present = %v, want %v:\n%s", got, tt.wantSeries, text)
			}
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("result lacks %q:\n%s", w, text)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(text, w) {
					t.Errorf("result holds %q:\n%s", w, text)
				}
			}
		})
	}

	t.Run("interval metric reads in seconds", func(t *testing.T) {
		for _, sql := range []string{
			`DROP TABLE IF EXISTS metrics.pg_stat_replication`,
			`CREATE TABLE metrics.pg_stat_replication (connection_id integer NOT NULL,
                collected_at timestamptz NOT NULL, replay_lag interval)`,
			// Lag is 1s, except 45.25s at 10:10.
			`INSERT INTO metrics.pg_stat_replication
                SELECT $1, t, CASE WHEN t = '2026-01-05T10:10:00Z'
                    THEN interval '45.25 seconds' ELSE interval '1 second' END
                FROM generate_series(0, 287) n,
                    LATERAL (SELECT '2026-01-05T00:00:00Z'::timestamptz + n * interval '5 minutes' AS t) s`,
		} {
			var err error
			if strings.Contains(sql, "$1") {
				_, err = f.pool.Exec(ctx, sql, f.live)
			} else {
				_, err = f.pool.Exec(ctx, sql)
			}
			if err != nil {
				t.Fatalf("seed: %v\n%s", err, sql)
			}
		}
		t.Cleanup(func() {
			if _, err := f.pool.Exec(context.Background(), `DROP TABLE IF EXISTS metrics.pg_stat_replication`); err != nil {
				t.Logf("drop pg_stat_replication: %v", err)
			}
		})
		for _, agg := range []string{"avg", "max"} {
			text, isErr := toolText(t, tool, day(map[string]any{
				"probe_name": "pg_stat_replication", "aggregation": agg, "series": false}))
			if isErr {
				t.Fatalf("%s: query_metrics error: %s", agg, text)
			}
			want := "interval metrics are in seconds"
			if agg == "avg" {
				// Six samples of 1s and one of 45.25s average 8.375s.
				want = "replay_lag\t1\t" + at("00:00") + "\t8.375\t" + at("10:00") +
					"\t1.15365\t1\t7.375\t" + at("10:00") + "\t45.25\t" + at("10:00") + "\n"
			} else if !strings.Contains(text, "replay_lag\t1\t"+at("00:00")+"\t45.25\t"+at("10:00")+"\t1.92188\t1\t") {
				t.Errorf("max: interval figures not all in seconds:\n%s", text)
			}
			if !strings.Contains(text, want) {
				t.Errorf("%s: result lacks %q:\n%s", agg, want, text)
			}
		}
	})

	t.Run("aggregation last keeps a peak whose last sample is NULL", func(t *testing.T) {
		for _, sql := range []string{
			`DROP TABLE IF EXISTS metrics.pg_stat_replication`,
			`CREATE TABLE metrics.pg_stat_replication (connection_id integer NOT NULL,
                collected_at timestamptz NOT NULL, replay_lag interval)`,
			// A 45.25s lag at 10:10, then NULL once the replica catches up.
			`INSERT INTO metrics.pg_stat_replication VALUES
                ($1, '2026-01-05T10:10:00Z', interval '45.25 seconds'),
                ($1, '2026-01-05T10:15:00Z', NULL)`,
		} {
			var err error
			if strings.Contains(sql, "$1") {
				_, err = f.pool.Exec(ctx, sql, f.live)
			} else {
				_, err = f.pool.Exec(ctx, sql)
			}
			if err != nil {
				t.Fatalf("seed: %v\n%s", err, sql)
			}
		}
		t.Cleanup(func() {
			if _, err := f.pool.Exec(context.Background(), `DROP TABLE IF EXISTS metrics.pg_stat_replication`); err != nil {
				t.Logf("drop pg_stat_replication: %v", err)
			}
		})
		text, isErr := toolText(t, tool, day(map[string]any{
			"probe_name": "pg_stat_replication", "aggregation": "last", "series": false}))
		if isErr {
			t.Fatalf("query_metrics error: %s", text)
		}
		for _, w := range []string{
			"1 of 49 buckets hold data",
			"replay_lag" + strings.Repeat("\t", 9) + "45.25\t" + at("10:00") + "\n",
		} {
			if !strings.Contains(text, w) {
				t.Errorf("result lacks %q:\n%s", w, text)
			}
		}
	})

	t.Run("window without data", func(t *testing.T) {
		text, isErr := toolText(t, tool, day(map[string]any{
			"time_start": "2025-01-05T00:00:00Z", "time_end": "2025-01-06T00:00:00Z"}))
		if isErr || !strings.HasPrefix(text, "No metrics data found for probe 'pg_stat_database'") {
			t.Errorf("empty window = %q (error %v), want the no-data message", text, isErr)
		}
	})

	t.Run("invalid series", func(t *testing.T) {
		text, isErr := toolText(t, tool, day(map[string]any{"series": "yes"}))
		if !isErr || !strings.Contains(text, "'series'") {
			t.Errorf("series=\"yes\" = %q (error %v), want a parameter error", text, isErr)
		}
	})

	t.Run("default floored at the probe interval", func(t *testing.T) {
		stubInterval(t, 2*time.Hour, nil)
		text, _ := toolText(t, tool, day(nil))
		if !strings.Contains(text, "| Buckets: 13 x 2h |") {
			t.Errorf("2h probe interval: want 2h buckets:\n%s", text)
		}
	})

	t.Run("interval lookup failure keeps the default", func(t *testing.T) {
		stubInterval(t, 0, errors.New("no probe_configs"))
		text, _ := toolText(t, tool, day(nil))
		if !strings.Contains(text, "| Buckets: 49 x 30m |") {
			t.Errorf("failed lookup: want 30m buckets:\n%s", text)
		}
	})
}

// stubInterval makes query_metrics see interval, or err, as the probe's
// collection interval for the rest of the test.
func stubInterval(t *testing.T, interval time.Duration, err error) {
	t.Helper()
	prev := queryMetricsProbeInterval
	queryMetricsProbeInterval = func(context.Context, *pgxpool.Pool, string, []int) (time.Duration, error) {
		return interval, err
	}
	t.Cleanup(func() { queryMetricsProbeInterval = prev })
}
