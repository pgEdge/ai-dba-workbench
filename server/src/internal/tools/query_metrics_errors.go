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
	"sort"
	"strings"

	"github.com/pgedge/ai-workbench/pkg/anomaly"
	"github.com/pgedge/ai-workbench/server/internal/metrics"
)

// The alert analysis flow offers query_metrics without list_probes or
// describe_probe, so a name error must carry the valid names itself.
// Up to validNamesListAll names are listed in full; beyond that only
// the validNamesClosest closest, with the total.
const (
	validNamesListAll = 40
	validNamesClosest = 10
)

// maxReportedMetrics caps how many distinct unknown metric names one
// error reports and ranks columns against; each ranking costs an edit
// distance per column, and a request body can carry a great many names.
const maxReportedMetrics = 10

// maxEchoedNameLen bounds how much of a caller-supplied name an error
// repeats back.
const maxEchoedNameLen = 80

// maxRankedNameLen bounds the bytes of a name that ranking compares.
// PostgreSQL identifiers are at most 63 bytes, so a longer name can
// never match and its tail only adds edit-distance cost.
const maxRankedNameLen = 64

// probeNotFoundMessage is the error for a probe_name that names no
// probe, listing the valid probe names closest first.
func probeNotFoundMessage(probe string, valid []string) string {
	msg := fmt.Sprintf("Probe '%s' not found.", echoName(probe))
	if len(valid) == 0 {
		return msg + " Use list_probes to see available probes."
	}
	return msg + " " + validNamesSentence([]string{probe}, valid, "probe names",
		"list_probes lists them all")
}

// invalidProbeNameMessage is the error for a probe_name that is not an
// identifier. A dotted name is usually probe.metric, so it is split for
// the example, unless it is an alert metric, whose source is named.
func invalidProbeNameMessage(probe string) string {
	msg := fmt.Sprintf("Invalid probe name %q. Probe names must contain only letters, numbers, and underscores",
		echoName(probe))
	if src, ok := anomaly.Source(probe); ok {
		return strings.Join(append([]string{msg + "."},
			derivedMetricsSentences([]derivedMetric{{name: probe, src: src}})...), " ")
	}
	if p, m, ok := strings.Cut(probe, "."); ok && metrics.IsValidIdentifier(p) && metrics.IsValidIdentifier(m) {
		return msg + fmt.Sprintf(": pass the probe and the column separately, e.g. probe_name=%q, metrics=%q.",
			echoName(p), echoName(m))
	}
	return msg + "."
}

// metricNamesError is the error for the requested metrics that the
// probe does not have as columns, all of them at once so that one retry
// can fix every name. cols are the probe's metric columns. Repeated
// names count once, and past maxReportedMetrics only the count is given.
func metricNamesError(bad []string, probe string, cols []string) string {
	bad, omitted := distinctCapped(bad, maxReportedMetrics)
	quoted := make([]string, len(bad))
	bares := make([]string, len(bad))
	var derived []derivedMetric
	var malformed []string
	prefixed, baresExist := false, omitted == 0
	for i, m := range bad {
		quoted[i] = "'" + echoName(m) + "'"
		bares[i] = m
		if dot := strings.LastIndex(m, "."); dot >= 0 {
			bares[i] = m[dot+1:]
			prefixed = true
		}
		if !metrics.IsValidIdentifier(bares[i]) {
			malformed = append(malformed, quoted[i])
		}
		if !containsName(cols, bares[i]) {
			baresExist = false
		}
		if d, ok := derivedMetricName(m, probe, bares[i]); ok {
			derived = append(derived, d)
		}
	}

	noun := "Metric"
	if len(bad) > 1 {
		noun = "Metrics"
	}
	parts := []string{fmt.Sprintf("%s %s not found in probe '%s'.", noun, strings.Join(quoted, ", "), probe)}
	if omitted > 0 {
		more := "metrics were"
		if omitted == 1 {
			more = "metric was"
		}
		parts = append(parts, fmt.Sprintf("%d more requested %s also not found.", omitted, more))
	}
	if prefixed {
		example := strings.Join(bares, ",")
		if !baresExist {
			example = strings.Join(closestNames(bares, cols, 2), ",")
		}
		parts = append(parts, fmt.Sprintf("metrics takes the probe's column names alone, "+
			"without a probe prefix (e.g. probe_name=%q, metrics=%q).", probe, echoName(example)))
		if baresExist {
			return strings.Join(parts, " ")
		}
	}
	if len(malformed) > 0 {
		parts = append(parts, fmt.Sprintf("Invalid metric name %s: column names contain only letters, numbers, and underscores.",
			strings.Join(malformed, ", ")))
	}
	parts = append(parts, derivedMetricsSentences(derived)...)
	if len(cols) == 0 {
		parts = append(parts, fmt.Sprintf("Probe '%s' has no numeric metric columns.", probe))
	} else {
		parts = append(parts, validNamesSentence(bares, cols, "metrics for "+probe,
			"describe_probe lists them all"), "Omit metrics to query every column.")
	}
	return strings.Join(parts, " ")
}

