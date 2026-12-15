# Scheduler Implementation

This document explains the implementation details
of the probe scheduler.

## Overview

The `ProbeScheduler` is responsible for the following
tasks:

- The scheduler loads probe configurations from the
  database.
- The scheduler manages probe execution timers.
- The scheduler coordinates parallel probe execution.
- The scheduler handles timeouts and errors.
- The scheduler performs graceful shutdown.

## Scheduler Structure

The following code shows the `ProbeScheduler` struct:

```go
type ProbeScheduler struct {
    datastore    *database.Datastore
    poolManager  *database.MonitoredConnectionPoolManager
    serverSecret string
    config       Config
    probes       map[string]probes.MetricsProbe
    shutdownChan chan struct{}
    ctx          context.Context
    cancel       context.CancelFunc
    wg           sync.WaitGroup
}
```

## Initialization

The scheduler starts by loading configurations
and launching goroutines.

### Start Sequence

The following code shows the start sequence:

```go
func (ps *ProbeScheduler) Start(
    ctx context.Context) error {
    // 1. Load probe configurations from database
    conn, err := ps.datastore.GetConnection()
    if err != nil {
        return err
    }

    configs, err := probes.LoadProbeConfigs(
        ctx, conn)
    ps.datastore.ReturnConnection(conn)
    if err != nil {
        return err
    }

    // 2. Initialize probe instances
    for _, config := range configs {
        probe := ps.createProbe(&config)
        if probe != nil {
            ps.probes[config.Name] = probe
        }
    }

    // 3. Start scheduling goroutines
    for _, probe := range ps.probes {
        ps.wg.Add(1)
        go ps.scheduleProbe(probe)
    }

    return nil
}
```

## Probe Scheduling

Each probe runs in its own goroutine with an
independent timer. The scheduler first asks
`calculateInitialDelay` how long remains of the
probe's interval since the last recorded collection.
A positive delay means the probe ran recently, so
the goroutine waits out the remainder. A delay that
is zero or negative means the probe is past due, has
never run, or its last collection time could not be
determined, and the goroutine instead waits out a
random startup jitter so that a restart does not
fire every probe at once. The jitter is drawn with
`crypto/rand` from zero up to the smaller of the
probe's interval and `scheduler.startup_jitter_seconds`,
falling back to half that window if the draw fails.
The following code shows the scheduling loop:

```go
func (ps *ProbeScheduler) scheduleProbe(
    probe probes.MetricsProbe) {
    defer ps.wg.Done()

    config := probe.GetConfig()
    interval := time.Duration(
        config.CollectionIntervalSeconds,
    ) * time.Second
    ticker := time.NewTicker(interval)
    defer ticker.Stop()

    // A probe collected recently waits out the
    // remainder of its interval; one that is past
    // due, has never run, or whose last collection
    // time could not be determined instead waits
    // out a random startup jitter
    delay := ps.calculateInitialDelay(probe, config)
    if delay <= 0 {
        delay = ps.initialStartupJitter(interval)
    }
    if delay > 0 {
        select {
        case <-ps.shutdownChan:
            return
        case <-ps.ctx.Done():
            return
        case <-time.After(delay):
        }
    }
    ps.executeProbe(ps.ctx, probe)

    // Realign the ticker, which was created before
    // the wait and may hold a buffered tick
    restartTicker(ticker, interval)

    // Then execute on timer
    for {
        select {
        case <-ps.shutdownChan:
            return
        case <-ps.ctx.Done():
            return
        case <-ticker.C:
            ps.executeProbe(ps.ctx, probe)
        }
    }
}
```

The example omits the configuration reload, which runs every 5 minutes. The
reload replaces a probe whose interval changed with a new instance and removes
a probe that is now disabled; each scheduling goroutine calls `isCurrentProbe`
after its initial wait and on every tick, and exits without running when its
probe instance is no longer the one registered for the connection.

## Probe Execution

The scheduler executes each probe against all
monitored connections in parallel.

