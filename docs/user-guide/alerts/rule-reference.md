# Alert Reference

This document lists all built-in alert rules included with the alerter. Each
rule monitors a specific PostgreSQL metric and triggers an alert when the
metric exceeds the threshold.

## Connection Rules

### High Connection Utilization

This rule alerts when database connection usage
approaches the maximum limit.

| Property | Value |
|----------|-------|
| Metric | `connection_utilization_percent` |
| Operator | `>` |
| Default Threshold | 80 |
| Default Severity | warning |

A high connection utilization indicates the database may
run out of available connections. Consider increasing
`max_connections` or implementing connection pooling.

The rule divides the most recent client session count by the `max_connections`
value in force when that count was collected, which is the newest settings
snapshot at or before it. When the count predates every settings snapshot, as
just after a connection is added, the rule uses the earliest snapshot instead.
The settings probe stores a snapshot only when the configuration changes, so
that snapshot may be days or weeks old on a stable server.

### High Max Connections

This rule alerts when the `max_connections` setting
exceeds a threshold.

| Property | Value |
|----------|-------|
| Metric | `pg_settings.max_connections` |
| Operator | `>` |
| Default Threshold | 500 |
| Default Severity | warning |

A very high `max_connections` setting can degrade
performance. Consider using a connection pooler such as
PgBouncer instead of increasing the connection limit.

The rule reads the newest stored `pg_settings` snapshot,
which the collector writes only when the configuration
changes.

### Blocked Sessions

This rule alerts when sessions are waiting for locks that other sessions hold.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_activity.blocked_count` |
| Operator | `>` |
| Default Threshold | 5 |
| Default Severity | warning |

Blocked sessions indicate lock contention. Investigate
the blocking queries and consider optimizing the
workload.

### Long-Running Idle Transactions

This rule alerts when a transaction has been idle in
transaction state too long.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_activity.idle_in_transaction_seconds` |
| Operator | `>` |
| Default Threshold | 300 |
| Default Severity | warning |

Idle in transaction connections hold locks and prevent
vacuum from reclaiming space. Configure
`idle_in_transaction_session_timeout` to automatically
terminate these connections.

### Long Lock Wait Time

This rule alerts when a session has been waiting for a
lock too long.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_activity.max_lock_wait_seconds` |
| Operator | `>` |
| Default Threshold | 60 |
| Default Severity | warning |

Long lock waits can indicate deadlock-prone workloads
or inefficient query patterns.

## Query Performance Rules

### Long-Running Query

This rule alerts when a query has been executing for
longer than the threshold.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_activity.max_query_duration_seconds` |
| Operator | `>` |
| Default Threshold | 300 |
| Default Severity | warning |

Long-running queries may indicate missing indexes,
inefficient query plans, or inappropriate workloads.

### Long-Running Transaction

This rule alerts when a transaction has been active for
longer than the threshold.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_activity.max_xact_duration_seconds` |
| Operator | `>` |
| Default Threshold | 600 |
| Default Severity | warning |

Long transactions can cause bloat and prevent vacuum
from running effectively.

### Slow Query Count

This rule alerts when the number of slow queries exceeds
a threshold. The rule requires the `pg_stat_statements`
extension.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_statements.slow_query_count` |
| Operator | `>` |
| Default Threshold | 10 |
| Default Severity | warning |
| Required Extension | `pg_stat_statements` |

A high slow query count indicates performance problems that need investigation.

The alerter counts the queries whose mean execution time over the most recent
probe interval exceeded 1000 ms. The alerter derives that mean from the change
in total execution time divided by the change in call count between the two
most recent samples, so a query counts only while it is actually running
slowly. A query that ran slowly once no longer keeps the count elevated after
the query stops running.

The count covers the whole server, so the rule raises at
most one alert per server. Each statement is counted once,
whichever database it ran in, including databases where
the extension is not installed.

## Replication Rules

### Replication Lag in Seconds (Custom Rule)

The alerter does not seed a built-in rule for replication lag measured in time;
the High Replication Lag (Bytes) rule covers replication lag by default. To
alert on time-based lag, create a custom rule on the
`pg_stat_replication.replay_lag_seconds` metric, for example with the `>`
operator and a threshold of 30 seconds.

The metric reports, for each primary, the largest
`replay_lag` across its standbys in the most recent
replication sample. PostgreSQL measures `replay_lag` as
the time between the primary flushing recent WAL and
learning that a standby has replayed it, so the value
approximates how long recent transactions take to become
visible on the standby.