// derivedMetric is an alert metric a requested metric names, with
// where its value comes from.
type derivedMetric struct {
	name string
	src  anomaly.MetricSource
}

// derivedMetricName returns the alert metric, such as
// pg_stat_replication.lag_bytes, that a requested metric names. The
// alerter computes these from probe rows; alert rules and
// get_metric_baselines report them in the probe.metric form, which reads
// as a probe and one of its columns.
func derivedMetricName(metric, probe, bare string) (derivedMetric, bool) {
	for _, name := range []string{metric, probe + "." + bare} {
		if src, ok := anomaly.Source(name); ok {
			return derivedMetric{name: name, src: src}, true
		}
	}
	return derivedMetric{}, false
}

// derivedMetricsSentences says, for the alert metrics among the
// requested names, which probe columns to query instead, or that
// query_metrics cannot return them.
func derivedMetricsSentences(derived []derivedMetric) []string {
	var queryable []derivedMetric
	var none []string
	stand := ""
	for _, d := range derived {
		if len(d.src.Query) == 0 {
			none = append(none, d.name)
			continue
		}
		queryable = append(queryable, d)
		if d.src.Nearest {
			stand = " (~ a stand-in, not the same value)"
		}
	}
	var out []string
	switch len(queryable) {
	case 0:
	case 1:
		out = append(out, fmt.Sprintf("%s is an alert metric the alerter computes, not a stored column; "+
			"query its source %s instead%s.", queryable[0].name, queryable[0].src, stand))
	default:
		sources := make([]string, len(queryable))
		for i, d := range queryable {
			sources[i] = d.name + " from " + d.src.String()
		}
		out = append(out, fmt.Sprintf("These are alert metrics the alerter computes, not stored columns; "+
			"query their sources instead%s: %s.", stand, strings.Join(sources, "; ")))
	}
	switch len(none) {
	case 0:
	case 1:
		out = append(out, fmt.Sprintf("%s is an alert metric the alerter computes from probe rows, "+
			"not a stored column, so query_metrics cannot return it; use get_metric_baselines or get_alert_history.",
			none[0]))
	default:
		out = append(out, fmt.Sprintf("%s are alert metrics the alerter computes from probe rows, "+
			"not stored columns, so query_metrics cannot return them; use get_metric_baselines or get_alert_history.",
			strings.Join(none, ", ")))
	}
	return out
}

// validNamesSentence names the valid values closest to the given names
// first: all of them when there are at most validNamesListAll,
// otherwise the validNamesClosest closest and the total, pointing at
// where to find the rest.
func validNamesSentence(given, valid []string, what, rest string) string {
	if len(valid) <= validNamesListAll {
		return fmt.Sprintf("Valid %s, closest first: %s.", what,
			strings.Join(closestNames(given, valid, len(valid)), ", "))
	}
	return fmt.Sprintf("The %d closest of %d valid %s: %s (%s).", validNamesClosest, len(valid), what,
		strings.Join(closestNames(given, valid, validNamesClosest), ", "), rest)
}

