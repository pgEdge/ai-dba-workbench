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
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DerivedMetricKind enumerates the computed metric types the generic
// time-series query path supports in addition to raw columns.
type DerivedMetricKind int

const (
	// DerivedPerSec is a per-second rate computed from the delta of a
	// cumulative counter column between consecutive samples.
	DerivedPerSec DerivedMetricKind = iota
	// DerivedDeadTupleRatio is the dead-tuple percentage computed from the
	// n_live_tup and n_dead_tup columns.
	DerivedDeadTupleRatio
	// DerivedDelta is the per-bucket increase of a cumulative counter
	// column: the sum, over the samples falling in the bucket, of the
	// counter's rise since the preceding sample. It answers "how many
	// events happened during this bucket", which is what a dashboard bar
	// chart wants, whereas a raw counter column would plot the
	// ever-growing cumulative total instead.
	DerivedDelta
	// DerivedTimeShare is the share of wall-clock time a cumulative time
	// counter (milliseconds, KindTimeCounter) advanced by between samples,
	// on a 0-100 scale: 100 * delta_ms / (elapsed_sec * 1000). It is a rate
	// with a scale factor and shares the _per_sec CTEs.
	DerivedTimeShare
	// DerivedSessionAverage is the average number of sessions that spent
	// the interval in a state, from a session time counter (milliseconds
	// summed across sessions, KindSessionTimeCounter): delta_ms /
	// (elapsed_sec * 1000). It too is a scaled rate.
	DerivedSessionAverage
)

// DerivedMetric describes a single computed metric to include in a query.
type DerivedMetric struct {
	// OutputName is the metric name returned to the client, e.g.
	// "seq_scan_per_sec", "seq_scan_delta" or "dead_tuple_ratio".
	OutputName string
	// BaseColumn is the source counter column for a per-second rate or a
	// per-bucket delta. It is empty for DerivedDeadTupleRatio.
	BaseColumn string
	// Kind selects how the metric is computed.
	Kind DerivedMetricKind
	// Unit is the unit reported on the resulting MetricSeries: "/s" for a
	// rate, "%" for a time share or the dead-tuple ratio, "sessions" for
	// a session average, and "" or "ms" for a delta depending on whether
	// the base column counts events or milliseconds.
	Unit string
}

// MetricFilters holds optional dimension filters for metric queries.
type MetricFilters struct {
	DatabaseName   string
	DatabaseColumn string // Resolved column name: "datname", "database_name", or ""
	SchemaName     string
	TableName      string
	IndexName      string
	// MountPoint restricts results to a single filesystem mount, so that
	// per-mount probes such as pg_sys_disk_info report one real volume
	// rather than an average across every mounted filesystem.
	MountPoint string
	// QueryID restricts results to a single pg_stat_statements query
	// identifier. Clients carry identifiers as decimal strings because
	// they are 64-bit values JavaScript cannot represent exactly; the
	// handler parses the string and binds the int64 here so the filter
	// compares queryid directly and the (connection_id, database_name,
	// queryid, collected_at) index remains usable. A nil pointer means no
	// filter; zero is a legitimate identifier and must stay expressible.
	QueryID *int64
	// StatementDatabase restricts pg_stat_statements rows to the
	// statements of one database, resolved from their dbid, as opposed to
	// DatabaseName, which filters on the stored database_name: collectors
	// before GitHub issue #903 stored there the database the probe
	// collected the rows through. A nil pointer means no filter.
	StatementDatabase *StatementDatabaseFilter
	// ExcludeSystemSchemas drops the rows of PostgreSQL's system schemas
	// (see SystemSchemaPredicate), so a probe such as pg_stat_all_tables
	// reports only the user relations pg_stat_user_tables would. It
	// applies only to a probe with a schemaname column; QueryTimeSeries
	// and QueryLatestRows refuse it for any other probe.
	ExcludeSystemSchemas bool
}

// SystemSchemaPredicate is the WHERE fragment that removes PostgreSQL
// system schemas from a probe's rows. It is the predicate PostgreSQL uses
// to derive pg_stat_user_tables from pg_stat_all_tables (and
// pg_stat_user_indexes from pg_stat_all_indexes): pg_catalog and
// information_schema by name, and every TOAST schema (pg_toast and the
// per-backend pg_toast_temp_N schemas) by prefix. It is a constant, so no
// caller input reaches the SQL text through it, and it binds no argument.
//
// The TOAST prefix is matched with LIKE and an explicit escape rather
// than a regex: on a ColdFront datastore the query runs in DuckDB, whose
// ~ operator matches the whole string, so '^pg_toast' would let the
// pg_toast_temp_N schemas through there. The escape keeps "_" literal,
// so pg_temp_N schemas, which pg_stat_user_tables includes, stay in.
const SystemSchemaPredicate = `"schemaname" NOT IN ('pg_catalog', 'information_schema') AND "schemaname" NOT LIKE 'pg!_toast%' ESCAPE '!'`

// checkSystemSchemaFilter refuses ExcludeSystemSchemas on a probe without a
// schemaname column, which the predicate could not be applied to. It does
// nothing, and queries nothing, when the flag is unset.
func checkSystemSchemaFilter(
	ctx context.Context,
	pool *pgxpool.Pool,
	probeName string,
	filters MetricFilters,
) error {
	if !filters.ExcludeSystemSchemas {
		return nil
	}
	cols, _, err := GetProbeAllColumns(ctx, pool, probeName)
	if err != nil {
		return fmt.Errorf("failed to get probe columns: %w", err)
	}
	return systemSchemaFilterError(probeName, cols, filters)
}

// systemSchemaFilterError is checkSystemSchemaFilter for a caller that
// already holds the probe's columns, so it needs no catalog round trip.
func systemSchemaFilterError(
	probeName string,
	cols []string,
	filters MetricFilters,
) error {
	if filters.ExcludeSystemSchemas && !slices.Contains(cols, "schemaname") {
		return fmt.Errorf(
			"exclude_system_schemas is not supported for probe %q: "+
				"it has no schemaname column", probeName)
	}
	return nil
}

// StatementDatabaseFilter selects the pg_stat_statements rows whose own
// database, the dbid, resolves to Name. The handler resolves the dbids
// before the query runs, from the same name lookup the Top Queries list
// and query-stats use, so a chart opened from a Top Queries row sums the
// same counters as that row. A dbid the lookup cannot resolve falls back
// to the stored database_name there, so such a row also matches when
// its database_name is Name.
type StatementDatabaseFilter struct {
	// Name is the database name the caller asked for.
	Name string
	// DBIDs holds every dbid the lookup resolves to Name.
	DBIDs []int64
	// ResolvedDBIDs holds every dbid the lookup resolves to any name; a
	// dbid outside it is unresolved and falls back to database_name.
	ResolvedDBIDs []int64
}

// statementDatabaseClause returns the WHERE fragment for f, with its
// placeholders numbered from argNum, and the three values it binds. The
// dbid lists are bound as text (BigIntArrayExpr), which a ColdFront
// datastore can type, and dbid is cast to bigint because it is oid on
// plain PostgreSQL and bigint on ColdFront.
func statementDatabaseClause(f *StatementDatabaseFilter, argNum int) (string, []any) {
	clause := fmt.Sprintf(
		"(dbid::bigint = ANY(%s) OR (NOT dbid::bigint = ANY(%s) AND database_name = $%d))",
		BigIntArrayExpr(fmt.Sprintf("$%d", argNum)),
		BigIntArrayExpr(fmt.Sprintf("$%d", argNum+1)),
		argNum+2)
	return clause, []any{Int64ListArg(f.DBIDs), Int64ListArg(f.ResolvedDBIDs), f.Name}
}

// statementDatabasePrefilter returns the part of statementDatabaseClause,
// with the same placeholders, that holds for every copy of a reading:
// the reading's dbid is one of f's, or no name resolves it. dbid is the
// same in every copy, so this narrows the rows before the copies are
// reduced without dropping a copy the full clause would choose. The
// full clause also tests the stored database_name, which on rows from
// collectors before GitHub issue #903 is the probing database and differs
// between copies and between consecutive readings, so the
// pg_stat_statements builders apply it only after reducing the copies
// and, for a rate or delta, after the LAG (see metricQueryParts).
func statementDatabasePrefilter(argNum int) string {
	return fmt.Sprintf("(dbid::bigint = ANY(%s) OR NOT dbid::bigint = ANY(%s))",
		BigIntArrayExpr(fmt.Sprintf("$%d", argNum)),
		BigIntArrayExpr(fmt.Sprintf("$%d", argNum+1)))
}

// statementCopiesProbe is the probe whose rows can hold several copies
// of one reading. pg_stat_statements is server-wide, and collectors
// before GitHub issue #762 read it in every database that has the
// extension, storing each counter once per such database at the same
// collected_at, differing only in the probing database_name. Later
// collectors read it in one database per collection, but which one can
// change between collections (a database dropped, the extension removed,
// a connection refused), and until GitHub issue #903 they stored that
// database as database_name. Current collectors store the statement's own
// database there instead, but the older rows stay in retention, so the
// rows may not be filtered or partitioned on database_name to obtain one
// series.
const statementCopiesProbe = "pg_stat_statements"

// sampleSource returns the FROM item, with its WHERE clause, that the
// time-series builders read probeName's samples from. For every probe but
// statementCopiesProbe it is the probe's table filtered by where. For
// that probe it keeps one copy per statement identity (queryid, userid,
// dbid, toplevel) and collected_at, choosing the lowest database_name so
// the choice is stable, exactly as the Top Queries readings CTE does;
// idx_pg_stat_statements_identity_time serves that order. where is
// applied before the copies are reduced, so its filters, which never test
// database_name unless the caller asked for it, see every
// copy. after, when not empty, is applied to the copy kept: it is how the
// statement-database filter's database_name fallback chooses among
// readings without choosing among their copies. The SELECT * is narrowed
// to the columns the caller's outer query reads, none of which is the
// statement text.
func sampleSource(probeName, where, after string) string {
	table := "metrics." + QuoteIdentifier(probeName)
	if probeName != statementCopiesProbe {
		return table + "\n            WHERE " + where
	}
	identity := strings.Join(statementIdentityColumns, ", ")
	readings := fmt.Sprintf(`(
                SELECT DISTINCT ON (%s, collected_at) *
                FROM %s
                WHERE %s
                ORDER BY %s, collected_at, database_name
            )`, identity, table, where, identity)
	if after == "" {
		return readings + " statement_readings"
	}
	return fmt.Sprintf(`(
                SELECT * FROM %s statement_copies
                WHERE %s
            ) statement_readings`, readings, after)
}

// statementIdentityColumns is the identity a pg_stat_statements counter
// is cumulative within, which keys one statement's readings for the
// copy reduction in sampleSource and latestStatementSource.
var statementIdentityColumns = []string{"queryid", "userid", "dbid", "toplevel"}

// latestStatementSource returns the FROM item buildLatestRowsQuery reads
// statementCopiesProbe from: each statement identity's newest reading,
// once per connection. Rows from collectors before GitHub issue #903
// carry the probing database as database_name, which can change between
// collections, and older rows still hold one copy per probing database (see
// statementCopiesProbe), so keying the newest row on database_name, as
// the text entity key would, returns a stale reading for every database
// the statement was ever read through. where is applied to every row
// before the reduction; it never tests database_name. Of the copies of
// the newest reading the one with the lowest database_name is kept, as
// sampleSource and the Top Queries readings CTE do, and after, when not
// empty, is applied to that copy, so a database_name or
// statement-database fallback filter keeps a statement only when its
// newest reading matches rather than returning an older one that does.
// idx_pg_stat_statements_identity_time serves the order.
func latestStatementSource(where, after string) string {
	identity := "connection_id, " + strings.Join(statementIdentityColumns, ", ")
	readings := fmt.Sprintf(`(
                SELECT DISTINCT ON (%s) *
                FROM metrics.%s
                WHERE %s
                ORDER BY %s, collected_at DESC, database_name
            )`, identity, statementCopiesProbe, where, identity)
	if after == "" {
		return readings + " statement_readings"
	}
	return fmt.Sprintf(`(
                SELECT * FROM %s statement_copies
                WHERE %s
            ) statement_readings`, readings, after)
}

// sampleEntityColumns returns the entity-key columns a derived query
// partitions probeName's counters by. For statementCopiesProbe it drops
// database_name, which names the database the reading was taken through
// rather than a counter of its own (see sampleSource): partitioning on it
// would difference the readings taken through each database separately
// and lose the interval wherever the probing database changed.
func sampleEntityColumns(probeName string, entityCols []string) []string {
	if probeName != statementCopiesProbe {
		return entityCols
	}
	return slices.DeleteFunc(slices.Clone(entityCols), func(c string) bool {
		return c == "database_name"
	})
}

// maxLatestRowLimit bounds the number of rows a latest-row query may
// return, mirroring the bound-checking style applied to bucket counts.
const maxLatestRowLimit = 100

// latestRowInternalColumns lists bookkeeping columns excluded from
// latest-row results because callers only need the collected metrics
// and their dimension keys, not internal storage fields.
var latestRowInternalColumns = map[string]bool{
	"connection_id": true,
	"collected_at":  true,
	"inserted_at":   true,
}

// MetricDataPoint represents a single time-value pair in a metric series.
// Value is nil for a bucket with no value: a gap in the data, a rejected
// counter interval, or a gauge whose last observation is too old to carry
// forward. It marshals as JSON null so every series in a response can hold
// one point per bucket and the client can render the gap as a break.
type MetricDataPoint struct {
	Time  time.Time `json:"time"`
	Value *float64  `json:"value"`
	// Filled marks a bucket whose value was carried forward from an
	// earlier observation rather than aggregated from a sample of its
	// own, so a chart can draw carried-forward stretches distinctly from
	// observed ones. It is omitted from the JSON when false, which is
	// every point holding a real sample and every point whose Value is
	// nil.
	Filled bool `json:"filled,omitempty"`
}

// MaxElapsedIntervals bounds the sample spacing a counter-derived metric
// accepts, in probe collection intervals: an interval between consecutive
// samples longer than MaxElapsedIntervals times the probe's interval is a
// collection gap, and its rate or delta is NULL rather than an average
// over the outage.
const MaxElapsedIntervals = 3

// MaxCarryIntervals bounds how long a gauge's last observation is carried
// forward across sample-less buckets, in probe collection intervals. Beyond
// it the buckets are NULL, so a probe that stopped reporting shows a break
// rather than a flat line of its final reading.
const MaxCarryIntervals = 3

