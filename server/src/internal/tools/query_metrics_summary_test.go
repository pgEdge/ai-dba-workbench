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
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/pgedge/ai-workbench/server/internal/metrics"
)

func TestQueryMetricsDefaultBucketCount(t *testing.T) {
	day := 24 * time.Hour
	tests := []struct {
		name     string
		span     time.Duration
		interval time.Duration
		want     int
	}{
		{"1h, 5-minute probe", time.Hour, 5 * time.Minute, 12},
		{"1h, 30-second probe", time.Hour, 30 * time.Second, 60},
		{"1h, interval unknown", time.Hour, 0, 60},
		{"1h, 10-minute probe", time.Hour, 10 * time.Minute, 6},
		{"24h", day, 5 * time.Minute, 48},
		{"7d", 7 * day, 5 * time.Minute, 56},
		{"30d", 30 * day, 5 * time.Minute, 60},
		{"365d uses a week", 365 * day, 0, 52},
		{"beyond the widest width", 3650 * day, 0, 60},
		{"empty window", 0, 0, 1},
		{"probe slower than the window", time.Hour, 2 * time.Hour, 1},
		{"uneven span", 50 * time.Minute, 0, 50},
		// Rounding the count up would halve the width to 45m and 30.5s,
		// below the probe interval.
		{"90m at an hourly probe", 90 * time.Minute, time.Hour, 1},
		{"61s at a 60s probe", 61 * time.Second, time.Minute, 1},
		{"2h59m at an hourly probe", 179 * time.Minute, time.Hour, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := queryMetricsDefaultBucketCount(tt.span, tt.interval); got != tt.want {
				t.Errorf("queryMetricsDefaultBucketCount(%v, %v) = %d, want %d",
					tt.span, tt.interval, got, tt.want)
			}
			if tt.span == 0 {
				return
			}
			// The query returns BucketCount rows of BucketWidth: the
			// default count must survive the width's rounding up, and
			// the width must not fall below the probe interval.
			start := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
			end := start.Add(tt.span)
			if got := metrics.BucketCount(start, end, tt.want); got != tt.want {
				t.Errorf("BucketCount over %v in %d = %d, want %d", tt.span, tt.want, got, tt.want)
			}
			if w := metrics.BucketWidth(start, end, tt.want); w < min(tt.interval, tt.span) {
				t.Errorf("BucketWidth over %v in %d = %v, below the %v probe", tt.span, tt.want, w, tt.interval)
			}
		})
	}
}

