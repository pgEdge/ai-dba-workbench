# Probe Scheduling: Startup Jitter and the Concurrency Caps

`collector/src/scheduler/scheduler.go` runs one goroutine per
(connection, probe) pair in `scheduleProbeForConnection`. Two
admission-control mechanisms govern when those goroutines actually run
a probe, and both exist because of issue #441, where a restart fired
every probe on every connection at once and OOMKilled the process,
which restarted it into the same state: a self-sustaining loop.

## Never execute immediately on a non-positive initial delay

`calculateInitialDelay` returns zero when there is no recorded last
collection time and on both of its error paths, and a negative value
for any probe already past due. After any restart longer than the
shortest interval, that is every probe.

The past-due path therefore waits out a per-probe jitter drawn
uniformly from `[0, min(probe interval, scheduler.startup_jitter_seconds))`
by `initialStartupJitter`, so a 30-second probe still starts within
30 seconds whilst an hourly probe starts within the configured
window. `startup_jitter_seconds` defaults to 60; zero disables the
jitter. The positive-delay path is deliberately left alone: the
recorded last collection time already spreads those out.

The jitter is drawn with `crypto/rand`, not `math/rand`: Codacy's
Opengrep `math-random-used` rule fires on the latter in production
code, and the draw happens once per probe at startup, so the stronger
source costs nothing measurable. A failed draw falls back to half the
window rather than to zero, since zero would put every probe back on
the same starting line.

## Realign the ticker after the first execution

The ticker is created before the initial wait, so a tick can come due
whilst the goroutine waits out its jitter and would then fire
immediately after the first execution, re-clustering everything that
the jitter just spread out. `restartTicker` stops and resets the
ticker after the first execution so the phase offset survives into
steady state. `TestRestartTicker_RealignsPhase` locks this in.

There is nothing to drain from the channel: since Go 1.23 a pending
tick is held inside the timer rather than buffered in `ticker.C`, so
`cap(ticker.C)` is 0 and a non-blocking receive always takes its
`default` branch. `Stop` followed by `Reset` is what discards the
pending tick, and the next tick then arrives a full interval later.

## Cap total probe concurrency

`executeProbeForConnection` takes a slot from the `probeSlots`
semaphore for its whole duration, so peak concurrency is bounded by
`scheduler.max_concurrent_probes` (default 8) rather than scaling with
connections multiplied by probes. Acquisition selects on
`ps.shutdownChan` and `ps.ctx.Done()` as well as the semaphore, and
prefers those when the scheduler is already stopping, so a backlog of
queued probes never delays `Stop`. A non-positive configured cap falls
back to `defaultMaxConcurrentProbes`, since a zero-capacity channel
would deadlock every probe.

Apply the cap to every execution, not just the startup burst: the
steady-state worst case is the same thundering herd once intervals
align.

## Cap what one connection may hold of that budget

A slot is held for the whole probe execution, which for a server that
accepts connections but answers slowly means the full
`pool.monitored_max_wait_seconds` timeout, 120 seconds by default.
Summed over the seeded probe set, one such server demands roughly
`sum(120 / interval)` = 17.7 slots against a default global cap of 8,
so it can own the entire semaphore and queue healthy connections
behind it; before the cap existed, a slow server could not delay a
healthy one at all. (A wholly unreachable server is far cheaper,
around 1.5 to 2 slots, because `connect_timeout=10` fails its connect
in ten seconds.)