// closestNames returns up to n of valid, taking in turn the closest
// remaining name to each of given, so that every given name has its
// nearest matches near the front.
func closestNames(given, valid []string, n int) []string {
	n = min(n, len(valid))
	if len(given) == 0 {
		given = []string{""}
	}
	ranked := make([][]string, len(given))
	for i, g := range given {
		ranked[i] = rankByCloseness(g, valid)
	}
	out := make([]string, 0, n)
	seen := make(map[string]bool, n)
	for pos := 0; len(out) < n; pos++ {
		for _, r := range ranked {
			if len(out) < n && !seen[r[pos]] {
				seen[r[pos]] = true
				out = append(out, r[pos])
			}
		}
	}
	return out
}

// rankByCloseness orders valid by closeness to given: one name
// containing the other first, then the most shared underscore-separated
// words, then the smallest suffixDistance, then name order.
func rankByCloseness(given string, valid []string) []string {
	g := strings.ToLower(rankedPrefix(given))
	gWords := nameWords(g)
	type scored struct {
		name     string
		contains bool
		shared   int
		distance int
	}
	all := make([]scored, 0, len(valid))
	for _, v := range valid {
		lv := strings.ToLower(rankedPrefix(v))
		s := scored{name: v, distance: suffixDistance(g, lv)}
		s.contains = len(g) >= 3 && len(lv) >= 3 && (strings.Contains(lv, g) || strings.Contains(g, lv))
		vWords := nameWords(lv)
		for w := range gWords {
			if vWords[w] {
				s.shared++
			}
		}
		all = append(all, s)
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.contains != b.contains {
			return a.contains
		}
		if a.shared != b.shared {
			return a.shared > b.shared
		}
		if a.distance != b.distance {
			return a.distance < b.distance
		}
		return a.name < b.name
	})
	out := make([]string, len(all))
	for i := range all {
		out[i] = all[i].name
	}
	return out
}

// rankedPrefix is the part of name that ranking compares.
func rankedPrefix(name string) string {
	if len(name) > maxRankedNameLen {
		return name[:maxRankedNameLen]
	}
	return name
}

// nameWords splits a name into its underscore- and dot-separated words.
// Words of fewer than two characters carry no meaning and are dropped.
func nameWords(name string) map[string]bool {
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(name, func(r rune) bool { return r == '_' || r == '.' }) {
		if len(w) >= 2 {
			words[w] = true
		}
	}
	return words
}

// suffixDistance is the smallest edit distance from given to name or to
// any part of name after an underscore, so that a prefix such as
// "pg_stat_" does not count against a match: "replication_lag" is
// nearer pg_stat_replication than pg_replication_slots.
func suffixDistance(given, name string) int {
	best := editDistance(given, name)
	for i := 0; i < len(name); i++ {
		if name[i] == '_' {
			best = min(best, editDistance(given, name[i+1:]))
		}
	}
	return best
}

// editDistance is the Levenshtein distance between a and b in bytes;
// probe and column names are ASCII.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// distinctCapped returns the first n distinct names in order and how
// many further distinct names there were.
func distinctCapped(names []string, n int) ([]string, int) {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, min(n, len(names)))
	omitted := 0
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		if len(out) < n {
			out = append(out, name)
		} else {
			omitted++
		}
	}
	return out, omitted
}

// containsName reports whether names holds name.
func containsName(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

// echoName shortens a caller-supplied name before an error repeats it.
func echoName(name string) string {
	if len(name) <= maxEchoedNameLen {
		return name
	}
	return name[:maxEchoedNameLen] + "..."
}