Replication lag can indicate network issues, replica resource constraints, or
write-heavy workloads.

PostgreSQL resets `replay_lag` to NULL a short while
after an idle standby has fully caught up. The metric
reports no value in that case, and an alert on the
metric then clears. When the last standby disconnects,
the metric keeps reporting the lag from the last sample
that included a standby for up to five minutes, and then
reports no value.

### High Replication Lag (Bytes)

This rule alerts when replication is behind by more than
the specified byte count.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_replication.lag_bytes` |
| Operator | `>` |
| Default Threshold | 104857600 (100 MB) |
| Default Severity | warning |

This metric provides a more accurate view of replication
lag when write activity is bursty.

### Inactive Replication Slot

This rule alerts when a replication slot becomes
inactive.

| Property | Value |
|----------|-------|
| Metric | `pg_replication_slots.inactive` |
| Operator | `>=` |
| Default Threshold | 1 |
| Default Severity | critical |

Inactive replication slots prevent WAL cleanup and can
cause disk exhaustion. Drop unused slots or reconnect
the subscriber.

The alerter reads the most recent sample for each slot
recorded in the last 15 minutes, so a single late
collection does not clear the alert.

### Replication Slot WAL Retention Warning

This rule alerts when a replication slot's retained WAL
reaches the warning threshold.

| Property | Value |
|----------|-------|
| Rule Name | `replication_slot_retention_warn` |
| Metric | `pg_replication_slots.max_retained_bytes` |
| Operator | `>=` |
| Default Threshold | 1073741824 (1 GiB) |
| Default Severity | warning |

Large WAL retention by a replication slot can lead to disk
exhaustion. Investigate the subscriber connection or
consider dropping unused slots.

The rule evaluates the maximum retained WAL across all
slots on a server, so the alert fires when any single
slot's retained WAL reaches the threshold. The alerter
reads only samples collected in the last 15 minutes, so the
rule does not fire on stale data after a collector stops.

### Critical Replication Slot WAL Retention

This rule alerts when a replication slot retains enough WAL
to threaten the server.

| Property | Value |
|----------|-------|
| Rule Name | `replication_slot_retention_high` |
| Metric | `pg_replication_slots.max_retained_bytes` |
| Operator | `>=` |
| Default Threshold | 10737418240 (10 GiB) |
| Default Severity | critical |

This rule reads the same metric and the same 15-minute
window as the warning rule, and differs only in threshold
and severity. Retention at this level usually means a
subscriber has been disconnected for some time; reconnect
the subscriber or drop the slot before the WAL volume fills
the file system.

### Standby Disconnected

This rule alerts when a standby has no active WAL
receiver process.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_replication.standby_disconnected` |
| Operator | `==` |
| Default Threshold | 1 |
| Default Severity | critical |

A disconnected standby is in recovery mode but not receiving WAL from the
primary, and falls further behind while the condition lasts. PostgreSQL retries
WAL retrieval automatically, so replication can resume on its own after a
transient connection failure. If the standby does not reconnect, check the
PostgreSQL log on the standby for connection errors and verify that the primary
server is accessible.

### Subscription Worker Down

This rule alerts when a subscription's apply worker is
not running.

| Property | Value |
|----------|-------|
| Metric | `pg_node_role.subscription_worker_down` |
| Operator | `==` |
| Default Threshold | 1 |
| Default Severity | critical |

A subscription worker that is not running means logical
replication has stopped for that subscription. This
alert covers both native PostgreSQL logical replication
and Spock subscriptions. Check the PostgreSQL log on the
subscriber for errors and verify that the publisher is
accessible. Use `ALTER SUBSCRIPTION ... ENABLE` to
restart a disabled subscription.

## Storage Rules

### High Disk Usage

This rule alerts when disk usage exceeds the threshold.

| Property | Value |
|----------|-------|
| Metric | `pg_sys_disk_info.used_percent` |
| Operator | `>` |
| Default Threshold | 85 |
| Default Severity | warning |

High disk usage can lead to database failures. Add
storage capacity or clean up unnecessary data.

### Critical Disk Usage

This rule alerts when disk usage is critically high.

| Property | Value |
|----------|-------|
| Metric | `pg_sys_disk_info.used_percent` |
| Operator | `>` |
| Default Threshold | 95 |
| Default Severity | critical |

Critical disk usage requires immediate action to
prevent database outages.

### High Dead Tuple Percentage

