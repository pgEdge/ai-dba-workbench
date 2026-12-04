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
	"strings"

	"github.com/pgedge/ai-workbench/pkg/anomaly"
)

// alertMetricSourceLegend explains the query_metrics_source values that
// get_alert_rules and get_metric_baselines print beside alert metric
// names. Shown bare, those names were passed to query_metrics as a probe
// and column and rejected.
const alertMetricSourceLegend = "query_metrics_source: alert metrics are computed by the alerter, " +
	"not stored columns; pass this probe:metrics to query_metrics instead " +
	"(~ a stand-in, not the same value; none: query_metrics cannot return it, " +
	"use get_metric_baselines or get_alert_history)."

// alertMetricNamesNote follows a bare list of alert metric names.
const alertMetricNamesNote = "These alert metrics are computed by the alerter, not query_metrics columns; " +
	"get_alert_rules gives each one's query_metrics_source."

// alertMetricSource returns the query_metrics source of an alert
// metric, or "" for a name the alerter does not compute.
func alertMetricSource(name string) string {
	src, ok := anomaly.Source(name)
	if !ok {
		return ""
	}
	return src.String()
}

// alertMetricSourcesSection lists the source of each alert metric in
// names once, in first-seen order, after the legend; it is "" when no
// name has a source.
func alertMetricSourcesSection(names []string) string {
	var sb strings.Builder
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		if src := alertMetricSource(name); src != "" {
			sb.WriteString(name + "\t" + src + "\n")
		}
	}
	if sb.Len() == 0 {
		return ""
	}
	return "\n" + alertMetricSourceLegend + "\n" + sb.String()
}