// fillPolicy selects how scanSeriesRows treats a bucket with no value.
type fillPolicy int

const (
	// fillGauge carries the last observation forward whilst it is at most
	// MaxCarryIntervals probe intervals old. Raw columns and the dead-tuple
	// ratio read absolute values, so the last reading is still the best
	// estimate for a short while.
	fillGauge fillPolicy = iota
	// fillNone never carries: a rate, delta, time share or session average
	// describes one interval only, and repeating it would report events
	// that did not happen.
	fillNone
)

// MetricSeries represents a named series of metric data points.
type MetricSeries struct {
	Name   string            `json:"name"`
	Metric string            `json:"metric"`
	Data   []MetricDataPoint `json:"data"`
	Unit   string            `json:"unit"`
}

// MetricBaseline is one metric_baselines row as the baselines endpoint
// returns it. P50, P95 and P99 are kept for compatibility with older
// clients; they are not percentiles but the approximations mean,
// mean + 2 stddev and mean + 3 stddev.
type MetricBaseline struct {
	Metric           string     `json:"metric"`
	DatabaseName     *string    `json:"database_name"`
	PeriodType       string     `json:"period_type"`
	HourOfDay        *int       `json:"hour_of_day"`
	DayOfWeek        *int       `json:"day_of_week"`
	Mean             float64    `json:"mean"`
	Stddev           float64    `json:"stddev"`
	Min              float64    `json:"min"`
	Max              float64    `json:"max"`
	P50              float64    `json:"p50"`
	P95              float64    `json:"p95"`
	P99              float64    `json:"p99"`
	SampleCount      int64      `json:"sample_count"`
	EarliestSampleAt *time.Time `json:"earliest_sample_at"`
}

// BaselinePeriodTypes are the period types QueryBaselines accepts. The
// table's CHECK constraint also allows 'weekly', but nothing writes it.
var BaselinePeriodTypes = []string{"all", "hourly", "daily"}

// DefaultBaselinePeriodType is the period type QueryBaselines reads when
// BaselineQueryOptions.PeriodType is empty.
const DefaultBaselinePeriodType = "all"

// BaselineQueryOptions narrows QueryBaselines.
//
// PeriodType selects one period type; empty means
// DefaultBaselinePeriodType. DatabaseName, when set, keeps only the rows
// for that database, so server-level metrics (whose rows carry no
// database) drop out; when nil, the rows for every database and the
// server-level rows are all returned, each tagged with its
// database_name.
type BaselineQueryOptions struct {
	PeriodType   string
	DatabaseName *string
}

// IsValidBaselinePeriodType reports whether periodType is one of
// BaselinePeriodTypes.
func IsValidBaselinePeriodType(periodType string) bool {
	for _, p := range BaselinePeriodTypes {
		if p == periodType {
			return true
		}
	}
	return false
}

// ValidTimeRanges maps dashboard time range strings to their duration.
var ValidTimeRanges = map[string]time.Duration{
	"1h":  1 * time.Hour,
	"6h":  6 * time.Hour,
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
}

// ParseTimeRange converts a time range string like "1h", "6h", "24h",
// "7d", or "30d" into start and end times. The end time is always now.
func ParseTimeRange(timeRange string) (time.Time, time.Time, error) {
	duration, ok := ValidTimeRanges[timeRange]
	if !ok {
		return time.Time{}, time.Time{},
			fmt.Errorf("invalid time range %q: must be one of 1h, 6h, 24h, 7d, 30d", timeRange)
	}

	now := time.Now().UTC()
	return now.Add(-duration), now, nil
}

// CustomTimeRange is the time_range value that selects an explicit
// start and end timestamp instead of one of the rolling presets.
const CustomTimeRange = "custom"

// MaxCustomTimeSpan caps the length of a custom window. The bucket-width
// heuristic derives from the span, so an unbounded window would let a
// single request scan an arbitrary amount of history.
const MaxCustomTimeSpan = 366 * 24 * time.Hour

// TimeWindow is a resolved absolute query window. Every metrics query
// runs against a TimeWindow, whether it came from a rolling preset or
// from an explicit pair of timestamps.
type TimeWindow struct {
	Start time.Time
	End   time.Time
}

// MinBucketWidth is the narrowest bucket a metrics query uses. A window
// divided into more buckets than it holds seconds would otherwise ask
// PostgreSQL for a sub-second date_bin interval, which reports far more
// buckets than the collector can ever fill.
const MinBucketWidth = time.Second

// BucketWidth returns the width of a single bucket for a window divided
// into buckets parts: the window's length over the count, rounded up to
// a whole second and floored at MinBucketWidth. It is the one place the
// width is decided, so the SQL a query builder emits and the width a
// response reports can never disagree. A bucket count below one is
// treated as one, since a window is always at least one bucket wide.
//
// Rounding up rather than down keeps the bucket count within the request
// (see BucketCount): a truncated width needs an extra bucket to reach the
// window's end. Whole seconds keep every bucket starting on the second,
// as bucket_seconds and the tools' second-precision times report it.
func BucketWidth(timeStart, timeEnd time.Time, buckets int) time.Duration {
	if buckets < 1 {
		buckets = 1
	}
	span := timeEnd.Sub(timeStart)
	n := time.Duration(buckets)
	width := span / n
	if width*n < span {
		width++
	}
	if rem := width % time.Second; rem > 0 {
		// A span saturated at the longest Duration has no whole second
		// above it, so round down rather than overflow.
		if width > math.MaxInt64-(time.Second-rem) {
			width -= rem
		} else {
			width += time.Second - rem
		}
	}
	if width < MinBucketWidth {
		width = MinBucketWidth
	}
	return width
}

// BucketCount returns the number of buckets of BucketWidth's width that
// cover the window [timeStart, timeEnd), which is the number of rows a
// metrics query returns. It is the requested count when the window
// divides into that many whole seconds, and otherwise can be fewer, as
// the rounded-up width can reach the end in fewer steps: an hour in 500
// buckets gives 450 of 8 seconds. An empty window has none.
func BucketCount(timeStart, timeEnd time.Time, buckets int) int {
	span := timeEnd.Sub(timeStart)
	if span <= 0 {
		return 0
	}
	width := BucketWidth(timeStart, timeEnd, buckets)
	// span + width - 1 would overflow on a window of a century or more.
	n := span / width
	if span%width != 0 {
		n++
	}
	return int(n)
}

// AlignedWindowStart returns where the buckets of a metrics query start:
// BucketCount buckets of BucketWidth's width counted back from timeEnd.
// When the width does not divide the window, that is up to one width
// before timeStart, so every bucket is full and the last one ends exactly
// at timeEnd; anchored at timeStart instead, the last bucket would be a
// sliver too short to hold a sample. An empty window returns timeStart.
//
// The aligned window gives the same width and count as the requested
// one, so a caller may pass either to BucketWidth and BucketCount.
func AlignedWindowStart(timeStart, timeEnd time.Time, buckets int) time.Time {
	n := BucketCount(timeStart, timeEnd, buckets)
	if n == 0 {
		return timeStart
	}
	width := BucketWidth(timeStart, timeEnd, buckets)
	// n * width can pass the longest Duration, but (n-1) * width is
	// shorter than the window.
	return timeEnd.Add(-time.Duration(n-1) * width).Add(-width)
}

// ResolveTimeWindow converts a time range selection into an absolute
// window. Any timeRange other than "custom" delegates to ParseTimeRange
// and ignores startISO and endISO; "custom" requires both timestamps in
// RFC 3339 format and then applies the rules in ResolveCustomWindow,
// naming the parameters time_start and time_end in any error.
func ResolveTimeWindow(timeRange, startISO, endISO string) (TimeWindow, error) {
	if timeRange != CustomTimeRange {
		start, end, err := ParseTimeRange(timeRange)
		if err != nil {
			return TimeWindow{}, fmt.Errorf(
				"invalid time range %q: must be one of 1h, 6h, 24h, 7d, 30d, custom",
				timeRange)
		}
		return TimeWindow{Start: start, End: end}, nil
	}

	if startISO == "" || endISO == "" {
		return TimeWindow{}, fmt.Errorf(
			"invalid time range %q: time_start and time_end are both required",
			timeRange)
	}

	start, err := time.Parse(time.RFC3339, startISO)
	if err != nil {
		return TimeWindow{}, fmt.Errorf(
			"invalid time_start %q: must be an RFC 3339 timestamp", startISO)
	}
	end, err := time.Parse(time.RFC3339, endISO)
	if err != nil {
		return TimeWindow{}, fmt.Errorf(
			"invalid time_end %q: must be an RFC 3339 timestamp", endISO)
	}

	return ResolveCustomWindow(start, end, "time_start", "time_end")
}

// ResolveCustomWindow validates an already-parsed pair of timestamps and
// returns the absolute window they describe. It is the single source of
// truth for the custom-window rules, shared by every endpoint that takes
// explicit bounds: the end must fall strictly after the start, the start
// must fall before now, and the span must not exceed MaxCustomTimeSpan.
// An end in the future is clamped to now rather than rejected, because a
// picker set to the current day routinely overshoots by a few minutes.
// startParam and endParam are the caller's query parameter names, so the
// error message names the field the client actually sent.
func ResolveCustomWindow(start, end time.Time, startParam, endParam string) (TimeWindow, error) {
	return ResolveCustomWindowAt(start, end, time.Now(), startParam, endParam)
}

// ResolveCustomWindowAt applies the ResolveCustomWindow rules with now
// standing in for the current time, so a caller that has already fixed
// the current time (a pure query builder, a test) gets a deterministic
// result.
func ResolveCustomWindowAt(start, end, now time.Time, startParam, endParam string) (TimeWindow, error) {
	start = start.UTC()
	end = end.UTC()
	now = now.UTC()

	if !end.After(start) {
		return TimeWindow{}, fmt.Errorf(
			"invalid time range: %s must be after %s", endParam, startParam)
	}

	if !start.Before(now) {
		return TimeWindow{}, fmt.Errorf(
			"invalid %s: must not be in the future", startParam)
	}
	// Clamping cannot collapse the window, because a start at or after
	// now has already been rejected above.
	if end.After(now) {
		end = now
	}

	if end.Sub(start) > MaxCustomTimeSpan {
		return TimeWindow{}, fmt.Errorf(
			"invalid time range: span must not exceed 366 days")
	}

	return TimeWindow{Start: start, End: end}, nil
}

// dimensionColumns are probe columns that identify or describe an
// entity rather than measure it, whatever their type.
//
// The last group are identifier columns that are oid or xid on plain
// PostgreSQL, which IsMetricColumn already treats as dimensions by type,
// but bigint on a pgEdge ColdFront datastore, which widens oid and xid
// to bigint (mappedTypes in collector/src/coldfront/types.go on the
// collector's ColdFront branch). Without them every one would count as
// a metric there. The other remapped oid columns (datid, usesysid,
// relid, indexrelid, funcid) are listed above already.
var dimensionColumns = map[string]bool{
	"connection_id":    true,
	"collected_at":     true,
	"inserted_at":      true,
	"datid":            true,
	"datname":          true,
	"database_name":    true,
	"pid":              true,
	"usesysid":         true,
	"usename":          true,
	"application_name": true,
	"client_addr":      true,
	"client_hostname":  true,
	"client_port":      true,
	"backend_start":    true,
	"xact_start":       true,
	"query_start":      true,
	"state_change":     true,
	"wait_event_type":  true,
	"wait_event":       true,
	"state":            true,
	"backend_xid":      true,
	"backend_xmin":     true,
	"query":            true,
	"backend_type":     true,
	"relid":            true,
	"relname":          true,
	"schemaname":       true,
	"indexrelid":       true,
	"indexrelname":     true,
	"funcid":           true,
	"funcname":         true,
	"queryid":          true,
	"slot_name":        true,
	"plugin":           true,
	"slot_type":        true,
	"sender_host":      true,
	"sender_port":      true,
	"conninfo":         true,
	"status":           true,
	"name":             true,
	"setting":          true,
	"unit":             true,
	"category":         true,
	"short_desc":       true,
	"extra_desc":       true,
	"context":          true,
	"vartype":          true,
	"source":           true,
	"boot_val":         true,
	"reset_val":        true,
	"sourcefile":       true,
	"sourceline":       true,

	// oid or xid on plain PostgreSQL, bigint on ColdFront.
	"datdba":        true, // pg_database
	"dattablespace": true, // pg_database
	"datfrozenxid":  true, // pg_database
	"datminmxid":    true, // pg_database
	"userid":        true, // pg_stat_statements
	"dbid":          true, // pg_stat_statements
	"subid":         true, // pg_stat_subscription
	"remote_origin": true, // spock_exception_log
	"local_origin":  true, // spock_exception_log
}

// metricTypes are the column types IsMetricColumn counts as metrics.
// Every other type is a dimension: timestamps, dates and times, text,
// name, inet and oid among them.
var metricTypes = map[string]bool{
	"bigint":           true,
	"integer":          true,
	"smallint":         true,
	"numeric":          true,
	"double precision": true,
	"real":             true,
	"interval":         true,
}

// IsMetricColumn determines whether a column represents a numeric metric
// as opposed to a dimension identifier: a column of a metricTypes type
// that dimensionColumns does not name.
func IsMetricColumn(name, dataType string) bool {
	return !dimensionColumns[name] && metricTypes[dataType]
}

// textStatusColumns lists text-typed probe columns that hold a changing
// status of an entity rather than part of its identity. A replication
// slot's wal_status moves between reserved, extended, unreserved and
// lost whilst the slot itself (keyed by slot_name) stays the same, so
// keying on it would return a stale row for every status the slot held
// in the window rather than only its current one.
var textStatusColumns = map[string]bool{
	"wal_status": true,
}

// coldFrontTextColumns are probe columns that are text on a pgEdge
// ColdFront datastore but not on plain PostgreSQL, where IsEntityKeyColumn
// does not treat them as entity keys: client_addr in pg_stat_activity and
// pg_stat_replication is inet, and pg_database's datlocprovider is
// "char" (mappedTypes in the collector's coldfront package). An address
// or a locale provider is an attribute of a session or database, not its
// identity, so they are kept out on ColdFront too.
var coldFrontTextColumns = map[string]bool{
	"client_addr":    true,
	"datlocprovider": true,
}