This rule alerts when tables have accumulated too many
dead tuples.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_all_tables.dead_tuple_percent` |
| Operator | `>` |
| Default Threshold | 50 |
| Default Severity | warning |

Dead tuples indicate vacuum is not keeping up with
updates. Check vacuum settings and consider running
manual vacuum.

The alerter evaluates only tables with at least 10,000 dead tuples and at least
1,000 tuples in total, judged on each table's most recent sample. A high
percentage on a smaller table costs little, and autovacuum normally reaches the
table on its next pass. The default threshold of 50 percent sits well above
autovacuum's own default trigger of 20 percent, so the rule fires when vacuum
has fallen behind rather than when it is about to run.

When autovacuum cleans the table, the table drops below
the 10,000 dead tuple floor and the alert clears.

### High Table Bloat (Retired)

This rule is retired and disabled by default. The
alerter no longer collects the `table_bloat_ratio`
metric, so enabling the rule produces no alerts.

| Property | Value |
|----------|-------|
| Metric | `table_bloat_ratio` |
| Operator | `>` |
| Default Threshold | 50 |
| Default Severity | warning |

The rule duplicated the High Dead Tuple Percentage rule with a different
denominator, so the two rules fired on the same tables at different thresholds.
The rule definition remains in the datastore so that historical alerts stay
attributable; the upgrade clears any alerts that were active at upgrade time.
Use the High Dead Tuple Percentage rule to monitor table maintenance.

### Stale Autovacuum

This rule alerts when autovacuum has not processed a table recently.

| Property | Value |
|----------|-------|
| Metric | `table_last_autovacuum_hours` |
| Operator | `>` |
| Default Threshold | 1 |
| Default Severity | warning |

The value is the number of hours since autovacuum last
processed a table that is past its autovacuum trigger,
which is `autovacuum_vacuum_threshold` plus
`autovacuum_vacuum_scale_factor` times the live tuple
count, using the server's current settings.

A table counts only when it has been past its trigger in every sample collected
over at least the last 30 minutes. The alerter reads an hour of table
statistics, requires the most recent sample at or before the 30 minute mark to
be past the trigger, and requires every later sample to be past it as well. A
table that crosses its trigger shortly before autovacuum's next pass therefore
does not raise an alert; a table that stays past its trigger for half an hour
without being vacuumed suggests autovacuum is blocked or cannot keep up.

The alert clears when autovacuum processes the table.

### High Transaction ID Age

This rule alerts when transaction IDs are approaching
wraparound.

| Property | Value |
|----------|-------|
| Metric | `age_percent` |
| Operator | `>` |
| Default Threshold | 75 |
| Default Severity | critical |

The value is the transaction ID age of the oldest database on the server,
expressed as a percentage of the 2147483647 wraparound limit. The value comes
from `age(datfrozenxid)` in `pg_database`, which the collector samples every
300 seconds.

Template databases count toward this metric, because the oldest transaction ID
age in the cluster determines wraparound, regardless of which database holds
it. This matters in practice: `template0` does not allow connections, so
autovacuum reaches it only on the anti-wraparound path, which makes it the
database most likely to age while every user database stays fresh.

Transaction ID wraparound prevention requires aggressive
vacuuming. Monitor this metric carefully on busy
databases.

## Database Performance Rules

### Low Cache Hit Ratio

This rule alerts when the buffer cache hit ratio falls
below the threshold.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_database.cache_hit_ratio` |
| Operator | `<` |
| Default Threshold | 50 |
| Default Severity | info |

A low cache hit ratio indicates the database needs more
memory for `shared_buffers`; the working set may also be
too large. The alerter calculates the ratio from the
change in block reads between collection intervals. This
delta-based approach reflects recent performance rather
than cumulative counters.

An interval counts only when the database accessed at least 10,000 blocks and
read at least 100 blocks per second from outside shared buffers. At the default
8 KiB block size, 100 blocks per second is about 800 KiB per second. The
operating system's page cache serves some of those reads, so even in the worst
case the load is about 100 I/O operations per second. Below that rate a poor
ratio has no material cost, so idle and lightly used databases do not raise
alerts.

Both the threshold evaluator and the alert cleaner read
the most recent interval that passes both checks, so the
two always compare the same value. When no interval in
the last 15 minutes passes them, the alert clears.

### Deadlocks Detected

