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
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/pgedge/ai-workbench/server/internal/metrics"
)

const (
	// queryMetricsDefaultBuckets is the most buckets a call that omits
	// buckets gets: enough to place a spike within an hour over a day
	// and within three hours over a week, while a series of one metric
	// stays near 2,000 characters.
	queryMetricsDefaultBuckets = 60

	// queryMetricsSeriesMetrics is the most metrics whose series a call
	// gets without naming them or setting series.
	queryMetricsSeriesMetrics = 8

	// queryMetricsDigits is the number of significant digits a value
	// keeps.
	queryMetricsDigits = 6
)

// queryMetricsBucketWidths are the widths a default bucket count is
// chosen from, so that buckets fall on round times.
var queryMetricsBucketWidths = []time.Duration{
	time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute,
	15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour,
	3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour,
	48 * time.Hour, 7 * 24 * time.Hour,
}

// queryMetricsDefaultBucketCount returns the bucket count for a window
// of span when the caller gives none: the narrowest round width that
// keeps the count at queryMetricsDefaultBuckets or below and is no
// narrower than the probe's collection interval, since a narrower
// bucket is empty more often than not.
func queryMetricsDefaultBucketCount(span, probeInterval time.Duration) int {
	floor := max(span/queryMetricsDefaultBuckets, probeInterval)
	width := floor
	for _, w := range queryMetricsBucketWidths {
		if w >= floor {
			width = w
			break
		}
	}
	return max(int((span+width-1)/width), 1)
}

// metricSummary holds one metric's figures over the buckets with a
// value for it. rise is the largest change from one such bucket to the
// next, the step a spike in a counter shows.
type metricSummary struct {
	count          int
	min, max, sum  float64
	last           float64
	minAt, maxAt   time.Time
	rise           float64
	riseAt         time.Time
	hasRise        bool
	minRaw, maxRaw any
	lastRaw        any
}

// summarizeMetrics returns a summary per metric column of rows, which
// hold one value per metric for the bucket at the same index of times.
// Values that are not numbers are left out.
func summarizeMetrics(times []time.Time, rows [][]any, metricCount int) []metricSummary {
	out := make([]metricSummary, metricCount)
	for r, row := range rows {
		for i := range metricCount {
			f, ok := metrics.ToFloat64(row[i])
			if !ok {
				continue
			}
			s := &out[i]
			at := times[r]
			if s.count == 0 || f < s.min {
				s.min, s.minAt, s.minRaw = f, at, row[i]
			}
			if s.count == 0 || f > s.max {
				s.max, s.maxAt, s.maxRaw = f, at, row[i]
			}
			if s.count > 0 {
				step := f - s.last
				if !s.hasRise || step > s.rise {
					s.rise, s.riseAt, s.hasRise = step, at, true
				}
			}
			s.count++
			s.sum += f
			s.last, s.lastRaw = f, row[i]
		}
	}
	return out
}

// writeMetricsSummary writes one summary row per metric.
func writeMetricsSummary(sb *strings.Builder, cols []string, sums []metricSummary) {
	sb.WriteString("metric\tmin\tmin_at\tmax\tmax_at\tavg\tlast\trise\trise_at\n")
	for i, col := range cols {
		s := sums[i]
		sb.WriteString(col)
		if s.count == 0 {
			sb.WriteString("\t\t\t\t\t\t\t\t\n")
			continue
		}
		fields := []string{
			roundedMetricValue(s.minRaw), bucketTimeText(s.minAt),
			roundedMetricValue(s.maxRaw), bucketTimeText(s.maxAt),
			roundFloat(s.sum / float64(s.count)), roundedMetricValue(s.lastRaw),
			"", "",
		}
		if s.hasRise {
			fields[6], fields[7] = roundFloat(s.rise), bucketTimeText(s.riseAt)
		}
		for _, f := range fields {
			sb.WriteString("\t")
			sb.WriteString(f)
		}
		sb.WriteString("\n")
	}
}

// bucketTimeText formats a bucket time for the summary and the series.
func bucketTimeText(t time.Time) string {
	return t.Format(time.RFC3339)
}

// roundedMetricValue formats a metric value as formatMetricValue does,
// with floating-point and fractional numeric values rounded to
// queryMetricsDigits significant digits: an average of integer counters
// otherwise carries seventeen.
func roundedMetricValue(v any) string {
	if ptr, ok := v.(*any); ok && ptr != nil {
		v = *ptr
	}
	switch x := v.(type) {
	case float64:
		return roundFloat(x)
	case float32:
		return roundFloat(float64(x))
	case pgtype.Numeric:
		if x.Valid && !x.NaN && x.InfinityModifier == pgtype.Finite && x.Exp < 0 {
			if f, ok := metrics.ToFloat64(x); ok {
				return roundFloat(f)
			}
		}
	}
	return formatMetricValue(v)
}

// roundFloat formats f to queryMetricsDigits significant digits without
// an exponent, dropping trailing zeros; a value of a million or more
// keeps its integer digits.
func roundFloat(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	if f == 0 {
		return "0"
	}
	decimals := queryMetricsDigits - 1 - int(math.Floor(math.Log10(math.Abs(f))))
	decimals = min(max(decimals, 0), 15)
	s := strconv.FormatFloat(f, 'f', decimals, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		s = "0"
	}
	return s
}

// shortDuration formats d without zero trailing units: "3h", "1h30m",
// "45s".
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// seriesOmittedNote tells the caller how to get the series it was not
// given.
func seriesOmittedNote(metricCount int) string {
	return fmt.Sprintf("Series left out for %d metrics: name up to %d in metrics, "+
		"or set series true, for the value in each bucket.\n",
		metricCount, queryMetricsSeriesMetrics)
}