// IsEntityKeyColumn reports whether a probe output column is an
// entity-key (identity/dimension) column that identifies a distinct
// monitored entity, as opposed to a metric value or an internal
// bookkeeping column. Entity keys are the text/name-typed dimension
// columns such as schemaname, relname, indexrelname, database_name,
// and datname.
//
// Text type alone is not sufficient: some value columns are text yet
// vary over time for a fixed entity. This codebase renders a raw
// numeric value column as a human-readable string in a companion
// column whose name ends in "_pretty" (e.g. table_size_pretty for
// table_size, index_size_pretty for index_size, via pg_size_pretty).
// Such columns are values, not identity, so treating them as entity
// keys would fragment one real entity into several by its changing
// rendered size and defeat any DISTINCT ON reduction. They are
// therefore excluded here even though they are text. No genuine
// identity column in the schema ends in "_pretty", so the exclusion
// is a pure bug fix that changes nothing for existing probes. The
// columns named in textStatusColumns are excluded for the same reason,
// and those in coldFrontTextColumns so that a ColdFront datastore keys
// entities as plain PostgreSQL does.
func IsEntityKeyColumn(name, dataType string) bool {
	if latestRowInternalColumns[name] {
		return false
	}
	if strings.HasSuffix(name, "_pretty") || textStatusColumns[name] ||
		coldFrontTextColumns[name] {
		return false
	}
	switch dataType {
	case "text", "character varying", "name":
		return true
	default:
		return false
	}
}

// EntityKeyColumns returns the entity-key (identity/dimension) columns
// among cols, preserving their input order. It is the single source of
// truth shared by every latest-row path so that the DISTINCT ON entity
// grouping never drifts between call sites.
func EntityKeyColumns(cols []string, colTypes map[string]string) []string {
	var keys []string
	for _, col := range cols {
		if IsEntityKeyColumn(col, colTypes[col]) {
			keys = append(keys, col)
		}
	}
	return keys
}

// ProbeExists reports whether probeName is a probe the server may read
// (LookupProbeRelation): a relation in the metrics schema, other than a
// partition, under a known probe's name. Any other name is reported
// missing, because the read-side masking is keyed by probe name and
// could not protect its rows. An error means the check itself failed.
func ProbeExists(ctx context.Context, pool *pgxpool.Pool, probeName string) (bool, error) {
	_, ok, err := LookupProbeRelation(ctx, pool, probeName)
	return ok, err
}

// IsValidIdentifier checks whether a string is a valid SQL identifier.
func IsValidIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		if i == 0 {
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && c != '_' {
				return false
			}
		} else {
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') &&
				(c < '0' || c > '9') && c != '_' {
				return false
			}
		}
	}
	return true
}

// QuoteIdentifier quotes a SQL identifier to prevent injection.
func QuoteIdentifier(name string) string {
	escaped := strings.ReplaceAll(name, `"`, `""`)
	return `"` + escaped + `"`
}

// GetProbeMetricColumns discovers numeric metric columns for a probe table
// in the metrics schema. It returns the column names and a map from column
// name to its PostgreSQL data type.
func GetProbeMetricColumns(ctx context.Context, pool *pgxpool.Pool, probeName string) ([]string, map[string]string, error) {
	query := `
        SELECT column_name, data_type
        FROM information_schema.columns
        WHERE table_schema = 'metrics'
            AND table_name = $1
        ORDER BY ordinal_position
    `

	rows, err := pool.Query(ctx, query, probeName)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var metricCols []string
	colTypes := make(map[string]string)
	for rows.Next() {
		var name, dataType string
		if err := rows.Scan(&name, &dataType); err != nil {
			return nil, nil, err
		}
		if IsMetricColumn(name, dataType) {
			metricCols = append(metricCols, name)
			colTypes[name] = dataType
		}
	}

	return metricCols, colTypes, rows.Err()
}

// GetProbeEntityKeyColumns discovers the columns that identify a distinct
// monitored entity within one sample of a probe table: the columns of the
// table's primary key other than connection_id and collected_at, in key
// order. Every metrics table declares such a key (interface_name for
// pg_sys_network_info, datname for pg_stat_database, queryid and its
// companions for pg_stat_statements), and a single-row probe whose key is
// just (connection_id, collected_at) yields an empty slice. Text-typed
// value columns such as pg_stat_wal's last_archived_wal are deliberately
// not treated as entity keys, which is why this reads the constraint
// rather than reusing EntityKeyColumns.
//
// On a pgEdge ColdFront datastore every probe is a view, which has no
// primary key (issue #755). When the probe has none, the keys come from
// probeEntityKeyFallback instead, which holds what the primary key gives
// on plain PostgreSQL; a probe missing from it has no entity keys. The
// map is consulted only when there is no primary key, so nothing changes
// on plain PostgreSQL.
func GetProbeEntityKeyColumns(ctx context.Context, pool *pgxpool.Pool, probeName string) ([]string, error) {
	keys, hasKey, err := primaryKeyEntityColumns(ctx, pool, probeName)
	if err != nil || hasKey {
		return keys, err
	}
	return slices.Clone(probeEntityKeyFallback[probeName]), nil
}

// primaryKeyEntityColumns returns the entity-key columns of probeName's
// primary key, as GetProbeEntityKeyColumns describes, and whether the
// probe has a primary key at all. A key of only connection_id and
// collected_at gives no columns but hasKey true.
func primaryKeyEntityColumns(ctx context.Context, pool *pgxpool.Pool, probeName string) (keys []string, hasKey bool, err error) {
	query := `
        SELECT kcu.column_name
        FROM information_schema.table_constraints tc
        JOIN information_schema.key_column_usage kcu
            ON kcu.constraint_schema = tc.constraint_schema
            AND kcu.constraint_name = tc.constraint_name
        WHERE tc.table_schema = 'metrics'
            AND tc.table_name = $1
            AND tc.constraint_type = 'PRIMARY KEY'
        ORDER BY kcu.ordinal_position
    `

	rows, err := pool.Query(ctx, query, probeName)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, false, err
		}
		hasKey = true
		if name == "connection_id" || name == "collected_at" {
			continue
		}
		if !IsValidIdentifier(name) {
			return nil, false, fmt.Errorf("invalid entity key column %q", name)
		}
		keys = append(keys, name)
	}

	return keys, hasKey, rows.Err()
}

// ResolveDatabaseColumn discovers which database-name column exists in a
// probe table. It prefers "database_name" and falls back to "datname".
// If neither column exists, it returns an empty string.
func ResolveDatabaseColumn(ctx context.Context, pool *pgxpool.Pool, probeName string) (string, error) {
	query := `
        SELECT column_name
        FROM information_schema.columns
        WHERE table_schema = 'metrics'
            AND table_name = $1
            AND column_name IN ('datname', 'database_name')
        ORDER BY CASE WHEN column_name = 'database_name' THEN 0 ELSE 1 END
        LIMIT 1
    `

	var col string
	err := pool.QueryRow(ctx, query, probeName).Scan(&col)
	if err != nil {
		// pgx returns ErrNoRows when no column matches; treat as
		// "table has no database column".
		if err.Error() == "no rows in result set" {
			return "", nil
		}
		return "", err
	}

	return col, nil
}

// validAggregations is the closed set of bucket aggregation functions the
// query builders accept. Every one of them is interpolated into SQL as a
// bare function name, so nothing outside this set may ever reach a
// builder; IsValidAggregation is the single gate, and the builders apply
// it themselves so they are safe whatever the caller validated.
var validAggregations = map[string]bool{
	"avg": true, "sum": true, "min": true, "max": true, "last": true,
}

// ValidAggregations returns the accepted aggregation names in the order
// the API documents and reports them in.
func ValidAggregations() []string {
	return []string{"avg", "sum", "min", "max", "last"}
}

// IsValidAggregation reports whether agg names a bucket aggregation the
// query builders accept. The comparison is exact: callers lower-case the
// request parameter before validating it.
func IsValidAggregation(agg string) bool {
	return validAggregations[agg]
}

// GetAggSelectCols returns aggregated SELECT expressions with quoted
// identifiers to prevent SQL injection. The aggregation must already have
// passed IsValidAggregation; the builders enforce that. colTypes gives
// each column's data type, so the aggregate can take a form PostgreSQL
// and a ColdFront datastore type alike (AggregateExpr). An interval
// column is averaged or summed as seconds: DuckDB has no sum over an
// interval, and the series reader converts an interval to seconds in any
// case (toFloat64), so the values are unchanged.
func GetAggSelectCols(metricCols []string, aggregation string, colTypes map[string]string) []string {
	var cols []string
	for _, col := range metricCols {
		quotedCol := QuoteIdentifier(col)
		if aggregation == "last" {
			cols = append(cols,
				fmt.Sprintf("(array_agg(%s ORDER BY collected_at DESC))[1] AS %s",
					quotedCol, quotedCol))
			continue
		}
		expr, dataType := quotedCol, colTypes[col]
		if dataType == "interval" && (aggregation == "avg" || aggregation == "sum") {
			expr, dataType = EpochSeconds(quotedCol), "double precision"
		}
		cols = append(cols,
			AggregateExpr(aggregation, expr, dataType)+" AS "+quotedCol)
	}
	return cols
}

// GetQualifiedSelectCols returns column expressions qualified with a
// table alias. Unlike GetCoalescedSelectCols, NULL values from LEFT JOIN
// gaps pass through so the caller can apply LOCF (Last Observation
// Carried Forward).
func GetQualifiedSelectCols(metricCols []string, tableAlias string) []string {
	var cols []string
	for _, col := range metricCols {
		cols = append(cols, tableAlias+"."+QuoteIdentifier(col))
	}
	return cols
}

// BuildMetricsQuery constructs a time-bucketed aggregation SQL query for
// the given probe, columns, connection, time range, and filters. The
// colTypes map provides each column's PostgreSQL data type so that the
// aggregation default can match (e.g. interval vs numeric). NULL values
// from LEFT JOIN gaps are preserved so the caller can apply LOCF. The
// samples are read through sampleSource, which keeps one copy of each
// pg_stat_statements reading.
func BuildMetricsQuery(
	probeName string,
	metricCols []string,
	colTypes map[string]string,
	connectionID int,
	timeStart, timeEnd time.Time,
	buckets int,
	aggregation string,
	filters MetricFilters,
) (string, []any, error) {
	return buildMetricsQuery(probeName, metricCols, colTypes, connectionID,
		timeStart, timeEnd, buckets, aggregation, filters, false)
}

// BuildMetricsPeakQuery is BuildMetricsQuery with, after the metric
// columns, each one's max per bucket in the same order, so that one
// scan yields both the aggregated bucket values and the highest single
// sample in each bucket.
func BuildMetricsPeakQuery(
	probeName string,
	metricCols []string,
	colTypes map[string]string,
	connectionID int,
	timeStart, timeEnd time.Time,
	buckets int,
	aggregation string,
	filters MetricFilters,
) (string, []any, error) {
	return buildMetricsQuery(probeName, metricCols, colTypes, connectionID,
		timeStart, timeEnd, buckets, aggregation, filters, true)
}

// peakColumnAlias names the per-bucket max of col in a peak query. The
// colon keeps it from matching any metric column, which IsValidIdentifier
// limits to letters, digits and underscores.
func peakColumnAlias(col string) string {
	return QuoteIdentifier("peak:" + col)
}

func buildMetricsQuery(
	probeName string,
	metricCols []string,
	colTypes map[string]string,
	connectionID int,
	timeStart, timeEnd time.Time,
	buckets int,
	aggregation string,
	filters MetricFilters,
	peaks bool,
) (string, []any, error) {
	if !IsValidAggregation(aggregation) {
		return "", nil, fmt.Errorf("invalid aggregation %q", aggregation)
	}

	bucketWidth := BucketWidth(timeStart, timeEnd, buckets)
	timeStart = AlignedWindowStart(timeStart, timeEnd, buckets)

	parts := metricQueryClauses(
		probeName, connectionID, timeStart, timeEnd, bucketWidth, filters)

	aggCols := GetAggSelectCols(metricCols, aggregation, colTypes)
	outCols := GetQualifiedSelectCols(metricCols, "data_buckets")
	if peaks {
		for _, col := range metricCols {
			alias := peakColumnAlias(col)
			aggCols = append(aggCols, AggregateExpr("max",
				QuoteIdentifier(col), colTypes[col])+" AS "+alias)
			outCols = append(outCols, "data_buckets."+alias)
		}
	}

	query := fmt.Sprintf(`
        WITH data_buckets AS (
            SELECT
                date_bin($1::interval, collected_at, $3) AS bucket_time,
                %s
            FROM %s
            GROUP BY date_bin($1::interval, collected_at, $3)
        ),
        all_buckets AS (
            SELECT bucket_time
            FROM generate_series($3::timestamptz, $4::timestamptz, $1::interval) AS g(bucket_time)
            WHERE g.bucket_time < $4::timestamptz
        )
        SELECT
            all_buckets.bucket_time,
            %s
        FROM all_buckets
        LEFT JOIN data_buckets ON all_buckets.bucket_time = data_buckets.bucket_time
        ORDER BY all_buckets.bucket_time
    `,
		strings.Join(aggCols, ", "),
		sampleSource(probeName, parts.where(), parts.statementFilter),
		strings.Join(outCols, ", "),
	)

	return query, parts.args, nil
}

// lookbackBound returns how far before the window start the rate/delta
// lookback (metricQueryParts.lookbackWhere) may reach for a predecessor
// sample, for a query whose bucket interval is bucketWidth. It is
// computed here and the resulting bound bound as a plain timestamp,
// because a ColdFront datastore cannot plan arithmetic on a bound
// timestamp (issue #755). It is the larger of:
//
//   - Three bucket widths. The stale-predecessor harm scales with the
//     bucket: a borrowed sample k widths back can inflate the first bucket
//     to k times a normal one, so k is kept small. One width is too few,
//     because a probe interval only slightly longer than the bucket would
//     never resolve and the first bucket would always under-report.
//   - A 30-minute floor. At the 150-bucket default a 1h window has 24s
//     buckets, and the coarsest counter probes charted (pg_stat_wal,
//     pg_stat_checkpointer, pg_sys_network_info) run every 600s, so three
//     widths alone would never reach their predecessor on the short
//     windows. On those windows the sample-less buckets already read zero
//     (the "comb"), so a first bucket carrying up to 30 minutes of
//     increase is at worst three teeth tall rather than a spike.
//
// At the 7d and 30d presets the bucket term dominates (67 minutes and 4.8
// hours a bucket), so a collector outage of a day or more falls outside
// the bound and the window starts from zero instead of a spike.
//
// The width is truncated to whole seconds first, exactly as the bucket
// interval argument ($1) is rendered, so the bound is the one the SQL
// expression GREATEST($1::interval * 3, INTERVAL '30 minutes') gave.
func lookbackBound(bucketWidth time.Duration) time.Duration {
	const (
		lookbackBuckets = 3
		lookbackFloor   = 30 * time.Minute
	)
	width := time.Duration(int(bucketWidth.Seconds())) * time.Second
	return max(lookbackBuckets*width, lookbackFloor)
}