func TestRoundFloat(t *testing.T) {
	tests := []struct {
		in   float64
		want string
	}{
		{0, "0"},
		{12.0, "12"},
		{11.98076923076923, "11.9808"},
		{1956548.2115384615, "1956548"},
		{17438889.562440507, "17438890"},
		{22242.80395796024, "22242.8"},
		{0.000123456789, "0.000123457"},
		{-3.14159265, "-3.14159"},
		{-0.0000001, "-0.0000001"},
		{1e-20, "0"},
		{math.NaN(), "NaN"},
		{math.Inf(1), "+Inf"},
	}
	for _, tt := range tests {
		if got := roundFloat(tt.in); got != tt.want {
			t.Errorf("roundFloat(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestRoundedMetricValue(t *testing.T) {
	var wrapped any = 2.123456789
	tests := []struct {
		name string
		in   any
		want string
	}{
		{"nil", nil, ""},
		{"float64", 1.23456789, "1.23457"},
		{"float32", float32(0.5), "0.5"},
		{"pointer", &wrapped, "2.12346"},
		{"integer", int64(123456789), "123456789"},
		{"whole numeric kept", pgtype.Numeric{Int: big.NewInt(123456789), Valid: true}, "123456789"},
		{"fractional numeric rounded", pgtype.Numeric{Int: big.NewInt(1234567891), Exp: -4, Valid: true}, "123457"},
		{"NaN numeric", pgtype.Numeric{NaN: true, Valid: true}, "NaN"},
		{"text", "x", "x"},
		{"interval as seconds", pgtype.Interval{Microseconds: 45250000, Valid: true}, "45.25"},
		{"interval with days", pgtype.Interval{Days: 1, Microseconds: 1500000, Valid: true}, "86401.5"},
		{"invalid interval", pgtype.Interval{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := roundedMetricValue(tt.in); got != tt.want {
				t.Errorf("roundedMetricValue(%v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestShortDuration(t *testing.T) {
	tests := []struct {
		in   time.Duration
		want string
	}{
		{3 * time.Hour, "3h"},
		{30 * time.Minute, "30m"},
		{90 * time.Minute, "1h30m"},
		{24 * time.Second, "24s"},
		{time.Hour + 30*time.Second, "1h0m30s"},
	}
	for _, tt := range tests {
		if got := shortDuration(tt.in); got != tt.want {
			t.Errorf("shortDuration(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSummarizeAndWriteMetrics(t *testing.T) {
	t0 := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	times := []time.Time{t0, t0.Add(time.Hour), t0.Add(2 * time.Hour), t0.Add(3 * time.Hour)}
	// Columns: a gauge with a spike, a counter, one with no data, and
	// one holding only text.
	rows := [][]any{
		{10.0, int64(100), nil, "x"},
		{40.0, int64(110), nil, "y"},
		{nil, nil, nil, nil},
		{12.5, int64(200), nil, "z"},
	}
	cols := []string{"gauge", "counter", "empty", "label"}
	sums := summarizeMetrics(times, rows, len(cols))

	var sb strings.Builder
	writeMetricsSummary(&sb, cols, sums, nil)
	got := strings.Split(strings.TrimSuffix(sb.String(), "\n"), "\n")
	want := []string{
		"metric\tmin\tmin_at\tmax\tmax_at\tavg\tlast\trise\trise_at",
		"gauge\t10\t2026-01-05T00:00:00Z\t40\t2026-01-05T01:00:00Z\t20.8333\t12.5\t30\t2026-01-05T01:00:00Z",
		"counter\t100\t2026-01-05T00:00:00Z\t200\t2026-01-05T03:00:00Z\t136.667\t200\t90\t2026-01-05T03:00:00Z",
		"empty\t\t\t\t\t\t\t\t",
		"label\t\t\t\t\t\t\t\t",
	}
	if len(got) != len(want) {
		t.Fatalf("summary has %d lines, want %d:\n%s", len(got), len(want), sb.String())
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, got[i], want[i])
		}
	}

	// One value: no rise to report.
	one := summarizeMetrics(times[:1], rows[:1], 1)
	sb.Reset()
	writeMetricsSummary(&sb, cols[:1], one, nil)
	if !strings.HasSuffix(sb.String(), "\t10\t10\t\t\n") {
		t.Errorf("single-bucket summary = %q, want empty rise fields", sb.String())
	}
}

func TestSeriesOmittedNote(t *testing.T) {
	got := seriesOmittedNote(24)
	for _, want := range []string{"24 metrics", "up to 8", "series true"} {
		if !strings.Contains(got, want) {
			t.Errorf("seriesOmittedNote(24) = %q, want it to contain %q", got, want)
		}
	}
}

func TestWriteMetricsSummaryPeaks(t *testing.T) {
	t0 := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	times := []time.Time{t0, t0.Add(30 * time.Minute)}
	// Bucket averages hide a short spike that the bucket maxima keep.
	avgs := [][]any{{10.0, nil}, {48.0, nil}}
	maxes := [][]any{{12.0, nil}, {180.0, nil}}
	cols := []string{"numbackends", "empty"}

	var sb strings.Builder
	writeMetricsSummary(&sb, cols, summarizeMetrics(times, avgs, 2), summarizeMetrics(times, maxes, 2))
	want := "metric\tmin\tmin_at\tmax\tmax_at\tavg\tlast\trise\trise_at\tpeak\tpeak_at\n" +
		"numbackends\t10\t2026-01-05T00:00:00Z\t48\t2026-01-05T00:30:00Z\t29\t48\t38\t2026-01-05T00:30:00Z" +
		"\t180\t2026-01-05T00:30:00Z\n" +
		"empty\t\t\t\t\t\t\t\t\t\t\n"
	if got := sb.String(); got != want {
		t.Errorf("summary =\n%q\nwant\n%q", got, want)
	}
}

func TestMetricsSummaryIntro(t *testing.T) {
	tests := []struct {
		name      string
		agg       string
		peaks     bool
		intervals bool
		want      []string
		dontWant  []string
	}{
		{"avg with peaks", "avg", true, false,
			[]string{"47 of 49 buckets", "of the 30m bucket values, each the avg of its samples",
				"peak: the highest single sample"},
			[]string{"seconds"}},
		{"max with intervals", "max", false, true,
			[]string{"each the max of its samples", "interval metrics are in seconds"},
			[]string{"peak"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := metricsSummaryIntro(47, 49, 30*time.Minute, tt.agg, tt.peaks, tt.intervals)
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("intro %q lacks %q", got, w)
				}
			}
			for _, w := range tt.dontWant {
				if strings.Contains(got, w) {
					t.Errorf("intro %q has %q", got, w)
				}
			}
		})
	}
}

func TestHasIntervalMetric(t *testing.T) {
	types := map[string]string{"lag": "interval", "n": "bigint"}
	if !hasIntervalMetric([]string{"n", "lag"}, types) {
		t.Error("hasIntervalMetric with an interval column = false")
	}
	if hasIntervalMetric([]string{"n"}, types) {
		t.Error("hasIntervalMetric without an interval column = true")
	}
}

func TestSplitPeakColumns(t *testing.T) {
	rows := [][]any{{1, 2, 10, 20}, {nil, nil, nil, nil}}
	values, peaks := splitPeakColumns(rows, 2)
	wantValues := [][]any{{1, 2}, {nil, nil}}
	wantPeaks := [][]any{{10, 20}, {nil, nil}}
	for i := range rows {
		for j := 0; j < 2; j++ {
			if values[i][j] != wantValues[i][j] || peaks[i][j] != wantPeaks[i][j] {
				t.Errorf("row %d col %d: value %v peak %v, want %v and %v",
					i, j, values[i][j], peaks[i][j], wantValues[i][j], wantPeaks[i][j])
			}
		}
		if len(values[i]) != 2 || len(peaks[i]) != 2 {
			t.Errorf("row %d: %d values and %d peaks, want 2 each", i, len(values[i]), len(peaks[i]))
		}
		// An append to a bucket's values must not overwrite its peaks.
		_ = append(values[i], "x")
		if peaks[i][0] != wantPeaks[i][0] {
			t.Errorf("row %d: append to values overwrote peak: %v", i, peaks[i][0])
		}
	}
}