### Execution Overview

The following code shows how the scheduler executes
a probe:

```go
func (ps *ProbeScheduler) executeProbe(
    ctx context.Context,
    probe probes.MetricsProbe) {
    // 1. Get all monitored connections
    connections, err :=
        ps.datastore.GetMonitoredConnections()
    if err != nil {
        log.Printf(
            "Error getting connections: %v", err)
        return
    }

    // 2. Execute probe for each connection
    var wg sync.WaitGroup
    for _, conn := range connections {
        wg.Add(1)
        go func(c database.MonitoredConnection) {
            defer wg.Done()
            ps.executeProbeForConnection(
                ctx, probe, c)
        }(conn)
    }

    // 3. Wait for all to complete
    wg.Wait()
}
```

### Per-Connection Execution

The following code shows how the scheduler executes
a probe for a single connection:

```go
func (ps *ProbeScheduler) executeProbeForConnection(
    ctx context.Context,
    probe probes.MetricsProbe,
    conn database.MonitoredConnection) {

    timeout := time.Duration(
        ps.config.GetMonitoredPoolMaxWaitSeconds(),
    ) * time.Second
    execCtx, cancel := context.WithTimeout(
        ctx, timeout)
    defer cancel()

    timestamp := time.Now()
    var allMetrics []map[string]interface{}

    if probe.IsDatabaseScoped() {
        allMetrics =
            ps.executeProbeForAllDatabases(
                execCtx, probe, conn)
    } else {
        allMetrics =
            ps.executeProbeForServerWide(
                execCtx, probe, conn)
    }

    if execCtx.Err() == context.DeadlineExceeded {
        log.Printf("Probe %s timed out for %s",
            probe.GetName(), conn.Name)
        return
    }

    if len(allMetrics) > 0 {
        ps.storeMetrics(ctx, probe, conn.ID,
            timestamp, allMetrics)
    }
}
```

## Server-Scoped Execution

Server-scoped probes execute once per monitored
connection. The following code shows the execution
flow for server-wide probes:

```go
func (ps *ProbeScheduler) executeProbeForServerWide(
    ctx context.Context,
    probe probes.MetricsProbe,
    conn database.MonitoredConnection,
) []map[string]interface{} {

    monitoredConn, err :=
        ps.poolManager.GetConnection(
            ctx, conn, ps.serverSecret)
    if err != nil {
        log.Printf(
            "Error getting connection: %v", err)
        return nil
    }
    defer ps.poolManager.ReturnConnection(
        conn.ID, monitoredConn)

    metrics, err := probe.Execute(
        ctx, monitoredConn)
    if err != nil {
        log.Printf(
            "Error executing probe: %v", err)
        return nil
    }

    return metrics
}
```

## Database-Scoped Execution

Database-scoped probes execute once for each database
on a monitored server. The scheduler queries
`pg_database` for the database list and then executes
the probe against each database.

The following code shows the execution flow for
database-scoped probes:

```go
func (ps *ProbeScheduler)
    executeProbeForAllDatabases(
    ctx context.Context,
    probe probes.MetricsProbe,
    conn database.MonitoredConnection,
) []map[string]interface{} {

    var allMetrics []map[string]interface{}

    defaultConn, err :=
        ps.poolManager.GetConnection(
            ctx, conn, ps.serverSecret)
    if err != nil {
        return allMetrics
    }

    databases, err := ps.getDatabaseList(
        ctx, defaultConn)
    if err != nil {
        ps.poolManager.ReturnConnection(
            conn.ID, defaultConn)
        return allMetrics
    }

    // Execute on first database
    if len(databases) > 0 {
        metrics, err := probe.Execute(
            ctx, defaultConn)
        if err == nil {
            for i := range metrics {
                metrics[i]["_database_name"] =
                    databases[0]
            }
            allMetrics = append(
                allMetrics, metrics...)
        }
    }
    ps.poolManager.ReturnConnection(
        conn.ID, defaultConn)

    // Execute on remaining databases
    for i := 1; i < len(databases); i++ {
        dbName := databases[i]
        dbConn, err :=
            ps.poolManager.GetConnectionForDatabase(
                ctx, conn, dbName,
                ps.serverSecret)
        if err != nil {
            continue
        }

        metrics, err := probe.Execute(
            ctx, dbConn)
        ps.poolManager.ReturnConnection(
            conn.ID, dbConn)

        if err == nil {
            for j := range metrics {
                metrics[j]["_database_name"] =
                    dbName
            }
            allMetrics = append(
                allMetrics, metrics...)
        }
    }

    return allMetrics
}
```