// metricQueryParts holds the decomposed pieces of the shared metric query
// WHERE clause, so that a caller needing a variant of it (notably the
// rate/delta lookback below, which replaces the lower time bound) can
// reassemble the clauses instead of string-editing a finished clause.
type metricQueryParts struct {
	// filterClauses holds only the dimension filters (database, schema,
	// table, index, queryid), each already bound to its $N placeholder.
	filterClauses []string
	// args is the full ordered argument list: bucket interval, connection
	// ID, start time, end time, then one value per filter clause.
	args []any
	// statementFilter is the statement-database clause for
	// pg_stat_statements, which filterClauses holds only as its
	// statementDatabasePrefilter. It binds the last filter value, so
	// every query built from these parts must apply it: to the copy of a
	// reading sampleSource keeps and, for a rate or delta, to each
	// interval's ending reading after the LAG, so that an unresolved
	// statement keeps its predecessor whichever database it was read
	// through.
	statementFilter string
}

// where returns the standard WHERE clause: the connection, the
// half-open window [start, end) the buckets cover, and every dimension
// filter.
func (p metricQueryParts) where() string {
	clauses := make([]string, 0, len(p.filterClauses)+3)
	clauses = append(clauses,
		"connection_id = $2",
		"collected_at >= $3",
		"collected_at < $4")
	clauses = append(clauses, p.filterClauses...)
	return strings.Join(clauses, " AND ")
}

// lookbackWhere returns the WHERE clause used by the rate/delta sample
// query. It is the standard clause with the lower time bound widened to
// also admit the latest sample taken strictly before the window start that
// matches the same connection and dimension filters.
//
// That extra sample exists only to feed the LAG: without it the first
// in-window sample has no predecessor, so any counter increase between the
// last pre-window sample and it is lost and the first bucket under-reports
// (a NULL rate, and a zero delta). The rate_samples CTE therefore drops
// rows before the window start again after the LAG has been computed, so
// the borrowed sample never becomes a bucket of its own.
//
// COALESCE falls back to the window start when no earlier sample exists
// within reach, which reduces the clause to the standard lower bound and
// leaves the behavior of a window with no history exactly as it was: the
// first in-window sample then has no LAG and contributes a zero delta and
// no rate.
//
// The search for that earlier sample is bounded below by
// lookbackBound, so a predecessor left behind by a long collection gap is
// not borrowed. Without the bound, a window opened after the collector had
// been down for days would attribute every commit of those days to its
// first bucket, and autoscale would flatten the real buckets onto the axis;
// the per-second form is damped by dividing by the true elapsed time but
// still presents a multi-day average as the first bucket's rate. Beyond
// the bound the first bucket under-reports by one probe interval instead,
// which is the lesser harm. The bound also confines the MAX scan to at
// most a couple of partitions of the probe table. lowerParam is the
// placeholder of that bound, the window start less lookbackBound,
// computed by the caller.
func (p metricQueryParts) lookbackWhere(probeName, lowerParam string) string {
	priorClauses := make([]string, 0, len(p.filterClauses)+3)
	priorClauses = append(priorClauses,
		"connection_id = $2",
		"collected_at < $3",
		"collected_at >= "+lowerParam)
	priorClauses = append(priorClauses, p.filterClauses...)

	lowerBound := fmt.Sprintf(
		"collected_at >= COALESCE((SELECT MAX(collected_at) "+
			"FROM metrics.%s WHERE %s), $3)",
		QuoteIdentifier(probeName), strings.Join(priorClauses, " AND "))

	clauses := make([]string, 0, len(p.filterClauses)+3)
	clauses = append(clauses,
		"connection_id = $2",
		lowerBound,
		"collected_at < $4")
	clauses = append(clauses, p.filterClauses...)
	return strings.Join(clauses, " AND ")
}

// metricQueryClauses builds the decomposed WHERE clause pieces and the
// leading query arguments shared by every metrics query builder. The
// args are, in order: the bucket interval string, the connection ID, the
// start time, the end time, and then any filter values; the clauses
// reference $2, $3, $4 and any filter placeholders from $5. The probe
// name selects the registry's entity exclusion for the probe, if any, which
// joins the filter clauses so that the raw, derived and lookback queries all
// leave the excluded entities out.
func metricQueryClauses(
	probeName string,
	connectionID int,
	timeStart, timeEnd time.Time,
	bucketWidth time.Duration,
	filters MetricFilters,
) metricQueryParts {
	parts := metricQueryParts{
		args: []any{
			fmt.Sprintf("%d seconds", int(bucketWidth.Seconds())),
			connectionID,
			timeStart,
			timeEnd,
		},
	}
	argNum := 5

	if filters.DatabaseName != "" && filters.DatabaseColumn != "" {
		parts.filterClauses = append(parts.filterClauses,
			fmt.Sprintf("%s = $%d", QuoteIdentifier(filters.DatabaseColumn), argNum))
		parts.args = append(parts.args, filters.DatabaseName)
		argNum++
	}

	if filters.SchemaName != "" {
		parts.filterClauses = append(parts.filterClauses,
			fmt.Sprintf("schemaname = $%d", argNum))
		parts.args = append(parts.args, filters.SchemaName)
		argNum++
	}

	if filters.TableName != "" {
		parts.filterClauses = append(parts.filterClauses,
			fmt.Sprintf("relname = $%d", argNum))
		parts.args = append(parts.args, filters.TableName)
		argNum++
	}

	// IndexName filters on indexrelname, mirroring the SchemaName/TableName
	// filters above. Like those, it applies no probe-column-existence check:
	// if the probe table has no indexrelname column the query simply fails at
	// execution time, exactly as an unsupported schemaname/relname filter
	// would. This keeps the validation semantics identical across dimensions.
	if filters.IndexName != "" {
		parts.filterClauses = append(parts.filterClauses,
			fmt.Sprintf("indexrelname = $%d", argNum))
		parts.args = append(parts.args, filters.IndexName)
		argNum++
	}

	// MountPoint filters on mount_point, mirroring the dimension filters
	// above. Like those, it applies no probe-column-existence check: if the
	// probe table has no mount_point column the query simply fails at
	// execution time, keeping the validation semantics identical across
	// dimensions.
	if filters.MountPoint != "" {
		parts.filterClauses = append(parts.filterClauses,
			fmt.Sprintf("mount_point = $%d", argNum))
		parts.args = append(parts.args, filters.MountPoint)
		argNum++
	}

	// QueryID filters on the pg_stat_statements query identifier, bound
	// as a bigint so the comparison can use the queryid index. Like the
	// dimension filters above it applies no probe-column-existence check.
	if filters.QueryID != nil {
		parts.filterClauses = append(parts.filterClauses,
			fmt.Sprintf("queryid = $%d", argNum))
		parts.args = append(parts.args, *filters.QueryID)
		argNum++
	}

	// StatementDatabase is the last filter, so argNum is not advanced
	// past its values. A new filter added below must advance it first.
	// Note that BuildDerivedMetricsQuery appends more arguments after
	// the filter values, from position len(parts.args)+1.
	if filters.StatementDatabase != nil {
		clause, args := statementDatabaseClause(filters.StatementDatabase, argNum)
		if probeName == statementCopiesProbe {
			parts.filterClauses = append(parts.filterClauses,
				statementDatabasePrefilter(argNum))
			parts.statementFilter = clause
		} else {
			parts.filterClauses = append(parts.filterClauses, clause)
		}
		parts.args = append(parts.args, args...)
	}

	// The system-schema exclusion is likewise a constant fragment with no
	// bound value, so it leaves the $N layout untouched as well.
	if filters.ExcludeSystemSchemas {
		parts.filterClauses = append(parts.filterClauses, SystemSchemaPredicate)
	}

	// The registry's exclusion is a fixed fragment with no bound value
	// (for example interface_name NOT IN ('lo', 'lo0')), so it adds no
	// argument and leaves the $N layout untouched.
	if excl := ProbeEntityExclusion(probeName); excl != "" {
		parts.filterClauses = append(parts.filterClauses, excl)
	}

	return parts
}

// rateSampleExpr returns the per-sample value expression for the rate-like
// derived kinds, in terms of the total_<idx>/prev_<idx> counter pair and
// elapsed_sec of the rate_samples CTE. A per-second rate divides the
// counter increase by the elapsed seconds; a time share expresses a
// millisecond increase as a percentage of the elapsed wall-clock time; a
// session average expresses a millisecond increase summed across sessions
// as the number of sessions that would account for it.
func rateSampleExpr(kind DerivedMetricKind, idx int) string {
	delta := fmt.Sprintf("(total_%d - prev_%d)::float", idx, idx)
	switch kind {
	case DerivedTimeShare:
		return "100.0 * " + delta + " / (elapsed_sec * 1000.0)"
	case DerivedSessionAverage:
		return delta + " / (elapsed_sec * 1000.0)"
	}
	return delta + " / elapsed_sec"
}

// rateAggExpr builds the bucket-level aggregation expression for one
// per-second rate column. The inner per-sample rate is exposed as rate_<idx>
// in the rate_samples CTE. NULL per-sample rates (counter resets or invalid
// elapsed times) are ignored by the standard aggregates; for "last" they are
// filtered out explicitly so a reset never becomes the reported value.
func rateAggExpr(aggregation string, idx int, outputName string) string {
	alias := QuoteIdentifier(outputName)
	if aggregation == "last" {
		return fmt.Sprintf(
			"(array_agg(rate_%d ORDER BY collected_at DESC) "+
				"FILTER (WHERE rate_%d IS NOT NULL))[1] AS %s",
			idx, idx, alias)
	}
	return fmt.Sprintf("%s(rate_%d) AS %s", aggregation, idx, alias)
}

// deltaAggExpr builds the bucket-level aggregation expression for one
// per-bucket delta column. The inner per-sample delta is exposed as
// delta_<idx> in the rate_samples CTE and is already zero for a counter
// reset or for a sample with no predecessor at all, so SUM is the only
// meaningful bucket aggregate and the requested aggregation is ignored:
// averaging or taking the last of a set of increments would under-report
// the events that actually occurred in the bucket.
func deltaAggExpr(idx int, outputName string) string {
	return fmt.Sprintf("SUM(delta_%d) AS %s", idx, QuoteIdentifier(outputName))
}

// ratioTupleExpr builds the bucket-level aggregation expression for one
// per-sample tuple total feeding the dead-tuple ratio. The totals come from
// the ratio_samples CTE, which has already summed the column across every
// relation in a sample, so each row is the whole filtered set (a database,
// or a single table) at one collected_at. Only "last" needs distinct
// handling, mirroring rateAggExpr: it picks the latest sample's total in the
// bucket so the ratio reflects the most recent live/dead counts. Every other
// aggregation collapses the bucket with SUM, which equals summing every
// relation's row in the bucket, matching the prior behavior.
func ratioTupleExpr(aggregation, column string) string {
	q := QuoteIdentifier(column)
	if aggregation == "last" {
		return fmt.Sprintf("(array_agg(%s ORDER BY collected_at DESC))[1]", q)
	}
	return fmt.Sprintf("SUM(%s)", q)
}