When that timeout expires, `executeProbeForConnection` stores
`database.StoredConnectionError` and removes the pool only if the
initial `GetConnection` failed (nothing was connected); a probe that
connected and then ran out of time records a failed `probe_availability`
row instead. A timeout spent waiting for one of the connection's
`max_connections_per_server` slots is neither: `GetConnectionForDatabase`
wraps `database.ErrNoConnectionSlot`, and the scheduler logs it through
`logSlotWait` and skips the run without marking the server offline,
because a busy server is reachable and `RemovePool` would block on the
connections other probes hold. `stored_connection_error_test.go` and
`TestExecuteProbe_ConnectionRequestFailures` cover the three cases.
A changed error is not written until `failedConnectFloor`
(`database.MonitoredLookupTimeout`, 5 s, plus
`database.MonitoredConnectTimeout`, 10 s, plus `failedConnectMargin`,
1 s, for the setup between the probe's start and pgx's dial) has passed
since the probe started, so a refused port and a filtered one are
stored at the same time. pgx resolves the host on the caller's context
before its `connect_timeout` starts, so the pool's `BeforeConnect` wraps
the lookup in `lookupWithin(MonitoredLookupTimeout, ...)` (inside
`resolveOnce`, so `prefer` waits for it once); without that bound a
slow DNS answer delays a filtered port past the floor but not a refused
one. Changing either constant without the floor reopens the gap.
`scheduleFailedConnect` defers the write to a per-connection timer
(`ps.afterFunc`, tracked in `ps.wg`, one per connection in
`ps.pendingFailures`), so the probe releases its slots at once; only a
probe that executed (`executed`) cancels it
(`TestExecuteProbeForConnection_CancelsHeldFailure` pins the call and
its gate), and `Stop` drops them. The
floor holds only because `firstAddressOnly` in `monitored_pool.go`
truncates the lookup to one address (pgx gives each address its own
`connect_timeout`) and the pool's `BeforeConnect` wraps each connect's
lookup in `resolveOnce`, so the TLS and plain-text attempts of
`sslmode=prefer` dial the same address even when the name's records
rotate. The integration TestMain records the production
floor in `productionFailedConnectFloor`, then sets
`defaultFailedConnectFloor = 0`; tests inject `ps.now` and a
`fakeTimers.afterFunc` rather than waiting.

`scheduler.max_concurrent_probes_per_connection` (default 2) is the
answer: each connection gets its own counting semaphore in
`ps.connSlots`, created lazily by `connSlotsFor` on first acquisition.
A ceiling above the global cap can never bind, so `NewProbeScheduler`
clamps it to the global cap; a non-positive value falls back to
`defaultMaxConcurrentProbesPerConnection`.

Three rules keep `acquireProbeSlot` honest, and the tests in
`scheduler_test.go` cover each:

- **Order.** The per-connection permit is always taken first and the
  global slot second, so no goroutine ever waits for a per-connection
  permit whilst holding a global slot, and the pair cannot deadlock.

- **Shutdown.** Every waiting point selects on `ps.shutdownChan` and
  `ps.ctx.Done()`, and both a ready permit and a ready shutdown being
  selectable at random means `stopping()` is rechecked after each
  acquisition; anything already held is released before returning
  false, so acquisition either holds both permits or neither.

- **Release.** Acquisition returns a release function closing over the
  channel it acquired from, and `executeProbeForConnection` defers it,
  so both permits come back on every exit path including the early
  `DeadlineExceeded` return. Closing over the channel rather than
  looking it up again matters because `loadConfigs` may prune the map
  entry whilst the probe is still in flight.

Per-connection state is pruned in `loadConfigs` by `removeConnSlots`,
in the same loop that drops `probesByConn` entries for connections
that are no longer monitored, so a long-running collector does not
leak an entry per connection ever monitored.

## Config plumbing

All three settings live in the `scheduler` section of
`collector/src/config.go` (`SchedulerConfig`), are validated alongside
the pool settings (both caps must be greater than zero, the jitter
non-negative), and reach the scheduler through the getters
`GetMaxConcurrentProbes`, `GetMaxConcurrentProbesPerConnection` and
`GetStartupJitterSeconds` on the `scheduler.Config` interface. Adding
a getter to that interface means updating `testConfig` in
`scheduler_test.go` and `schedulerConfig` in
`scheduler_integration_test.go`; the integration fake deliberately
leaves the jitter at zero so the existing timing-sensitive tests still
see a prompt first execution.