## Metrics Storage

The following code shows how the scheduler stores
collected metrics:

```go
func (ps *ProbeScheduler) storeMetrics(
    ctx context.Context,
    probe probes.MetricsProbe,
    connectionID int,
    timestamp time.Time,
    metrics []map[string]interface{}) {

    timeout := time.Duration(
        ps.config.GetDatastorePoolMaxWaitSeconds(),
    ) * time.Second
    storeCtx, cancel := context.WithTimeout(
        ctx, timeout)
    defer cancel()

    datastoreConn, err :=
        ps.datastore.GetConnectionWithContext(
            storeCtx)
    if err != nil {
        log.Printf(
            "Error getting datastore conn: %v",
            err)
        return
    }
    defer ps.datastore.ReturnConnection(
        datastoreConn)

    err = probe.Store(storeCtx, datastoreConn,
        connectionID, timestamp, metrics)
    if err != nil {
        log.Printf(
            "Error storing metrics: %v", err)
    }
}
```

## Shutdown Sequence

The following code shows the shutdown sequence:

```go
func (ps *ProbeScheduler) Stop() {
    // 1. Cancel context
    ps.cancel()

    // 2. Signal all goroutines to stop
    close(ps.shutdownChan)

    // 3. Wait for all probe goroutines
    ps.wg.Wait()

    log.Println("Probe scheduler stopped")
}
```

## Concurrency Control

The scheduler manages concurrency at several levels.

### Per-Probe Goroutines

Each probe has one goroutine managing its schedule,
giving a total of 34 goroutines for the standard
probe set.

### Per-Connection Goroutines

When a probe executes, the scheduler spawns one
goroutine per connection. These goroutines are
short-lived and last only for the duration of probe
execution. With 10 monitored servers, the system
can produce up to 340 concurrent goroutines during
probe execution, although only
`scheduler.max_concurrent_probes` of those goroutines
execute a probe at a time, and no more than
`scheduler.max_concurrent_probes_per_connection` of
them for any one connection; the rest wait for a slot.

### Global Probe Concurrency Limit

Every probe execution holds a slot in a counting
semaphore shared by the whole scheduler, sized from
`scheduler.max_concurrent_probes` and defaulting to
8 slots. The limit bounds peak memory and connection
demand so that neither scales with the number of
monitored connections. A goroutine waiting for a
slot abandons the wait when the scheduler shuts
down, so a backlog of queued probes cannot delay
`Stop`.

Each monitored connection also holds a permit from
its own counting semaphore, sized from
`scheduler.max_concurrent_probes_per_connection` and
defaulting to 2 permits, which caps how many of the
global slots that connection may hold at once. The
ceiling matters because a probe holds its slot until
the execution finishes or reaches
`pool.monitored_max_wait_seconds`: a server that
accepts connections but answers slowly demands the
sum of `monitored_max_wait_seconds / interval` over
its enabled probes, roughly 17.7 slots of the default
8 for the seeded probe set, and would otherwise queue
the probes of healthy connections behind its own. The
scheduler clamps a configured ceiling greater than
`scheduler.max_concurrent_probes` to that cap, since
a higher ceiling can never bind, and it takes the
per-connection permit before the global slot, so that
no goroutine waits for a permit whilst holding a
slot.

### Connection Pool Limits