// BuildDerivedMetricsQuery constructs a time-bucketed SQL query for the
// derived metrics (per-second rates, per-bucket counter deltas, and the
// dead-tuple ratio) of a probe. It shares the same bucketing, gap-filling
// (generate_series), filtering, and argument layout as BuildMetricsQuery, so
// the caller can scan and apply LOCF identically. Output columns follow the
// order of the derived slice.
//
// Rates and deltas are computed from the same LAG over consecutive samples
// and therefore share one rate_samples/rate_buckets pair, so both kinds may
// be requested together for the same or for different base columns.
//
// entityCols names the probe's entity-key columns (the primary key less
// connection_id and collected_at, see GetProbeEntityKeyColumns), such as
// interface_name for pg_sys_network_info or datname for pg_stat_database.
// The LAG is partitioned by them, so each entity's counter is differenced
// against its own previous reading and only the resulting per-entity
// changes are summed. Summing the counters first and differencing the sum
// would be wrong whenever the entity set changes between samples: an
// interface that disappears drops the sum by its lifetime total, which the
// reset guard turns into a lost sample, and one that appears folds its
// lifetime total into a single interval. With the partition a vanished
// entity simply stops contributing and a new one contributes nothing until
// its second sample. A single-row probe has no entity columns and reduces
// to the unpartitioned form. pg_stat_statements is read through
// sampleSource and partitioned without database_name
// (sampleEntityColumns), so a statement's counter is one series however
// many databases its readings were taken through.
//
// The sample query feeding that LAG reaches one sample back beyond the
// window start (see metricQueryParts.lookbackWhere), so the counter
// increase between the last sample before the window and the first sample
// inside it lands in the first bucket rather than being dropped; the
// borrowed sample is excluded from rate_samples' output and never becomes
// a bucket. A delta bucket with no sample of its own reads 0 rather than
// NULL when an accepted sample interval spans it: it saw no counter
// reading, and its events are counted by the next sample's delta, so
// carrying the previous bucket's value forward (which the caller's LOCF
// fill would do for a NULL) would double count them. Where no accepted
// interval spans the bucket, nothing counts those events anywhere, so the
// bucket is NULL: before the probe's first sample, after its last, and
// through a collection outage, where the delta breaks exactly as the rate
// does. A connection whose probe has never run, is disabled or is failing
// therefore yields every bucket NULL and the dashboard shows its no-data
// state instead of a confident flat zero.
//
// Two guards apply to every counter-derived sample (issue #402). A sample
// whose spacing from its predecessor exceeds maxElapsed (the caller passes
// MaxElapsedIntervals probe intervals) is a collection gap: its rate and
// its delta are NULL, and a bucket holding only such samples reports NULL
// rather than 0 through the gap_<i> flag, so the chart shows a break where
// the collector was down instead of averaging the outage into one bar.
// And when the registry names a stats_reset marker for the base column
// (ResetColumnFor) and allCols shows the table has it, the marker is
// carried alongside each counter and a change in it between consecutive
// samples invalidates the interval: the rate, time share and session
// average become NULL and the delta contributes 0, exactly as a negative
// delta does. A marker absent from allCols (a collector schema predating
// the column) is dropped silently, so the negative-delta guard alone
// applies as before.
func BuildDerivedMetricsQuery(
	probeName string,
	derived []DerivedMetric,
	entityCols []string,
	allCols []string,
	connectionID int,
	timeStart, timeEnd time.Time,
	buckets int,
	aggregation string,
	filters MetricFilters,
	maxElapsed time.Duration,
) (string, []any, error) {
	if len(derived) == 0 {
		return "", nil, fmt.Errorf("no derived metrics requested")
	}
	if !IsValidAggregation(aggregation) {
		return "", nil, fmt.Errorf("invalid aggregation %q", aggregation)
	}

	bucketWidth := BucketWidth(timeStart, timeEnd, buckets)
	timeStart = AlignedWindowStart(timeStart, timeEnd, buckets)

	// counters holds every metric derived from the sample-to-sample change
	// of a cumulative counter column, whichever kind it is; they share the
	// rate_samples and rate_buckets CTEs below.
	var counters []DerivedMetric
	hasRatio := false
	hasDelta := false
	for _, d := range derived {
		if d.Kind == DerivedDelta {
			hasDelta = true
		}
		switch d.Kind {
		case DerivedPerSec, DerivedDelta, DerivedTimeShare, DerivedSessionAverage:
			counters = append(counters, d)
		case DerivedDeadTupleRatio:
			hasRatio = true
		default:
			return "", nil, fmt.Errorf(
				"unknown derived metric kind for %q", d.OutputName)
		}
	}

	parts := metricQueryClauses(
		probeName, connectionID, timeStart, timeEnd, bucketWidth, filters)
	whereSQL := parts.where()
	queryArgs := append([]any{}, parts.args...)
	// The gap bound is the one argument after the filter values; the
	// filter placeholders end at len(parts.args), so it takes the next. It
	// is only bound when a counter-derived metric references it, since
	// PostgreSQL rejects an argument no placeholder uses.
	maxElapsedArg := fmt.Sprintf("$%d::float8", len(parts.args)+1)
	// The lookback's lower bound follows it, computed here rather than in
	// SQL (see lookbackBound).
	lookbackArg := fmt.Sprintf("$%d", len(parts.args)+2)
	if len(counters) > 0 {
		queryArgs = append(queryArgs, maxElapsed.Seconds(),
			timeStart.Add(-lookbackBound(bucketWidth)))
	}

	hasColumn := make(map[string]bool, len(allCols))
	for _, c := range allCols {
		hasColumn[c] = true
	}

	var ctes []string
	var joins []string

	if len(counters) > 0 {
		// Every entity-key column is validated against information_schema
		// by GetProbeEntityKeyColumns and quoted here; nothing caller
		// supplied reaches this list.
		var entityKeys []string
		for _, col := range sampleEntityColumns(probeName, entityCols) {
			entityKeys = append(entityKeys, QuoteIdentifier(col))
		}
		// With entity keys the LAG runs per entity and the inner GROUP BY
		// keeps one row per entity and sample; without them both collapse
		// to the single-row form.
		partition := ""
		groupBy := "collected_at"
		if len(entityKeys) > 0 {
			partition = "PARTITION BY " + strings.Join(entityKeys, ", ") + " "
			groupBy = "collected_at, " + strings.Join(entityKeys, ", ")
		}

		var innerCols []string
		var sampleCols []string
		var entitySumCols []string
		var bucketCols []string
		// The statement-database filter runs after the LAG, on each
		// interval's ending reading (see metricQueryParts), and tests its
		// dbid, an entity key, and its stored database_name, which is
		// not one, so the latter is carried up; each group holds one
		// copy of one reading, so MAX is that copy's name.
		sampleWhere := "collected_at >= $3"
		if parts.statementFilter != "" {
			innerCols = append(innerCols, "MAX(database_name) AS database_name")
			sampleWhere += " AND " + parts.statementFilter
		}
		// A delta zero-fills a sample-less bucket only when an accepted
		// interval spans it, which needs each sample's predecessor time
		// carried up to rate_samples; nothing else reads it.
		if hasDelta {
			innerCols = append(innerCols, fmt.Sprintf(
				"LAG(collected_at) OVER (%sORDER BY collected_at) "+
					"AS prev_collected_at", partition))
			sampleCols = append(sampleCols, "prev_collected_at")
			entitySumCols = append(entitySumCols,
				"MAX(prev_collected_at) AS prev_collected_at")
		}
		for i, d := range counters {
			qb := QuoteIdentifier(d.BaseColumn)
			innerCols = append(innerCols,
				fmt.Sprintf("SUM(%s) AS total_%d", qb, i),
				fmt.Sprintf(
					"LAG(SUM(%s)) OVER (%sORDER BY collected_at) AS prev_%d",
					qb, partition, i))

			// The reset guard: a stats_reset marker that differs between
			// a sample and its predecessor means the counter was reset in
			// between, even when it happens to read higher than before.
			// IS NOT DISTINCT FROM keeps an interval whose marker is NULL
			// on both sides (pg_stat_wal on PostgreSQL 13, say) valid.
			// The marker is only referenced when the table has it, so a
			// collector schema without the column still works.
			resetGuard := ""
			if resetCol := ResetColumnFor(probeName, d.BaseColumn); resetCol != "" &&
				hasColumn[resetCol] {
				qr := QuoteIdentifier(resetCol)
				innerCols = append(innerCols,
					fmt.Sprintf("MAX(%s) AS reset_%d", qr, i),
					fmt.Sprintf(
						"LAG(MAX(%s)) OVER (%sORDER BY collected_at) AS prev_reset_%d",
						qr, partition, i))
				resetGuard = fmt.Sprintf(
					" AND reset_%d IS NOT DISTINCT FROM prev_reset_%d", i, i)
			}

			if d.Kind == DerivedDelta {
				// A missing LAG (only the very first sample the probe ever
				// recorded for this connection and filter set, since the
				// window borrows one earlier sample) contributes zero, so
				// the bucket SUM stays defined and the first bucket of a
				// probe's history reads 0 rather than as a gap. An
				// interval longer than the gap bound is NULL: the events
				// in it are unknown and the bucket must not read 0. So is
				// a sample whose reading is itself NULL, as when the
				// server's version has no such counter. A
				// negative delta or a reset-marker change (a counter reset
				// from pg_stat_reset() or a server restart) contributes
				// nothing, matching the rate guard below.
				sampleCols = append(sampleCols, fmt.Sprintf(
					"CASE WHEN total_%d IS NULL THEN NULL "+
						"WHEN prev_%d IS NULL THEN 0 "+
						"WHEN elapsed_sec > %s THEN NULL "+
						"WHEN (total_%d - prev_%d) >= 0%s "+
						"THEN (total_%d - prev_%d) ELSE 0 "+
						"END AS delta_%d",
					i, i, maxElapsedArg, i, i, resetGuard, i, i, i))
				entitySumCols = append(entitySumCols,
					fmt.Sprintf("SUM(delta_%d) AS delta_%d", i, i))
				bucketCols = append(bucketCols,
					deltaAggExpr(i, d.OutputName),
					// True when the bucket holds samples but every one of
					// them was rejected: the bucket is a gap, not a zero.
					fmt.Sprintf("COUNT(delta_%d) = 0 AS gap_%d", i, i))
				continue
			}
			// Discard negative deltas and reset-marker changes (a counter
			// reset from pg_stat_reset() or a server restart), non-positive
			// elapsed times (duplicate or out-of-order samples) and
			// intervals longer than the gap bound (a collection outage) so
			// none yields a bogus rate; such rows become NULL and are
			// dropped by the bucket aggregate. The time share and session
			// average are the same rate with a scale factor, so they share
			// the guard and the rate_i slot.
			sampleCols = append(sampleCols, fmt.Sprintf(
				"CASE WHEN (total_%d - prev_%d) >= 0 AND elapsed_sec > 0 "+
					"AND elapsed_sec <= %s%s "+
					"THEN %s END AS rate_%d",
				i, i, maxElapsedArg, resetGuard, rateSampleExpr(d.Kind, i), i))
			// SUM skips a NULL per-entity rate, so one entity's reset
			// drops only its own share of that sample's total rate; the
			// sample is NULL only when every entity was discarded.
			entitySumCols = append(entitySumCols,
				fmt.Sprintf("SUM(rate_%d) AS rate_%d", i, i))
			bucketCols = append(bucketCols,
				rateAggExpr(aggregation, i, d.OutputName))
		}

		// The innermost query reads one extra sample from before the window
		// (see lookbackWhere) purely so the first in-window sample has a LAG
		// to subtract from; the middle WHERE then drops it again, so it
		// contributes its counter reading without becoming a bucket. The
		// per-entity changes are then summed per sample time so the bucket
		// stage sees one row per sample whatever the entity count.
		ctes = append(ctes, fmt.Sprintf(`
        rate_samples AS (
            SELECT
                collected_at,
                %s
            FROM (
                SELECT
                    collected_at,
                    %s
                FROM (
                    SELECT
                        %s,
                        %s,
                        EXTRACT(EPOCH FROM collected_at
                            - LAG(collected_at) OVER (%sORDER BY collected_at)
                        )::float8 AS elapsed_sec
                    FROM %s
                    GROUP BY %s
                ) samples
                WHERE %s
            ) entity_samples
            GROUP BY collected_at
        )`,
			strings.Join(entitySumCols, ",\n                "),
			strings.Join(sampleCols, ",\n                    "),
			groupBy,
			strings.Join(innerCols, ",\n                        "),
			partition,
			sampleSource(probeName, parts.lookbackWhere(probeName, lookbackArg), ""),
			groupBy,
			sampleWhere,
		))

		ctes = append(ctes, fmt.Sprintf(`
        rate_buckets AS (
            SELECT
                date_bin($1::interval, collected_at, $3) AS bucket_time,
                %s
            FROM rate_samples
            GROUP BY date_bin($1::interval, collected_at, $3)
        )`,
			strings.Join(bucketCols, ",\n                "),
		))

		joins = append(joins,
			"LEFT JOIN rate_buckets ON all_buckets.bucket_time = rate_buckets.bucket_time")
	}

	if hasRatio {
		// The probe holds one row per relation at each collected_at, so
		// ratio_samples first totals the live and dead tuples of every
		// relation the filters keep at each sample; the bucket stage then
		// works on those totals. Picking "last" straight from the
		// per-relation rows would return one arbitrary relation's counts
		// rather than the total (issue #869).
		//
		// The ratio is expressed on a 0-100 percentage scale (not a 0-1
		// fraction) to match what the client dashboards render. A sample
		// whose relations hold no tuples at all is a genuine 0%; a bucket
		// with no sample has no row here and is NULL (which the gauge
		// carry-forward in scanSeriesRows may then fill, as for any gauge).
		liveExpr := ratioTupleExpr(aggregation, "live_tup")
		deadExpr := ratioTupleExpr(aggregation, "dead_tup")

		// With the system-schema exclusion, the predicate must not drop a
		// sample's rows before grouping: a sample of a database that has
		// no user relations left would otherwise vanish, and "last" would
		// keep reporting an older sample's ratio. So the sample times come
		// from every row the other filters keep (the database filter still
		// scopes them), and the exclusion moves into FILTER clauses on the
		// sums. A sample with no user relation then totals 0 live and 0
		// dead tuples, a 0% ratio, while a bucket with no sample at all
		// still has no row here. The predicate binds nothing, so the
		// argument layout is the same with or without it.
		ratioWhere := whereSQL
		liveSum := `SUM("n_live_tup")`
		deadSum := `SUM("n_dead_tup")`
		if filters.ExcludeSystemSchemas {
			unfiltered := filters
			unfiltered.ExcludeSystemSchemas = false
			ratioWhere = metricQueryClauses(
				probeName, connectionID, timeStart, timeEnd, bucketWidth,
				unfiltered).where()
			userRows := "FILTER (WHERE " + SystemSchemaPredicate + ")"
			liveSum = fmt.Sprintf(
				`CASE WHEN COUNT(*) %[1]s = 0 THEN 0 ELSE SUM("n_live_tup") %[1]s END`,
				userRows)
			deadSum = fmt.Sprintf(
				`CASE WHEN COUNT(*) %[1]s = 0 THEN 0 ELSE SUM("n_dead_tup") %[1]s END`,
				userRows)
		}
		ctes = append(ctes, fmt.Sprintf(`
        ratio_samples AS (
            SELECT
                collected_at,
                %[3]s AS live_tup,
                %[4]s AS dead_tup
            FROM metrics.%[1]s
            WHERE %[2]s
            GROUP BY collected_at
        )`,
			QuoteIdentifier(probeName),
			ratioWhere,
			liveSum,
			deadSum,
		))
		ctes = append(ctes, fmt.Sprintf(`
        ratio_buckets AS (
            SELECT
                date_bin($1::interval, collected_at, $3) AS bucket_time,
                CASE WHEN %[1]s + %[2]s = 0 THEN 0
                     ELSE %[2]s::float
                          / (%[1]s + %[2]s)::float * 100.0
                END AS dead_tuple_ratio
            FROM ratio_samples
            GROUP BY date_bin($1::interval, collected_at, $3)
        )`,
			liveExpr,
			deadExpr,
		))

		joins = append(joins,
			"LEFT JOIN ratio_buckets ON all_buckets.bucket_time = ratio_buckets.bucket_time")
	}

	// counterIndex maps a counter-derived output back to its slot in the
	// rate_samples/rate_buckets CTEs, so the delta select can name its
	// gap flag.
	counterIndex := make(map[string]int, len(counters))
	for i, d := range counters {
		counterIndex[d.OutputName] = i
	}

	var selectCols []string
	for _, d := range derived {
		switch d.Kind {
		case DerivedPerSec, DerivedTimeShare, DerivedSessionAverage:
			selectCols = append(selectCols,
				"rate_buckets."+QuoteIdentifier(d.OutputName))
		case DerivedDelta:
			// A bucket holding samples reports their summed increments,
			// unless every one of them was rejected (gap_<i>), which is a
			// gap rather than a zero.
			//
			// A bucket holding no sample reads 0 only when an accepted
			// interval spans it: see the double-counting note on this
			// function. Its events are counted by the delta of the next
			// sample, so reporting them here as well (which the caller's
			// LOCF fill would do for a NULL) would count them twice. That
			// reasoning depends on the spanning interval being accepted:
			// when it was rejected by the gap bound, or when there is no
			// spanning sample at all (before the probe's first reading,
			// after its last, or across a collection outage), nothing
			// counts those events anywhere and the bucket is unknown, not
			// zero. Such a bucket is NULL, exactly as the rate is, so a
			// multi-bucket outage draws one break rather than a run of
			// confident zero bars followed by a single null.
			//
			// The span test is the standard half-open overlap: the
			// interval (prev_collected_at, collected_at] meets the bucket
			// [bucket_time, bucket_time + width).
			q := QuoteIdentifier(d.OutputName)
			i := counterIndex[d.OutputName]
			selectCols = append(selectCols, fmt.Sprintf(
				"CASE WHEN rate_buckets.bucket_time IS NOT NULL "+
					"THEN CASE WHEN COALESCE(rate_buckets.gap_%[1]d, false) "+
					"THEN NULL ELSE COALESCE(rate_buckets.%[2]s, 0) END "+
					"WHEN EXISTS (SELECT 1 FROM rate_samples s "+
					"WHERE s.delta_%[1]d IS NOT NULL "+
					"AND s.prev_collected_at IS NOT NULL "+
					"AND s.prev_collected_at < all_buckets.bucket_time + $1::interval "+
					"AND s.collected_at >= all_buckets.bucket_time) "+
					"THEN 0 END AS %[2]s",
				i, q))
		case DerivedDeadTupleRatio:
			selectCols = append(selectCols, "ratio_buckets.dead_tuple_ratio")
		}
	}

	ctes = append(ctes, `
        all_buckets AS (
            SELECT bucket_time
            FROM generate_series($3::timestamptz, $4::timestamptz, $1::interval) AS g(bucket_time)
            WHERE g.bucket_time < $4::timestamptz
        )`)

	query := fmt.Sprintf(`
        WITH %s
        SELECT
            all_buckets.bucket_time,
            %s
        FROM all_buckets
        %s
        ORDER BY all_buckets.bucket_time
    `,
		strings.Join(ctes, ","),
		strings.Join(selectCols, ",\n            "),
		strings.Join(joins, "\n        "),
	)

	return query, queryArgs, nil
}