This rule alerts when deadlocks have occurred in the
last hour.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_database.deadlocks_delta` |
| Operator | `>` |
| Default Threshold | 0 |
| Default Severity | warning |
| Unit | deadlocks/hour |

The value counts the deadlocks recorded for each database
in the last hour, so the result does not depend on how
often the collector samples `pg_stat_database`. A reset
of the database statistics contributes no deadlocks. The
hourly window does not change when this rule fires: with
a threshold of 0, any deadlock at all raised an alert
under the previous comparison too.

Deadlocks indicate lock ordering problems in the
application. Review the application logic to prevent
deadlocks.

### High Temporary File Usage

This rule alerts when the number of temporary files
created in the last hour exceeds the threshold.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_database.temp_files_delta` |
| Operator | `>` |
| Default Threshold | 100 |
| Default Severity | warning |
| Unit | files/hour |

The value counts the temporary files created for each
database in the last hour, so the result does not depend
on how often the collector samples `pg_stat_database`. A
reset of the database statistics contributes no files.

The hourly window makes this rule considerably more
sensitive than it was. The rule previously compared the
threshold against the change between two consecutive
samples, and at the default sampling interval of 300
seconds twelve samples fall inside an hour. A database
that steadily creates 300 temporary files an hour
reported about 25 under the old comparison and reports
300 now, so the rule fires on databases where it did not
fire before. To keep the previous sensitivity, multiply
the threshold by 3600 divided by the sampling interval
in seconds; at the default interval, that gives a
threshold of 1200.

PostgreSQL creates temporary files when `work_mem` is insufficient for sort and
hash operations. Consider increasing `work_mem`.

## System Resource Rules

### High CPU Usage

This rule alerts when CPU usage exceeds the threshold.

| Property | Value |
|----------|-------|
| Metric | `pg_sys_cpu_usage_info.processor_time_percent` |
| Operator | `>` |
| Default Threshold | 80 |
| Default Severity | warning |

High CPU usage may indicate inefficient queries, missing
indexes, or insufficient hardware capacity.

The value is the busy percentage of the host CPU. The
`system_stats` extension reports different columns on
different platforms, so the rule uses
`processor_time_percent` on Windows and derives the busy
percentage from the idle and per-mode percentages on
Linux.

### High Memory Usage

This rule alerts when memory usage exceeds the threshold.

| Property | Value |
|----------|-------|
| Metric | `pg_sys_memory_info.used_percent` |
| Operator | `>` |
| Default Threshold | 85 |
| Default Severity | warning |

High memory usage can lead to swap usage and performance
degradation. Review memory allocation settings.

The value is the percentage of host memory that is not
available for new work: total memory less the collector's
estimate of available memory (free memory plus page cache).
Reclaimable page cache therefore does not count as used, so
a host with a warm cache does not trigger the rule. Where
the collector has no available-memory estimate, such as for
samples taken before the estimate existed, the rule falls
back to the used memory that the `system_stats` extension
reports, which on Linux includes page cache. The value
is clamped to the range from 0 to 100.

The estimate has the following limits:

- On Windows, the free memory that `system_stats` reports
  already includes the memory Windows can reclaim, so the
  rule takes free memory alone as available, including
  for samples collected before this behaviour existed.
- On Linux the page cache includes shared memory, which
  the kernel cannot reclaim. For PostgreSQL 15 and later,
  the collector takes the monitored instance's shared
  memory size out of the estimate, unless that memory
  lives in huge pages; with `huge_pages = try` on
  PostgreSQL 15 or 16, the collector assumes that the
  server fell back to ordinary pages. Shared memory used
  by other PostgreSQL instances on the same host still
  counts as available, and samples collected before this
  adjustment existed, or from PostgreSQL 14 and older,
  count all of PostgreSQL's shared memory as available.
  The collector subtracts the whole shared memory size,
  including any part that PostgreSQL has not yet touched
  and that is therefore not in the page cache, so the
  value can read high on a recently started or lightly
  used instance.
- The estimate counts all other page cache as available,
  so the value can understate pressure on a host with a
  large share of dirty pages.
- The estimate leaves out reclaimable kernel slab memory,
  so the value can overstate pressure on a host with a
  large slab.

### High System Load

This rule alerts when the 15-minute load average exceeds
the threshold.

| Property | Value |
|----------|-------|
| Metric | `pg_sys_load_avg_info.load_avg_fifteen_minutes` |
| Operator | `>` |
| Default Threshold | 4 |
| Default Severity | warning |

High system load indicates that the current workload has overloaded the server.
Investigate the source of the load and consider scaling resources.

## Archive Rules

### Archive Failures