The datastore uses a global limit of 25 connections by default. Monitored
servers use a per-server limit of 3 connections each by default.

### Semaphores

Each monitored server has a semaphore implemented as
a buffered channel. The semaphore limits concurrent
probe executions per server.

The following code shows the semaphore
implementation:

```go
type MonitoredConnectionPoolManager struct {
    semaphores     map[int]chan struct{}
    maxConnections int
}

func (m *MonitoredConnectionPoolManager) acquireSlot(
    ctx context.Context,
    connectionID int) error {
    sem := m.getSemaphore(connectionID)
    select {
    case sem <- struct{}{}:
        return nil
    case <-ctx.Done():
        return ctx.Err()
    }
}

func (m *MonitoredConnectionPoolManager) releaseSlot(
    connectionID int) {
    sem := m.getSemaphore(connectionID)
    <-sem
}
```

## Timeout Handling

The scheduler applies timeouts at two stages.

### Execution Timeout

Each probe execution has a timeout equal to `pool.monitored_max_wait_seconds`.
If the timeout is exceeded, the probe execution is cancelled and the error is
logged. The probe retries on the next interval.

### Storage Timeout

Before storing metrics, the scheduler waits at most
`pool.datastore_max_wait_seconds` for a datastore connection, independently
of the execution timeout. The timeout covers only that wait; the write that
follows does not have its own timeout, so a slow write can take longer.

## Error Handling

The scheduler handles errors at several levels.

### Connection Errors

The scheduler logs connection errors with the
connection name and error message. The probe is
skipped for that connection and retries on the next
interval.

The scheduler stores only the fixed message
`unable to connect to the database server`
(`database.StoredConnectionError`) in the
`connections.connection_error` column, never the
pgx error. The server returns that column through
the cluster and topology views, and the alerter
copies it into connection alerts; pgx's error names
the dialled address and tells a refused connection
from a timeout, a TLS failure or a failed password,
so storing it would let any user who can save a
connection probe the network from the collector.

The same message is stored when a probe's
`pool.monitored_max_wait_seconds` deadline expires
before the probe connects. A probe that connected
and then ran out of time records a failed
availability row instead, and a probe that timed
out waiting for one of the connection's
`max_connections_per_server` slots is logged and
skipped, because the server is busy rather than
unreachable. Recording or clearing the error leaves
`connections.updated_at` unchanged.

The scheduler writes a connect failure no sooner
than sixteen seconds after the probe started: the
five seconds of `database.MonitoredLookupTimeout`,
which bounds the host name lookup, the ten seconds
of `database.MonitoredConnectTimeout`, which is also
the collector's `connect_timeout`, and a one-second
margin (`failedConnectMargin`) for the probe's setup
before it dials. A refused
port and a filtered port are therefore stored at
the same point, and polling the column cannot tell
them apart. The
probe does not wait for that point itself: it
releases its concurrency slots at once and leaves
the write to a timer, so an unreachable server does
not hold up probes on other connections. Each
connection has at most one write waiting; a later
probe that connects cancels it, and stopping the
scheduler drops it.

The lookup bound and the timeout together bound
every failed connect. The driver resolves the host
name before `connect_timeout` starts, so without
its own bound a slow DNS answer would delay a
filtered port's failure but not a refused one's,
and the stored error would appear later for the
filtered port; the collector therefore abandons a
lookup after `MonitoredLookupTimeout` and fails the
connect. The timeout covers the dialling because
the collector dials one address per connection. The
driver applies `connect_timeout` to each address a
host name resolves to, so the collector keeps only
the first permitted address; a host whose first
address does not answer needs its `hostaddr` set to
the address to use. The driver also looks the name
up again for each attempt a connect makes, and the
default `sslmode` of `prefer` makes two (one with
TLS, one without), so the collector resolves the
name once per connect and gives every attempt that
address; otherwise a name whose records rotate could
send the two attempts to different addresses, each
with its own timeout.

### Execution Errors