// derivedSuffixRule describes one derived-metric name suffix: which kinds
// of base column it accepts, what it computes and what unit it reports.
type derivedSuffixRule struct {
	suffix string
	kind   DerivedMetricKind
	// purpose completes "no numeric column X to compute <purpose>".
	purpose string
	// wants names the kind a mismatch error contrasts against.
	wants ColumnKind
	// accepts reports whether a base column of the given kind is valid.
	accepts func(ColumnKind) bool
	// unit returns the reported unit for a base column of the given kind.
	unit func(ColumnKind) string
}

// derivedSuffixRules lists the suffix forms in the order they are tried.
// None is a suffix of another, so the order carries no precedence.
var derivedSuffixRules = []derivedSuffixRule{
	{
		suffix:  "_per_sec",
		kind:    DerivedPerSec,
		purpose: "a per-second rate",
		wants:   KindCounter,
		accepts: func(k ColumnKind) bool { return k == KindCounter },
		unit:    func(ColumnKind) string { return "/s" },
	},
	{
		suffix:  "_delta",
		kind:    DerivedDelta,
		purpose: "a per-bucket delta",
		wants:   KindCounter,
		accepts: func(k ColumnKind) bool {
			return k == KindCounter || k == KindTimeCounter ||
				k == KindSessionTimeCounter
		},
		unit: func(k ColumnKind) string {
			if k == KindTimeCounter || k == KindSessionTimeCounter {
				return "ms"
			}
			return ""
		},
	},
	{
		suffix:  "_pct",
		kind:    DerivedTimeShare,
		purpose: "a share of wall-clock time",
		wants:   KindTimeCounter,
		accepts: func(k ColumnKind) bool { return k == KindTimeCounter },
		unit:    func(ColumnKind) string { return "%" },
	},
	{
		suffix:  "_sessions",
		kind:    DerivedSessionAverage,
		purpose: "an average session count",
		wants:   KindSessionTimeCounter,
		accepts: func(k ColumnKind) bool { return k == KindSessionTimeCounter },
		unit:    func(ColumnKind) string { return "sessions" },
	},
}

// derivedKindError explains why base cannot feed the requested derived
// metric m, naming the column's registered kind. For a _per_sec request on
// a time kind it points at the derived name that does make sense, because
// a millisecond counter divided by seconds is a dimensionless number that
// only looks like a rate.
func derivedKindError(
	m, probeName, base string, got ColumnKind, rule derivedSuffixRule,
) error {
	hint := ""
	if rule.kind == DerivedPerSec {
		switch got {
		case KindTimeCounter:
			hint = fmt.Sprintf("; request %q for the share of wall-clock time",
				base+"_pct")
		case KindSessionTimeCounter:
			hint = fmt.Sprintf("; request %q for the average number of sessions",
				base+"_sessions")
		}
	}
	return fmt.Errorf(
		"metric %q not supported for probe %q: %q is a %s, not a %s%s",
		m, probeName, base, got, rule.wants, hint)
}

// classifyMetrics splits the requested metric names into raw columns and
// derived metrics while preserving request order. When no metrics are
// requested, all discovered numeric columns are treated as raw metrics.
//
// A name that matches a real numeric column is a raw metric (a real column
// always wins, even if it happens to end in a derived suffix). Otherwise a
// name ending in one of the derivedSuffixRules suffixes is a derived metric
// whose prefix must be a real numeric column of a kind the rule accepts,
// per the probe's column kind registry (ColumnKindFor): "_per_sec" needs a
// cumulative counter, "_delta" a counter or either time kind, "_pct" a
// cumulative time counter and "_sessions" a session time counter. The
// literal name "dead_tuple_ratio" is accepted only when the probe exposes
// both n_live_tup and n_dead_tup. Anything else is a client error.
func classifyMetrics(
	requestedMetrics []string,
	metricCols []string,
	probeName string,
) ([]string, []DerivedMetric, []string, error) {
	available := make(map[string]bool, len(metricCols))
	for _, c := range metricCols {
		available[c] = true
	}

	if len(requestedMetrics) == 0 {
		order := append([]string(nil), metricCols...)
		return metricCols, nil, order, nil
	}

	var rawCols []string
	var derived []DerivedMetric
	var outputOrder []string

	// A repeated metric name would otherwise be scanned twice and emit
	// duplicate data points under the same series key; silently drop the
	// repeat rather than erroring, since the client's intent is unambiguous.
	seen := make(map[string]struct{}, len(requestedMetrics))

	for _, m := range requestedMetrics {
		m = strings.TrimSpace(m)
		if !IsValidIdentifier(m) {
			return nil, nil, nil, fmt.Errorf("invalid metric name %q", m)
		}
		if _, exists := seen[m]; exists {
			continue
		}
		seen[m] = struct{}{}

		if available[m] {
			rawCols = append(rawCols, m)
			outputOrder = append(outputOrder, m)
			continue
		}

		d, matched, err := classifyDerivedSuffix(m, probeName, available)
		if err != nil {
			return nil, nil, nil, err
		}
		if matched {
			derived = append(derived, d)
			outputOrder = append(outputOrder, m)
			continue
		}

		if m == "dead_tuple_ratio" {
			if !available["n_live_tup"] || !available["n_dead_tup"] {
				return nil, nil, nil, fmt.Errorf(
					"metric %q not supported for probe %q: requires "+
						"n_live_tup and n_dead_tup columns", m, probeName)
			}
			derived = append(derived, DerivedMetric{
				OutputName: m,
				Kind:       DerivedDeadTupleRatio,
				Unit:       "%",
			})
			outputOrder = append(outputOrder, m)
			continue
		}

		return nil, nil, nil, fmt.Errorf(
			"metric %q not found in probe %q", m, probeName)
	}

	return rawCols, derived, outputOrder, nil
}

// classifyDerivedSuffix matches m against derivedSuffixRules. It returns
// matched=false when no rule's suffix applies, and an error when a suffix
// applies but the base column is missing or of the wrong kind.
func classifyDerivedSuffix(
	m, probeName string, available map[string]bool,
) (DerivedMetric, bool, error) {
	for _, rule := range derivedSuffixRules {
		if !strings.HasSuffix(m, rule.suffix) {
			continue
		}
		base := strings.TrimSuffix(m, rule.suffix)
		if !available[base] {
			return DerivedMetric{}, true, fmt.Errorf(
				"metric %q not found in probe %q: no numeric column %q "+
					"to compute %s", m, probeName, base, rule.purpose)
		}
		kind := ColumnKindFor(probeName, base)
		if !rule.accepts(kind) {
			return DerivedMetric{}, true,
				derivedKindError(m, probeName, base, kind, rule)
		}
		return DerivedMetric{
			OutputName: m,
			BaseColumn: base,
			Kind:       rule.kind,
			Unit:       rule.unit(kind),
		}, true, nil
	}
	return DerivedMetric{}, false, nil
}

// needsEntityKeys reports whether any of the derived metrics is computed
// from sample-to-sample counter changes and so needs the probe's entity-key
// columns to partition its LAG.
func needsEntityKeys(derived []DerivedMetric) bool {
	for _, d := range derived {
		switch d.Kind {
		case DerivedPerSec, DerivedDelta, DerivedTimeShare, DerivedSessionAverage:
			return true
		}
	}
	return false
}

// MetricsQueryResult is the response envelope of a bucketed metrics
// query. It describes the window that was actually queried alongside the
// data, so a client can anchor a chart axis to the requested range rather
// than infer it from whichever points came back.
type MetricsQueryResult struct {
	ProbeName     string `json:"probe_name"`
	ConnectionIDs []int  `json:"connection_ids"`
	// TimeRange echoes the range selection the caller asked for, such as
	// "1h" or "custom". The query layer does not see the parameter, so
	// the HTTP boundary sets it.
	TimeRange string `json:"time_range"`
	// TimeStart and TimeEnd are the resolved absolute window, so a preset
	// range and a custom one are described identically. TimeStart is where
	// the first bucket starts (see AlignedWindowStart), up to one bucket
	// before the requested start when the width does not divide the span.
	TimeStart time.Time `json:"time_start"`
	TimeEnd   time.Time `json:"time_end"`
	// BucketSeconds is the width of one bucket in whole seconds, exactly
	// as the SQL used it: rounded up and floored at one second.
	BucketSeconds int `json:"bucket_seconds"`
	// Buckets is the number of buckets the window was divided into, and
	// so the most points a series holds: the requested count,
	// reduced when the probe's collection interval is too wide to fill
	// that many, and reduced further when the width is rounded up to
	// whole seconds (see BucketCount).
	Buckets     int            `json:"buckets"`
	Aggregation string         `json:"aggregation"`
	Series      []MetricSeries `json:"series"`
}

// QueryTimeSeries executes a metrics query and returns the results as
// MetricSeries slices. Each numeric column becomes its own series. When
// multiple connection IDs are provided, results are combined. The window
// is already resolved and validated by ResolveTimeWindow at the HTTP
// boundary.
func QueryTimeSeries(
	ctx context.Context,
	pool *pgxpool.Pool,
	probeName string,
	connectionIDs []int,
	window TimeWindow,
	filters MetricFilters,
	buckets int,
	aggregation string,
	requestedMetrics []string,
) (*MetricsQueryResult, error) {
	if !IsValidIdentifier(probeName) {
		return nil, fmt.Errorf("invalid probe name %q", probeName)
	}

	timeStart, timeEnd := window.Start, window.End

	// Verify probe exists
	exists, err := ProbeExists(ctx, pool, probeName)
	if err != nil {
		return nil, fmt.Errorf("failed to verify probe: %w", err)
	}
	if !exists {
		return nil, fmt.Errorf("probe %q not found", probeName)
	}
	if err := checkSystemSchemaFilter(ctx, pool, probeName, filters); err != nil {
		return nil, err
	}

	// Discover metric columns
	metricCols, colTypes, err := GetProbeMetricColumns(ctx, pool, probeName)
	if err != nil {
		return nil, fmt.Errorf("failed to get probe columns: %w", err)
	}

	// Split requested metrics into raw columns and derived metrics.
	rawCols, derived, outputOrder, err := classifyMetrics(
		requestedMetrics, metricCols, probeName)
	if err != nil {
		return nil, err
	}

	if len(outputOrder) == 0 {
		return nil, fmt.Errorf("no numeric metrics found in probe %q", probeName)
	}

	// Resolve the database column name for this probe table
	if filters.DatabaseName != "" && filters.DatabaseColumn == "" {
		dbCol, err := ResolveDatabaseColumn(ctx, pool, probeName)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve database column: %w", err)
		}
		filters.DatabaseColumn = dbCol
	}

	// Counter-derived metrics difference each entity's readings separately,
	// so they need the probe's entity-key columns; they also need the full
	// column set so the builder can tell whether the table carries the
	// stats_reset marker the registry names. The ratio reads absolute
	// values and needs neither.
	var entityCols, allCols []string
	if needsEntityKeys(derived) {
		entityCols, err = GetProbeEntityKeyColumns(ctx, pool, probeName)
		if err != nil {
			return nil, fmt.Errorf("failed to get probe entity keys: %w", err)
		}
		allCols, _, err = GetProbeAllColumns(ctx, pool, probeName)
		if err != nil {
			return nil, fmt.Errorf("failed to get probe columns: %w", err)
		}
	}

	// The probe's collection interval sets three things at once: the gap
	// bound beyond which a counter interval is rejected, how long a gauge
	// may be carried forward, and the finest bucket worth drawing.
	//
	// The first two judge samples that were collected under whatever
	// configuration was in force at the time, so they use the effective
	// interval: the configured one widened to the spacing the samples in
	// the window actually show. Tightening a probe's interval then cannot
	// retroactively turn its older, wider-spaced history into gaps.
	//
	// The bucket clamp stays on the configured interval: a bucket narrower
	// than the interval cannot hold a sample of its own, so the requested
	// count is clamped to one bucket per interval (raw and derived queries
	// share the clamp so their series stay aligned), and widening it on
	// sparse history would coarsen the whole chart rather than fix a gap.
	interval, effective, err := ResolveEffectiveInterval(
		ctx, pool, probeName, connectionIDs, window)
	if err != nil {
		return nil, err
	}
	maxBuckets := int(timeEnd.Sub(timeStart) / interval)
	if maxBuckets < 1 {
		maxBuckets = 1
	}
	if buckets > maxBuckets {
		buckets = maxBuckets
	}
	maxElapsed := time.Duration(MaxElapsedIntervals) * effective

	// Collect data across all connections
	dataMap := make(map[seriesKey][]MetricDataPoint)

	for _, connID := range connectionIDs {
		if len(rawCols) > 0 {
			query, queryArgs, err := BuildMetricsQuery(
				probeName, rawCols, colTypes, connID, timeStart, timeEnd,
				buckets, aggregation, filters)
			if err != nil {
				return nil, fmt.Errorf("failed to build query: %w", err)
			}
			fills := make([]fillPolicy, len(rawCols))
			for i := range fills {
				fills[i] = fillGauge
			}
			if err := scanSeriesRows(ctx, pool, query, queryArgs, rawCols,
				fills, effective, connID, dataMap); err != nil {
				return nil, err
			}
		}

		if len(derived) > 0 {
			query, queryArgs, err := BuildDerivedMetricsQuery(
				probeName, derived, entityCols, allCols, connID, timeStart,
				timeEnd, buckets, aggregation, filters, maxElapsed)
			if err != nil {
				return nil, fmt.Errorf("failed to build derived query: %w", err)
			}
			names := make([]string, len(derived))
			fills := make([]fillPolicy, len(derived))
			for i, d := range derived {
				names[i] = d.OutputName
				fills[i] = derivedFillPolicy(d.Kind)
			}
			if err := scanSeriesRows(ctx, pool, query, queryArgs, names,
				fills, effective, connID, dataMap); err != nil {
				return nil, err
			}
		}
	}

	// Raw columns carry no unit (the client knows its own columns); a
	// derived metric reports the unit classifyMetrics assigned it.
	units := make(map[string]string, len(derived))
	for _, d := range derived {
		units[d.OutputName] = d.Unit
	}

	// Build result series in the requested metric order.
	result := make([]MetricSeries, 0, len(outputOrder)*len(connectionIDs))
	for _, metric := range outputOrder {
		for _, connID := range connectionIDs {
			key := seriesKey{metric: metric, connectionID: connID}
			data := dataMap[key]
			if data == nil {
				data = []MetricDataPoint{}
			}

			name := metric
			if len(connectionIDs) > 1 {
				name = fmt.Sprintf("%s (conn %d)", metric, connID)
			}

			result = append(result, MetricSeries{
				Name:   name,
				Metric: metric,
				Data:   data,
				Unit:   units[metric],
			})
		}
	}

	// The reported width comes from the same helper, and the same
	// (possibly clamped) bucket count, that built the SQL, so it is the
	// width the buckets above actually have. The start is likewise the
	// aligned one the buckets begin at.
	return &MetricsQueryResult{
		ProbeName:     probeName,
		ConnectionIDs: connectionIDs,
		TimeStart:     AlignedWindowStart(timeStart, timeEnd, buckets),
		TimeEnd:       timeEnd,
		BucketSeconds: int(BucketWidth(timeStart, timeEnd, buckets).Seconds()),
		Buckets:       BucketCount(timeStart, timeEnd, buckets),
		Aggregation:   aggregation,
		Series:        result,
	}, nil
}