This rule alerts when WAL archiving fails.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_archiver.failed_count_delta` |
| Operator | `>` |
| Default Threshold | 0 |
| Default Severity | critical |

The value counts the archive failures recorded in the
last hour, read from the archiver columns of
`metrics.pg_stat_wal`. A reset of the archiver statistics
contributes no failures.

Archive failures can prevent point-in-time recovery.
Check the archive command and destination storage.

## Checkpoint Rules

### Frequent Requested Checkpoints

This rule alerts when PostgreSQL requests too many checkpoints.

| Property | Value |
|----------|-------|
| Metric | `pg_stat_checkpointer.checkpoints_req_delta` |
| Operator | `>` |
| Default Threshold | 12 |
| Default Severity | warning |

The value counts the requested checkpoints recorded in the last hour, so the
default threshold corresponds to an average of one requested checkpoint every
five minutes. The value does not count timed checkpoints.

The rule evaluates only servers that are not in recovery. A standby's requested
restartpoints follow the write volume of its primary, so the alert belongs on
the primary. The alerter uses the most recent recovery state the collector
recorded in the last hour; a server with no recorded state is evaluated. This
applies to every supported PostgreSQL version, because the collector reads
`pg_stat_bgwriter` on PostgreSQL 16 and earlier and `pg_stat_checkpointer` on
PostgreSQL 17 and later, and stores both in the same metric. When a primary
becomes a standby, any open alert for it clears.

Frequent requested checkpoints indicate
`checkpoint_segments` or `max_wal_size` may be too low
for the workload.

## Availability Rules

Availability rules report on the health of metric
collection itself rather than on the state of a monitored
server.

### Stale Metrics

This rule alerts when a probe has stopped collecting
metrics and the dashboards are showing outdated data.

| Property | Value |
|----------|-------|
| Rule Name | `metric_staleness` |
| Metric | `probe_staleness_ratio` |
| Operator | `>` |
| Default Threshold | 3 |
| Default Severity | warning |

The staleness ratio is the time since the probe last
collected, divided by the collection interval configured
for that probe. A ratio of 3 therefore means the probe is
three collection intervals late, which on a probe that runs
every 60 seconds is three minutes without data. Because the
ratio is relative to the interval, the same threshold suits
a probe that runs every minute and one that runs every ten
minutes.

The rule is scoped to a probe rather than to a metric, and
the alerter raises one alert for each stale probe on each
monitored connection. The alerter evaluates the rule
directly from the recorded probe collection times, so the
rule needs no entry in the metric registry and no
PostgreSQL extension.

The alert clears when the probe collects again and the ratio falls back to the
threshold or below, and it also clears when an operator disables the probe or
stops monitoring the connection, because both are deliberate changes rather
than faults. A probe that has become unavailable is the exception: the alert
stays active, and its description changes to report that collection has stopped
and why, until the probe collects again. The alerter never raises this alert
for a probe that is already unavailable, since an unavailable probe is the
normal steady state on a server that lacks the extension the probe reads.

### Probe Unavailable

This rule alerts when a probe that had been collecting stops being available.

| Property | Value |
|----------|-------|
| Rule Name | `probe_unavailable` |
| Metric | `probe_available` |
| Operator | `<` |
| Default Threshold | 1 |
| Default Severity | warning |

The rule reports the transition from collecting to unavailable. The collector
records a probe as unavailable on the first probe run after the extension the
probe reads, the privilege the probe needs, or the connection itself goes away.
The metric is the availability flag; the alerter reports 0 while the probe is
unavailable and 1 while the probe collects, so the default condition of less
than 1 holds for as long as collection stays stopped. The rule requires no
extension and is enabled by default.

The rule fires only for a probe that has collected at least once. A probe whose
extension was never installed has never collected, so the rule never fires for
that probe and no permanent alert is pinned to it. A probe whose extension is
installed but has nothing to report, such as a Spock probe on a cluster with no
recent apply exceptions or conflict resolutions, remains available, so the rule
does not fire for a quiet cluster.

The alerter clears the alert when the probe collects again. The alerter also
clears the alert when an operator retires the probe by disabling the probe, by
no longer monitoring the connection, or by removing the availability row,
because each of those actions is a deliberate change rather than a fault. A
held Stale Metrics alert and a Probe Unavailable alert can be active on the
same probe at the same time; the first records that the data went stale, the
second records why, and each alert clears on its own terms.

## Customizing Rules

Administrators can customize all built-in rules through per-connection
overrides, which they configure through the admin panel. See the
[Monitoring Alerts](index.md) documentation for details on the alert lifecycle
and management.