The scheduler logs execution errors with the probe
name, connection, and error message. Metrics are
not collected for that interval.

### Storage Errors

The scheduler logs storage errors with the probe
name. Metrics are lost for that interval and the
probe continues on the next interval.

### Timeout Errors

The scheduler logs timeout errors with the timeout
duration. The execution is cancelled and retries
on the next interval.

## Performance Characteristics

This section describes the scheduler performance
profile.

### Scheduling Overhead

The scheduling overhead is minimal because each
probe sleeps on a timer. The 34 goroutines with
minimal stack sizes consume approximately 2-4 MB
of memory.

### Execution Parallelism

Probes execute independently of each other. The
scheduler processes connections in parallel, limited
by connection pool sizes.

### Memory Usage

Each probe execution uses 100 KB to 10 MB depending
on the result set size. Peak memory occurs during
mass probe execution. The system releases memory
when metrics are stored.

## Monitoring the Scheduler

This section describes how to monitor the scheduler.

### Check Probe Timing

Watch the logs for probe execution times:

```
2025/11/05 10:00:00 Probe pg_stat_activity
    on Server1 completed in 45.23ms
```

### Check for Timeouts

Look for timeout messages in the logs:

```
2025/11/05 10:00:00 Probe pg_stat_activity
    timed out for Server1 (timeout: 60 seconds)
```

### Check Probe Status

In the following example, the query shows the most
recent collection time for each connection:

```sql
SELECT
    c.name,
    MAX(pa.collected_at)
        AS last_activity_collection,
    MAX(pd.collected_at)
        AS last_database_collection
FROM connections c
LEFT JOIN metrics.pg_stat_activity pa
    ON c.id = pa.connection_id
LEFT JOIN metrics.pg_stat_database pd
    ON c.id = pd.connection_id
WHERE c.is_monitored = TRUE
GROUP BY c.name
ORDER BY c.name;
```

## Tuning the Scheduler

This section describes how to tune the scheduler
for optimal performance.

### Adjusting Collection Intervals

Balance data freshness against system load by adjusting collection intervals.
The Collector gives each monitored connection its own server-level row in
`probe_configs` when the connection first needs the probe, copying the values
from the cluster, group, or global row, or from the Collector's hardcoded
defaults when no such row exists. At each configuration reload, the Collector
copies the parent settings onto every server-level row whose `user_modified`
column is `FALSE`, so a change to the global row reaches every connection
without an override within 5 minutes. In the Workbench, the `Probe Defaults`
tab of the Administration console edits the global rows, and the
`PROBE CONFIGURATION` tab of the server, cluster, or group settings dialog
edits the rows at that level; see
[Managing Probes](../../admin-guide/probes/index.md).

In the following example, the commands change the global default for each
probe; server-level rows with `user_modified` set keep their custom values:

```sql
-- Reduce frequency for low-priority probes
UPDATE probe_configs
SET collection_interval_seconds = 900
WHERE name = 'pg_stat_io'
    AND scope = 'global';

-- Increase frequency for critical probes
UPDATE probe_configs
SET collection_interval_seconds = 30
WHERE name = 'pg_stat_replication'
    AND scope = 'global';
```

### Adjusting Timeouts

Increase timeouts if the logs show timeout errors. In the following example,
the `pool` section of the configuration file raises both timeouts above their
defaults of 120 and 60 seconds:

```yaml
pool:
  monitored_max_wait_seconds: 180
  datastore_max_wait_seconds: 90
```

### Adjusting Concurrency

Increase pool sizes for better parallelism. In the following example, the
`pool` section of the configuration file raises both connection limits above
their defaults of 3 and 25:

```yaml
pool:
  max_connections_per_server: 5
  datastore_max_connections: 50
```

## See Also

The following resources provide additional details.

- [Probes](probes.md) covers the probe system
  internals.
- [Architecture](architecture.md) describes the
  overall system design.
- [Testing and Development](testing.md) covers
  the development environment.