// seriesKey identifies a metric series by name and connection.
type seriesKey struct {
	metric       string
	connectionID int
}

// derivedFillPolicy returns the fill policy for a derived metric kind: the
// dead-tuple ratio is an absolute reading and carries like a gauge; every
// counter-derived kind describes a single interval and never carries.
func derivedFillPolicy(kind DerivedMetricKind) fillPolicy {
	if kind == DerivedDeadTupleRatio {
		return fillGauge
	}
	return fillNone
}

// lastObservation records the most recent real value of one series and
// the bucket it was seen in, for the gauge carry-forward.
type lastObservation struct {
	value float64
	at    time.Time
}

// scanSeriesRows executes a bucketed metrics query whose first selected
// column is the bucket time followed by one column per name in names, then
// accumulates the values into dataMap. Every bucket the query returns is
// emitted for every series, so all series in a response share one set of
// bucket times. A NULL bucket, or one holding a non-finite sample, is
// filled according to the series' fill policy in fills (parallel to
// names): a fillGauge series repeats its last real value whilst that value
// is at most MaxCarryIntervals probe intervals old, marking the point
// Filled, and a fillNone series, or a gauge whose last value is older than
// that, emits a nil Value.
func scanSeriesRows(
	ctx context.Context,
	pool *pgxpool.Pool,
	query string,
	queryArgs []any,
	names []string,
	fills []fillPolicy,
	interval time.Duration,
	connID int,
	dataMap map[seriesKey][]MetricDataPoint,
) error {
	rows, err := pool.Query(ctx, query, queryArgs...)
	if err != nil {
		return fmt.Errorf("failed to query metrics for connection %d: %w", connID, err)
	}
	defer rows.Close()

	maxCarry := time.Duration(MaxCarryIntervals) * interval
	last := make(map[string]lastObservation, len(names))

	for rows.Next() {
		values := make([]any, len(names)+1)
		valuePtrs := make([]any, len(names)+1)
		var bucketTime time.Time
		valuePtrs[0] = &bucketTime
		for i := range names {
			var v any
			values[i+1] = &v
			valuePtrs[i+1] = &values[i+1]
		}

		if err := rows.Scan(valuePtrs...); err != nil {
			return fmt.Errorf("failed to scan row: %w", err)
		}

		for i, name := range names {
			point := MetricDataPoint{Time: bucketTime}
			if val, ok := toFloat64(values[i+1]); ok {
				last[name] = lastObservation{value: val, at: bucketTime}
				point.Value = &val
			} else if prev, seen := last[name]; seen &&
				fills[i] == fillGauge && bucketTime.Sub(prev.at) <= maxCarry {
				carried := prev.value
				point.Value = &carried
				point.Filled = true
			}
			key := seriesKey{metric: name, connectionID: connID}
			dataMap[key] = append(dataMap[key], point)
		}
	}

	return rows.Err()
}

// baselinesQuery reads the metric_baselines rows QueryBaselines returns.
// $3 is the probe name (empty for any); a metric belongs to a probe when its
// name starts with the probe name and a dot, compared literally so an
// underscore in the probe name is not a LIKE wildcard. $4 is the database
// (NULL for any) and $5 the requested metric names (empty for all).
const baselinesQuery = `
        SELECT metric_name, database_name, period_type, hour_of_day,
               day_of_week, mean, stddev, min, max, sample_count,
               earliest_sample_at
          FROM metric_baselines
         WHERE connection_id = $1
           AND period_type = $2
           AND ($3::text = '' OR starts_with(metric_name, $3::text || '.'))
           AND ($4::text IS NULL OR database_name = $4::text)
           AND (cardinality($5::text[]) = 0 OR metric_name = ANY($5::text[]))
         ORDER BY metric_name, database_name NULLS FIRST,
                  day_of_week NULLS FIRST, hour_of_day NULLS FIRST
    `