## Monitored pool cap counts open connections

`pool.max_connections_per_server` is enforced in
`collector/src/database/monitored_pool.go`, not in the scheduler. The
per-connection-ID semaphore in `MonitoredConnectionPoolManager` bounds
connections in use, but every (connection, database) pair has its own
pgxpool that keeps idle connections, so on its own it let a server
with N databases hold up to `max * (N+1)` connections (issue #539).
`acquireWithinCap` therefore runs under a per-connection mutex
(`connLocks`) and, whenever the target pool has no idle connection to
hand out, calls `evictIdleConnections`, which closes (via `Hijack`)
idle connections in the connection's other pools until idle plus held
slots stays within the semaphore capacity. Pool creation takes the
caller's `ctx`, because it runs under that lock. `SyncPools` never
deletes a connection's semaphore or lock, because a probe may still hold
them after its pools are removed, and a fresh pair would let the cap be
exceeded alongside it. When `pool.Acquire` fails because the caller's
context ended, pgxpool (puddle) goes on opening the connection in the
background and keeps it as idle, so `GetConnectionForDatabase` holds
the slot until `ConstructingConns()` drops to zero
(`releaseSlotAfterConstruction`) rather than releasing it at once. The
tests in
`monitored_pool_cap_test.go` check the total with `openConnections`
and against `pg_stat_activity`. `openConnections` takes the
connection's lock: it sums the pools one at a time, so without the lock
a concurrent eviction plus new connection could be counted twice and
read as a cap breach (issue #628).

`InvalidateChangedPools` compares `hashConnectionParams` over the
sorted parameter map with `dbname` set to the connection's own
database, so every pool derived from one connection shares a hash.
Hash the parameter map, not `connstring.Build` output: `Build` now
sorts its keys, but hashing its text would tie the hash to its quoting
and escaping, so a formatting change would re-dial every pool.

## Config reload: inherited rows and disabled probes

`loadConfigs` runs at start-up and every five minutes, and it is the
only place probe configuration changes reach the scheduler.

- **Inherited rows follow their parent.** `EnsureProbeConfig`
  materialises one `scope = 'server'` row per (connection, probe),
  copied from the first parent that resolves (cluster, group, global,
  then hardcoded defaults) with `user_modified = FALSE`. Each reload
  first runs `probes.SyncInheritedProbeConfigs`, one set-based UPDATE
  that copies the parent's `is_enabled`, interval and retention onto
  every such row (issue #810). A row with `user_modified = TRUE` is an
  explicit override and is never touched, so every writer of a
  server, cluster or group row must set it: `UpsertProbeOverride` and
  `UpdateProbeConfig` in `server/src/internal/database/config_queries.go`
  do. Migration 32 marked server rows the API had edited before that
  (`updated_at > created_at`).

- **Disabled rows are loaded, not filtered.** `LoadProbeConfigs`
  returns enabled and disabled rows; the garbage collector skips the
  disabled ones itself. `loadConfigs` iterates every global probe
  name, so a server override can enable a globally disabled probe,
  and removes a probe from `probesByConn` when its resolved config is
  disabled (issue #811).

- **Goroutines stop on identity, not interval.** A scheduling
  goroutine runs only whilst `isCurrentProbe` finds its own probe
  instance registered, checked after the initial wait and on every
  tick. Comparing intervals let a probe disabled and re-enabled at the
  same interval between two ticks run in two goroutines at once.

- **Readers of a probe's settings use the server row.** Anything
  outside the collector that asks whether a probe is enabled or how
  often it runs must read the connection's `scope = 'server'` row and
  fall back to the global row, as the alerter's
  `GetProbeStalenessByConnection` and `GetProbeStalenessContext` and
  the server's `metrics.ResolveProbeInterval` do. Reading the global
  row alone raises false staleness alerts for a probe disabled on one
  server.