// QueryBaselines returns the stored baseline rows of one period type for
// a connection, optionally restricted to a probe's metrics, a database
// and a list of metric names. Every row is returned as stored: rows of
// different periods or databases are never averaged together, since a
// mean of hourly means is not the mean of anything. A row holding a
// non-finite value is left out. See BaselineQueryOptions for the
// defaults.
func QueryBaselines(
	ctx context.Context,
	pool *pgxpool.Pool,
	connectionID int,
	probeName string,
	requestedMetrics []string,
	opts BaselineQueryOptions,
) ([]MetricBaseline, error) {
	periodType := opts.PeriodType
	if periodType == "" {
		periodType = DefaultBaselinePeriodType
	}
	if !IsValidBaselinePeriodType(periodType) {
		return nil, fmt.Errorf("invalid period_type %q: must be one of %s",
			periodType, strings.Join(BaselinePeriodTypes, ", "))
	}
	if requestedMetrics == nil {
		requestedMetrics = []string{}
	}

	rows, err := pool.Query(ctx, baselinesQuery, connectionID, periodType,
		probeName, opts.DatabaseName, requestedMetrics)
	if err != nil {
		return nil, fmt.Errorf("failed to query baselines: %w", err)
	}
	defer rows.Close()

	result := []MetricBaseline{}
	for rows.Next() {
		var b MetricBaseline
		if err := rows.Scan(&b.Metric, &b.DatabaseName, &b.PeriodType,
			&b.HourOfDay, &b.DayOfWeek, &b.Mean, &b.Stddev, &b.Min, &b.Max,
			&b.SampleCount, &b.EarliestSampleAt); err != nil {
			return nil, fmt.Errorf("failed to scan baseline row: %w", err)
		}
		b.P50 = b.Mean
		b.P95 = b.Mean + 2*b.Stddev
		b.P99 = b.Mean + 3*b.Stddev
		// A float column can hold NaN or +/-Inf, which encoding/json
		// cannot marshal; such a row is treated as missing.
		if !allFinite(b.Mean, b.Stddev, b.Min, b.Max, b.P95, b.P99) {
			continue
		}
		result = append(result, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating baselines: %w", err)
	}
	return result, nil
}

// ValidateOrder normalizes and validates a sort direction. It accepts
// "asc" or "desc" case-insensitively and defaults to "desc" when empty.
func ValidateOrder(order string) (string, error) {
	order = strings.ToLower(strings.TrimSpace(order))
	if order == "" {
		return "desc", nil
	}
	if order != "asc" && order != "desc" {
		return "", fmt.Errorf("invalid order %q: must be asc or desc", order)
	}
	return order, nil
}

// ResolveOrderByColumn validates an order_by request against the
// discovered metric columns of a probe table and returns the column to
// sort by. An empty request defaults to collected_at.
//
// order_by is validated against the discovered columns here, before the
// caller quotes it and interpolates it into an ORDER BY clause, because
// PostgreSQL parameter placeholders cannot bind identifiers; only values
// drawn from the trusted, discovered column set may reach the SQL text.
func ResolveOrderByColumn(orderBy string, metricCols []string) (string, error) {
	orderBy = strings.TrimSpace(orderBy)
	if orderBy == "" || orderBy == "collected_at" {
		return "collected_at", nil
	}
	for _, col := range metricCols {
		if col == orderBy {
			return orderBy, nil
		}
	}
	return "", fmt.Errorf(
		"invalid order_by %q: must be a metric column of the probe or collected_at",
		orderBy)
}

// GetProbeAllColumns discovers every column of a probe table in the
// metrics schema, returning the column names in ordinal order and a map
// from column name to its PostgreSQL data type.
func GetProbeAllColumns(ctx context.Context, pool *pgxpool.Pool, probeName string) ([]string, map[string]string, error) {
	query := `
        SELECT column_name, data_type
        FROM information_schema.columns
        WHERE table_schema = 'metrics'
            AND table_name = $1
        ORDER BY ordinal_position
    `

	rows, err := pool.Query(ctx, query, probeName)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var allCols []string
	colTypes := make(map[string]string)
	for rows.Next() {
		var name, dataType string
		if err := rows.Scan(&name, &dataType); err != nil {
			return nil, nil, err
		}
		allCols = append(allCols, name)
		colTypes[name] = dataType
	}

	return allCols, colTypes, rows.Err()
}

// buildLatestRowsQuery constructs a SQL statement that returns the most
// recent row of a probe table per monitored entity for the given
// connections and filters.
//
// "Most recent" always means the greatest collected_at, never the historical
// maximum of orderCol. An inner DISTINCT ON reduces the matching rows to each
// entity's newest sample (ordered by collected_at DESC) before the outer
// query ranks those per-entity latest rows by orderCol and applies the limit.
// A filter that pins a single entity therefore yields exactly that entity's
// newest row regardless of orderCol, and a broad multi-entity request ranks
// each entity by its own latest sample rather than by any stale historical
// peak.
//
// The entity key always includes connection_id, plus any text/name dimension
// columns (schemaname, relname, indexrelname, ...) the probe exposes. Keying
// on connection_id is essential: without it, two different monitored servers
// that happen to have a table with the same schema+table name would collapse
// into a single DISTINCT ON group, silently dropping one connection's latest
// sample. connection_id is present on every probe table, so the entity key is
// never empty and one query shape serves every probe, whether or not it has
// text/name dimension columns.
//
// Precondition: outputCols must already have the internal bookkeeping columns
// (connection_id, collected_at, inserted_at) stripped by
// selectLatestOutputColumns, and the columns that are never returned
// left out by ReturnableColumns. The inner subquery appends connection_id and
// collected_at itself, so if outputCols still contained them the subquery
// would emit duplicate column labels and the outer references would be
// ambiguous, breaking the query.
func buildLatestRowsQuery(
	probeName string,
	outputCols []string,
	colTypes map[string]string,
	connectionIDs []int,
	filters MetricFilters,
	orderCol string,
	order string,
	limit int,
) (string, []any) {
	// The inner query masks each column that can carry a credential under
	// its own name, so the DISTINCT ON, the sort and the result see only
	// the masked value; a column ReturnableColumns would have left out is
	// selected as NULL, failing closed.
	var selectParts, innerParts []string
	for _, col := range outputCols {
		quoted := QuoteIdentifier(col)
		selectParts = append(selectParts, quoted)
		expr, ok := MaskedProbeColumn(probeName, col, outputCols, QuoteIdentifier)
		switch {
		case !ok:
			expr = "NULL AS " + quoted
		case expr != quoted:
			expr += " AS " + quoted
		}
		innerParts = append(innerParts, expr)
	}
	// Each statement-text column is also selected as stored, for
	// RedactProbeRows to mask in Go (RawStatementColumns); the scan
	// columns QueryLatestRows passes end with the same aliases.
	for _, col := range RawStatementColumns(probeName, outputCols) {
		alias := QuoteIdentifier(RawStatementAlias(col))
		selectParts = append(selectParts, alias)
		innerParts = append(innerParts, QuoteIdentifier(col)+" AS "+alias)
	}
	selectClause := strings.Join(selectParts, ", ")

	var whereClauses []string
	var args []any
	argNum := 1

	// The connections are bound as one text list (IntArrayExpr), which a
	// ColdFront datastore can type where it cannot type an IN list of
	// integer parameters.
	whereClauses = append(whereClauses, fmt.Sprintf("connection_id = ANY(%s)",
		IntArrayExpr(fmt.Sprintf("$%d", argNum))))
	args = append(args, IntListArg(connectionIDs))
	argNum++

	// For statementCopiesProbe, a filter on database_name is
	// applied to the reading latestStatementSource keeps, not to the rows
	// it chooses from (see latestStatementSource).
	var afterClauses []string
	statementCopies := probeName == statementCopiesProbe
	if filters.DatabaseName != "" && filters.DatabaseColumn != "" {
		clause := fmt.Sprintf("%s = $%d", QuoteIdentifier(filters.DatabaseColumn), argNum)
		if statementCopies && filters.DatabaseColumn == "database_name" {
			afterClauses = append(afterClauses, clause)
		} else {
			whereClauses = append(whereClauses, clause)
		}
		args = append(args, filters.DatabaseName)
		argNum++
	}

	if filters.SchemaName != "" {
		whereClauses = append(whereClauses, fmt.Sprintf("schemaname = $%d", argNum))
		args = append(args, filters.SchemaName)
		argNum++
	}

	if filters.TableName != "" {
		whereClauses = append(whereClauses, fmt.Sprintf("relname = $%d", argNum))
		args = append(args, filters.TableName)
		argNum++
	}

	if filters.IndexName != "" {
		whereClauses = append(whereClauses, fmt.Sprintf("indexrelname = $%d", argNum))
		args = append(args, filters.IndexName)
		argNum++
	}

	if filters.MountPoint != "" {
		whereClauses = append(whereClauses, fmt.Sprintf("mount_point = $%d", argNum))
		args = append(args, filters.MountPoint)
		argNum++
	}

	if filters.QueryID != nil {
		whereClauses = append(whereClauses, fmt.Sprintf("queryid = $%d", argNum))
		args = append(args, *filters.QueryID)
		argNum++
	}

	if filters.StatementDatabase != nil {
		clause, sdArgs := statementDatabaseClause(filters.StatementDatabase, argNum)
		if statementCopies {
			whereClauses = append(whereClauses, statementDatabasePrefilter(argNum))
			afterClauses = append(afterClauses, clause)
		} else {
			whereClauses = append(whereClauses, clause)
		}
		args = append(args, sdArgs...)
		argNum += len(sdArgs)
	}

	if filters.ExcludeSystemSchemas {
		whereClauses = append(whereClauses, SystemSchemaPredicate)
	}

	whereClause := strings.Join(whereClauses, " AND ")

	// connection_id is always part of the entity key so that two monitored
	// servers sharing a schema+table name never collapse into one DISTINCT ON
	// group. Any text/name dimension columns the probe exposes extend the key,
	// except for statementCopiesProbe, whose rows latestStatementSource has
	// already reduced to one per statement identity: its text columns include
	// database_name, which on rows from older collectors is the probing
	// database and would keep a stale reading for every database the
	// statement was ever read through.
	distinctParts := []string{"connection_id"}
	source := "metrics." + QuoteIdentifier(probeName) + "\n            WHERE " + whereClause
	if statementCopies {
		distinctParts = append(distinctParts, statementIdentityColumns...)
		source = latestStatementSource(whereClause, strings.Join(afterClauses, " AND "))
	} else {
		for _, col := range EntityKeyColumns(outputCols, colTypes) {
			distinctParts = append(distinctParts, QuoteIdentifier(col))
		}
	}
	distinctClause := strings.Join(distinctParts, ", ")

	// Reduce to each entity's newest sample first (DISTINCT ON ordered by
	// collected_at DESC), then rank those per-entity latest rows by orderCol.
	// connection_id and collected_at are carried through the inner select so
	// the DISTINCT ON, its collected_at tiebreak, and the default order_by
	// (collected_at) all resolve, while the outer select returns only the
	// caller's columns.
	query := fmt.Sprintf(`
        SELECT %s
        FROM (
            SELECT DISTINCT ON (%s) %s, connection_id, collected_at
            FROM %s
            ORDER BY %s, collected_at DESC
        ) latest
        ORDER BY %s %s, collected_at DESC
        LIMIT $%d
    `,
		selectClause,
		distinctClause,
		strings.Join(innerParts, ", "),
		source,
		distinctClause,
		QuoteIdentifier(orderCol),
		order,
		argNum,
	)
	args = append(args, limit)

	return query, args
}

// validateLatestRowParams validates and normalizes the caller-supplied
// parameters for a latest-rows query. It returns the normalized sort
// direction and the row limit clamped to [1, maxLatestRowLimit].
func validateLatestRowParams(
	probeName string,
	connectionIDs []int,
	order string,
	limit int,
) (string, int, error) {
	if !IsValidIdentifier(probeName) {
		return "", 0, fmt.Errorf("invalid probe name %q", probeName)
	}

	normalizedOrder, err := ValidateOrder(order)
	if err != nil {
		return "", 0, err
	}

	if len(connectionIDs) == 0 {
		return "", 0, fmt.Errorf("at least one connection ID is required")
	}

	if limit < 1 {
		limit = 1
	}
	if limit > maxLatestRowLimit {
		limit = maxLatestRowLimit
	}

	return normalizedOrder, limit, nil
}

// selectLatestOutputColumns filters bookkeeping columns out of a probe's
// full column set, leaving only the columns returned to callers.
func selectLatestOutputColumns(allCols []string) []string {
	var outputCols []string
	for _, col := range allCols {
		if latestRowInternalColumns[col] {
			continue
		}
		outputCols = append(outputCols, col)
	}
	return outputCols
}

// discoverLatestRowColumns verifies the probe table exists, discovers its
// output columns, resolves the order_by column against them, and resolves
// the database filter column. It mutates filters.DatabaseColumn in place
// when a database filter is requested but the column is not yet known.
func discoverLatestRowColumns(
	ctx context.Context,
	pool *pgxpool.Pool,
	probeName string,
	orderBy string,
	filters *MetricFilters,
) ([]string, map[string]string, string, error) {
	exists, err := ProbeExists(ctx, pool, probeName)
	if err != nil {
		return nil, nil, "", fmt.Errorf("failed to verify probe: %w", err)
	}
	if !exists {
		return nil, nil, "", fmt.Errorf("probe %q not found", probeName)
	}

	allCols, colTypes, err := GetProbeAllColumns(ctx, pool, probeName)
	if err != nil {
		return nil, nil, "", fmt.Errorf("failed to get probe columns: %w", err)
	}
	// Checked against every column, before the returnable ones are picked,
	// so the same probes accept the flag here as in QueryTimeSeries.
	if err := systemSchemaFilterError(probeName, allCols, *filters); err != nil {
		return nil, nil, "", err
	}

	// A column that must never be returned, such as one whose name marks
	// it as a secret, is neither returned nor a sort column.
	outputCols := ReturnableColumns(probeName, selectLatestOutputColumns(allCols))
	if len(outputCols) == 0 {
		return nil, nil, "", fmt.Errorf("no columns found in probe %q", probeName)
	}

	// order_by is validated against the full set of returned columns, not
	// just the numeric metrics, so callers can sort by dimension and
	// timestamp columns (e.g. last_vacuum) that appear in the response.
	orderCol, err := ResolveOrderByColumn(orderBy, outputCols)
	if err != nil {
		return nil, nil, "", err
	}
	if !SortableColumn(probeName, orderCol) {
		return nil, nil, "", errors.New(UnsortableColumnError(probeName, orderCol))
	}

	if filters.DatabaseName != "" && filters.DatabaseColumn == "" {
		dbCol, err := ResolveDatabaseColumn(ctx, pool, probeName)
		if err != nil {
			return nil, nil, "", fmt.Errorf("failed to resolve database column: %w", err)
		}
		filters.DatabaseColumn = dbCol
	}

	return outputCols, colTypes, orderCol, nil
}

// scanLatestRows reads every row from rows into flat maps keyed by the
// given output columns, normalizing each scanned value for JSON output.
// It always returns a non-nil slice so callers emit an empty JSON array
// rather than null when the query yields no rows.
func scanLatestRows(rows pgx.Rows, outputCols []string) ([]map[string]any, error) {
	result := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(outputCols))
		valuePtrs := make([]any, len(outputCols))
		for i := range values {
			valuePtrs[i] = &values[i]
		}

		if err := rows.Scan(valuePtrs...); err != nil {
			return nil, fmt.Errorf("failed to scan row: %w", err)
		}

		row := make(map[string]any, len(outputCols))
		for i, col := range outputCols {
			row[col] = normalizeLatestValue(values[i])
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating rows: %w", err)
	}

	return result, nil
}

// QueryLatestRows returns the newest row per monitored entity of a probe
// table as flat maps keyed by column name. Unlike QueryTimeSeries it
// produces raw row objects rather than bucketed series, so dashboards can
// read individual column values (including dimension and timestamp columns)
// directly. "Newest" always means the greatest collected_at: a filter that
// pins a single entity yields exactly that entity's latest sample, and
// order_by only ranks the per-entity latest rows, never selecting a stale
// historical peak.
func QueryLatestRows(
	ctx context.Context,
	pool *pgxpool.Pool,
	probeName string,
	connectionIDs []int,
	filters MetricFilters,
	orderBy string,
	order string,
	limit int,
) ([]map[string]any, error) {
	order, limit, err := validateLatestRowParams(probeName, connectionIDs, order, limit)
	if err != nil {
		return nil, err
	}

	outputCols, colTypes, orderCol, err := discoverLatestRowColumns(
		ctx, pool, probeName, orderBy, &filters)
	if err != nil {
		return nil, err
	}

	query, args := buildLatestRowsQuery(
		probeName, outputCols, colTypes, connectionIDs, filters, orderCol, order, limit)

	// This is not a SQL injection risk despite passing a non-literal query
	// string: the only identifiers interpolated into the text are probeName,
	// orderCol, the output column names, and the entity-key (DISTINCT ON)
	// columns, each of which is validated against a live-discovered allow-list
	// (ProbeExists / LookupProbeRelation, the known-probe allowlist,
	// ResolveOrderByColumn, and
	// GetProbeAllColumns) and then QuoteIdentifier-wrapped before it reaches the
	// query. Every runtime value (connection IDs, filter strings, and the
	// limit) is bound through $N placeholders in args and is never concatenated
	// into the SQL text.
	// nosemgrep: go_sql_rule-concat-sqli
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query latest rows: %w", err)
	}
	defer rows.Close()

	scanCols := slices.Clone(outputCols)
	for _, col := range RawStatementColumns(probeName, outputCols) {
		scanCols = append(scanCols, RawStatementAlias(col))
	}
	result, err := scanLatestRows(rows, scanCols)
	if err != nil {
		return nil, err
	}
	// RedactProbeRows also removes the stored statement text under the
	// RawStatementAlias columns, which must never be returned.
	RedactProbeRows(probeName, result)
	return result, nil
}

// sanitizeFloat returns nil for non-finite floats. Go's encoding/json
// cannot marshal NaN or +/-Inf and errors out on the whole payload, so
// such values are dropped to null to keep the response well-formed.
func sanitizeFloat(f float64) any {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return f
}

// normalizeLatestValue converts a scanned database value into a
// JSON-friendly representation, applying non-finite float protection.
func normalizeLatestValue(v any) any {
	switch val := v.(type) {
	case nil:
		return nil
	case float64:
		return sanitizeFloat(val)
	case float32:
		return sanitizeFloat(float64(val))
	case time.Time:
		return val.Format(time.RFC3339)
	case []byte:
		return string(val)
	case pgtype.Numeric:
		f, ok := toFloat64(val)
		if !ok {
			return nil
		}
		return sanitizeFloat(f)
	case pgtype.Interval:
		f, ok := toFloat64(val)
		if !ok {
			return nil
		}
		return sanitizeFloat(f)
	default:
		return val
	}
}

// finiteFloat reports a float only when it is finite. NaN and +/-Inf are
// rejected because encoding/json cannot marshal them; a non-finite value
// would otherwise break the entire JSON response for every series in the
// request. A rejected value is treated as a gap and handled by LOCF.
func finiteFloat(f float64) (float64, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// allFinite reports whether every value is finite, so that a row holding
// NaN or +/-Inf can be left out of a JSON response as a whole.
func allFinite(vals ...float64) bool {
	for _, v := range vals {
		if _, ok := finiteFloat(v); !ok {
			return false
		}
	}
	return true
}

// ToFloat64 converts a scanned database value to float64 as the series
// readers do (an interval as seconds). It returns false when the value
// cannot be converted or is not finite.
func ToFloat64(v any) (float64, bool) {
	return toFloat64(v)
}

// toFloat64 converts a scanned database value to float64. It returns
// false when the value cannot be converted or is not finite.
func toFloat64(v any) (float64, bool) {
	if v == nil {
		return 0, false
	}

	// Dereference pointer
	if ptr, ok := v.(*any); ok {
		if ptr == nil || *ptr == nil {
			return 0, false
		}
		return toFloat64(*ptr)
	}

	switch val := v.(type) {
	case float64:
		return finiteFloat(val)
	case float32:
		return finiteFloat(float64(val))
	case int64:
		return float64(val), true
	case int32:
		return float64(val), true
	case int:
		return float64(val), true
	case int16:
		return float64(val), true
	case int8:
		return float64(val), true
	case uint64:
		return float64(val), true
	case uint32:
		return float64(val), true
	case uint16:
		return float64(val), true
	case uint8:
		return float64(val), true
	case pgtype.Numeric:
		f, err := val.Float64Value()
		if err != nil {
			return 0, false
		}
		if !f.Valid {
			return 0, false
		}
		return finiteFloat(f.Float64)
	case *pgtype.Numeric:
		if val == nil {
			return 0, false
		}
		f, err := val.Float64Value()
		if err != nil {
			return 0, false
		}
		if !f.Valid {
			return 0, false
		}
		return finiteFloat(f.Float64)
	case pgtype.Interval:
		if !val.Valid {
			// NULL interval means no lag reported; treat as zero
			return 0, true
		}
		return intervalToSeconds(val), true
	case *pgtype.Interval:
		if val == nil {
			return 0, true
		}
		if !val.Valid {
			// NULL interval means no lag reported; treat as zero
			return 0, true
		}
		return intervalToSeconds(*val), true
	default:
		return 0, false
	}
}

// intervalToSeconds converts a pgtype.Interval to total seconds. It
// follows PostgreSQL's interval-to-scalar convention where one day is
// 86400 seconds and one month is 30 days; the Days and Months components
// are included so intervals larger than a day are not silently truncated.
func intervalToSeconds(iv pgtype.Interval) float64 {
	const (
		secondsPerDay   = 86_400.0
		secondsPerMonth = 30.0 * secondsPerDay
	)
	return float64(iv.Microseconds)/1_000_000.0 +
		float64(iv.Days)*secondsPerDay +
		float64(iv.Months)*secondsPerMonth
}
