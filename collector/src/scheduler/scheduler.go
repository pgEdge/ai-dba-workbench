/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
// Package scheduler manages the execution of monitoring probes
package scheduler

import (
	"github.com/pgedge/ai-workbench/collector/src/database"
	"github.com/pgedge/ai-workbench/collector/src/probes"
	"github.com/pgedge/ai-workbench/pkg/logger"
	"github.com/pgedge/ai-workbench/pkg/sqlmarker"

	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ProbeScheduler manages the execution of monitoring probes
type ProbeScheduler struct {
	datastore      *database.Datastore
	poolManager    *database.MonitoredConnectionPoolManager
	serverSecret   string
	config         Config
	probesByConn   map[int]map[string]probes.MetricsProbe // connection_id -> probe_name -> probe
	probesMutex    sync.RWMutex
	shutdownChan   chan struct{}
	ctx            context.Context
	cancel         context.CancelFunc
	wg             sync.WaitGroup
	configReloader *time.Ticker

	// probeSlots is a counting semaphore bounding how many probe
	// executions run concurrently. Every execution holds a slot for its
	// whole duration, so the collector's peak footprint is governed by
	// scheduler.max_concurrent_probes rather than by the number of
	// monitored connections multiplied by their probes.
	probeSlots chan struct{}

	// connSlots holds a per-connection counting semaphore bounding how
	// many of the global slots a single monitored connection may hold
	// at once, keyed by connection ID and created on first use. It is
	// pruned alongside probesByConn when a connection stops being
	// monitored.
	connSlots      map[int]chan struct{}
	connSlotsMutex sync.Mutex

	// maxProbesPerConn is the capacity given to each per-connection
	// semaphore.
	maxProbesPerConn int

	// startupJitter bounds the random delay applied before the first
	// execution of a past-due probe.
	startupJitter time.Duration

	// failedConnectFloor is the least time after a probe starts at which
	// it stores a failed connect in connections.connection_error; see
	// scheduleFailedConnect. now and afterFunc are its clock, replaceable
	// so that tests need not wait in real time.
	failedConnectFloor time.Duration
	now                func() time.Time
	afterFunc          func(d time.Duration, f func()) (stop func() bool)

	// pendingFailures holds, by connection ID, the failed-connect write
	// scheduleFailedConnect has deferred and not yet made. A connection
	// has at most one, so the probes that fail on it whilst one waits add
	// nothing, and a probe that connects cancels it.
	pendingFailures      map[int]*pendingFailure
	pendingFailuresMutex sync.Mutex
}

// pendingFailure is a failed-connect write waiting on its timer.
type pendingFailure struct {
	stop func() bool
}

// failedConnectMargin is added to MonitoredConnectTimeout to give the
// failed-connect floor. A filtered port fails only once connect_timeout
// has run from the moment pgx starts dialing, which is after the probe
// started: the probe still has to open its pool, build and parse the
// connection string and take the connection's slot and lock first,
// which takes milliseconds unless another probe on the same connection
// holds them. Without the margin a refused port would be stored at
// exactly the floor whilst a filtered one is stored that much later.
// pgx resolves a host name before its connect_timeout starts, so a
// slow DNS lookup is not covered; that depends on the name rather than
// on whether the port answers, and a stored hostaddr skips it.
const failedConnectMargin = time.Second

// defaultFailedConnectFloor is the failedConnectFloor NewProbeScheduler
// sets. It is a variable so that the package's tests can lower it for
// every scheduler they build, rather than wait it out on each failed
// connect.
var defaultFailedConnectFloor = database.MonitoredConnectTimeout + failedConnectMargin

// defaultMaxConcurrentProbes is used when the supplied configuration
// reports a non-positive cap, which would otherwise deadlock every
// probe on a zero-capacity semaphore.
const defaultMaxConcurrentProbes = 8

// defaultMaxConcurrentProbesPerConnection is used when the supplied
// configuration reports a non-positive per-connection ceiling.
const defaultMaxConcurrentProbesPerConnection = 2

// Config interface defines the minimal configuration needed by ProbeScheduler
type Config interface {
	GetDatastorePoolMaxWaitSeconds() int
	GetMonitoredPoolMaxWaitSeconds() int
	GetMaxConcurrentProbes() int
	GetMaxConcurrentProbesPerConnection() int
	GetStartupJitterSeconds() int
}

// NewProbeScheduler creates a new probe scheduler
func NewProbeScheduler(datastore *database.Datastore, poolManager *database.MonitoredConnectionPoolManager, config Config, serverSecret string) *ProbeScheduler {
	ctx, cancel := context.WithCancel(context.Background())

	maxConcurrent := config.GetMaxConcurrentProbes()
	if maxConcurrent <= 0 {
		maxConcurrent = defaultMaxConcurrentProbes
	}

	perConn := config.GetMaxConcurrentProbesPerConnection()
	if perConn <= 0 {
		perConn = defaultMaxConcurrentProbesPerConnection
	}
	// A ceiling above the global cap can never bind, so clamp it: the
	// per-connection semaphore then degenerates to the global one
	// rather than pretending to offer capacity that does not exist.
	if perConn > maxConcurrent {
		perConn = maxConcurrent
	}

	jitter := time.Duration(config.GetStartupJitterSeconds()) * time.Second
	if jitter < 0 {
		jitter = 0
	}

	return &ProbeScheduler{
		datastore:    datastore,
		poolManager:  poolManager,
		serverSecret: serverSecret,
		config:       config,
		probesByConn: make(map[int]map[string]probes.MetricsProbe),
		shutdownChan: make(chan struct{}),
		ctx:          ctx,
		cancel:       cancel,

		probeSlots:       make(chan struct{}, maxConcurrent),
		connSlots:        make(map[int]chan struct{}),
		maxProbesPerConn: perConn,
		startupJitter:    jitter,

		failedConnectFloor: defaultFailedConnectFloor,
		now:                time.Now,
		afterFunc:          timerAfterFunc,
		pendingFailures:    make(map[int]*pendingFailure),
	}
}

// timerAfterFunc runs f in its own goroutine after d, returning the
// timer's Stop.
func timerAfterFunc(d time.Duration, f func()) func() bool {
	return time.AfterFunc(d, f).Stop
}

// failedConnectDelay returns how long a failed connect found by a probe
// that started at startTime must wait before it is stored, so that it
// is written failedConnectFloor after the probe started and no sooner.
// The server returns connections.connection_error, so the moment it is
// written is visible to anyone who can save a connection and poll it. A
// refused port, a failed password or a peer that closes fails within
// milliseconds, whilst a filtered port or a silent host fails only when
// connect_timeout expires, so writing at once would tell them apart and
// let such a user scan the hosts and ports the collector can reach.
// Holding every failure to the floor makes them look alike.
func (ps *ProbeScheduler) failedConnectDelay(startTime time.Time) time.Duration {
	return ps.failedConnectFloor - ps.now().Sub(startTime)
}

// scheduleFailedConnect stores msg as the connection's error once
// failedConnectDelay has passed, or at once if it already has. The wait
// runs on a timer rather than in the probe, so that the probe gives its
// global and per-connection slots back as soon as it has failed instead
// of keeping them from probes on reachable servers. A connection already
// waiting on a write keeps that one. The timer is tracked in ps.wg and
// Stop cancels it, so it neither outlives the scheduler nor writes
// during shutdown.
func (ps *ProbeScheduler) scheduleFailedConnect(connectionID int, startTime time.Time, msg string) {
	delay := ps.failedConnectDelay(startTime)
	if delay <= 0 {
		ps.storeConnectionError(connectionID, &msg)
		return
	}

	ps.pendingFailuresMutex.Lock()
	defer ps.pendingFailuresMutex.Unlock()
	if _, waiting := ps.pendingFailures[connectionID]; waiting || ps.stopping() {
		return
	}
	pending := &pendingFailure{}
	ps.pendingFailures[connectionID] = pending
	ps.wg.Add(1)
	pending.stop = ps.afterFunc(delay, func() {
		defer ps.wg.Done()
		ps.pendingFailuresMutex.Lock()
		current := ps.pendingFailures[connectionID] == pending
		if current {
			delete(ps.pendingFailures, connectionID)
		}
		ps.pendingFailuresMutex.Unlock()
		if !current || ps.stopping() {
			return
		}
		ps.storeConnectionError(connectionID, &msg)
	})
}

// cancelFailedConnect drops the failed-connect write waiting for
// connectionID, if there is one, because a later probe has connected.
func (ps *ProbeScheduler) cancelFailedConnect(connectionID int) {
	ps.pendingFailuresMutex.Lock()
	defer ps.pendingFailuresMutex.Unlock()
	ps.dropPendingFailure(connectionID)
}

// dropPendingFailure removes connectionID's pending write and stops its
// timer, releasing the timer's hold on ps.wg if it had not yet fired; a
// timer that has already fired finds itself removed and returns without
// writing. The caller holds pendingFailuresMutex.
func (ps *ProbeScheduler) dropPendingFailure(connectionID int) {
	pending, ok := ps.pendingFailures[connectionID]
	if !ok {
		return
	}
	delete(ps.pendingFailures, connectionID)
	if pending.stop() {
		ps.wg.Done()
	}
}

// storeConnectionError writes msg to the connection's connection_error,
// or clears it when msg is nil. Writing an error also drops the cached
// pool, so that the next probe dials afresh.
func (ps *ProbeScheduler) storeConnectionError(connectionID int, msg *string) {
	dsCtx, dsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer dsCancel()

	dsConn, dsErr := ps.datastore.GetConnectionWithContext(dsCtx)
	if dsErr != nil {
		logger.Errorf("Failed to get datastore connection for connection error update: %v", dsErr)
		return
	}
	defer ps.datastore.ReturnConnection(dsConn)

	if msg == nil {
		if setErr := database.SetConnectionError(dsCtx, dsConn, connectionID, nil); setErr != nil {
			logger.Errorf("Failed to clear connection error for connection %d: %v", connectionID, setErr)
		}
		return
	}
	if setErr := database.SetConnectionError(dsCtx, dsConn, connectionID, msg); setErr != nil {
		logger.Errorf("Failed to set connection error for connection %d: %v", connectionID, setErr)
	}
	// Remove the cached pool so the next probe cycle creates a fresh one
	if removeErr := ps.poolManager.RemovePool(connectionID); removeErr != nil {
		logger.Errorf("Failed to remove cached pool for connection %d: %v", connectionID, removeErr)
	}
}

// stopping reports whether the scheduler has begun shutting down.
func (ps *ProbeScheduler) stopping() bool {
	select {
	case <-ps.shutdownChan:
		return true
	case <-ps.ctx.Done():
		return true
	default:
		return false
	}
}

// connSlotsFor returns the per-connection semaphore for connectionID,
// creating it on first use. Callers keep the returned channel for the
// matching release, so that pruning the map whilst a probe is in flight
// cannot strand its permit.
func (ps *ProbeScheduler) connSlotsFor(connectionID int) chan struct{} {
	ps.connSlotsMutex.Lock()
	defer ps.connSlotsMutex.Unlock()

	slots, exists := ps.connSlots[connectionID]
	if !exists {
		slots = make(chan struct{}, ps.maxProbesPerConn)
		ps.connSlots[connectionID] = slots
	}
	return slots
}

// acquireProbeSlot takes both a per-connection permit and a global
// concurrency slot for a probe on connectionID, returning a release
// function that gives both back. It returns false if the scheduler is
// shutting down before acquisition completes, so that Stop is never
// delayed by a queued probe; nothing is held in that case.
//
// The two are always taken in the same order, the per-connection permit
// first and the global slot second, so no goroutine ever waits for a
// per-connection permit whilst holding a global slot and the pair
// cannot deadlock.
func (ps *ProbeScheduler) acquireProbeSlot(connectionID int) (func(), bool) {
	// Prefer shutdown over an immediately available slot, so a probe
	// queued at shutdown does not start a fresh execution.
	if ps.stopping() {
		return nil, false
	}

	connSlots := ps.connSlotsFor(connectionID)

	select {
	case connSlots <- struct{}{}:
	case <-ps.shutdownChan:
		return nil, false
	case <-ps.ctx.Done():
		return nil, false
	}

	// A ready permit and a ready shutdown are chosen between at random,
	// so recheck before queueing for the global slot.
	if ps.stopping() {
		releaseSlot(connSlots)
		return nil, false
	}

	select {
	case ps.probeSlots <- struct{}{}:
	case <-ps.shutdownChan:
		releaseSlot(connSlots)
		return nil, false
	case <-ps.ctx.Done():
		releaseSlot(connSlots)
		return nil, false
	}

	// Recheck once both are held: starting an execution here would let
	// CheckConnectionUpdated close a pool and block Stop on a borrowed
	// connection, outside any timeout.
	if ps.stopping() {
		releaseSlot(ps.probeSlots)
		releaseSlot(connSlots)
		return nil, false
	}

	return func() {
		releaseSlot(ps.probeSlots)
		releaseSlot(connSlots)
	}, true
}

// removeConnSlots drops the per-connection semaphore for a connection
// that is no longer monitored, so that a long-running collector does
// not retain an entry for every connection it has ever seen. Probes
// still in flight hold the channel they acquired from, so they release
// their permits normally and the discarded channel is then collected.
func (ps *ProbeScheduler) removeConnSlots(connectionID int) {
	ps.connSlotsMutex.Lock()
	defer ps.connSlotsMutex.Unlock()
	delete(ps.connSlots, connectionID)
}

// releaseSlot returns a permit to a counting semaphore. The receive is
// non-blocking so that a release without a matching acquisition cannot
// wedge the caller.
func releaseSlot(slots chan struct{}) {
	select {
	case <-slots:
	default:
	}
}

// initialStartupJitter returns the random delay to apply before the
// first execution of a probe that is past due, has never run, or whose
// last collection time could not be determined. The delay is drawn
// uniformly from [0, min(interval, startupJitter)), so a 30-second
// probe still starts within 30 seconds whilst an hourly probe starts
// within the configured jitter window.
func (ps *ProbeScheduler) initialStartupJitter(interval time.Duration) time.Duration {
	window := ps.startupJitter
	if interval > 0 && interval < window {
		window = interval
	}
	if window <= 0 {
		return 0
	}
	// The draw happens once per probe at startup, so a cryptographic
	// source costs nothing measurable here and spares every reader of
	// this function from having to decide whether a weak one matters.
	n, err := cryptorand.Int(cryptorand.Reader, big.NewInt(int64(window)))
	if err != nil {
		// A failed draw must not put every probe back on the same
		// starting line, so fall back to the middle of the window.
		logger.Errorf("Warning: failed to draw startup jitter, using half the window: %v", err)
		return window / 2
	}
	return time.Duration(n.Int64())
}

// restartTicker stops and restarts a ticker so that a tick which came
// due whilst the goroutine waited out its initial delay cannot fire
// immediately after the first execution. Without this the phase offset
// gained from the startup jitter would be lost straight away and the
// probes would re-cluster. Since Go 1.23 a pending tick is held inside
// the timer rather than buffered in the channel, so Stop followed by
// Reset is what discards it and the next tick arrives a full interval
// later; there is nothing to receive from the channel.
func restartTicker(ticker *time.Ticker, interval time.Duration) {
	ticker.Stop()
	ticker.Reset(interval)
}

// Start begins the probe scheduling loop
func (ps *ProbeScheduler) Start(ctx context.Context) error {
	// Load initial probe configurations
	if err := ps.loadConfigs(ctx); err != nil {
		return err
	}

	// Start config reloader (every 5 minutes)
	ps.configReloader = time.NewTicker(5 * time.Minute)
	ps.wg.Add(1)
	go ps.configReloadLoop()

	logger.Startup("Probe scheduler started")
	return nil
}

// loadConfigs loads probe configurations and starts probe scheduling
func (ps *ProbeScheduler) loadConfigs(ctx context.Context) error {
	conn, err := ps.datastore.GetConnection()
	if err != nil {
		return err
	}
	defer ps.datastore.ReturnConnection(conn)

	// Bring copied server-level rows back in step with Probe Defaults
	// and any cluster or group override before reading them (issue
	// #810). A failure here leaves the existing rows in force, which
	// is no worse than skipping the reload, so collection carries on.
	if synced, err := probes.SyncInheritedProbeConfigs(ctx, conn); err != nil {
		logger.Errorf("Error syncing inherited probe configurations: %v", err)
	} else if synced > 0 {
		logger.Infof("Updated %d inherited probe configuration(s) from their defaults", synced)
	}

	configsByConnection, err := probes.LoadProbeConfigs(ctx, conn)
	if err != nil {
		return err
	}

	ps.probesMutex.Lock()
	defer ps.probesMutex.Unlock()

	// Get all monitored connections
	connections, err := ps.datastore.GetMonitoredConnections()
	if err != nil {
		return fmt.Errorf("failed to get monitored connections: %w", err)
	}

	// Build list of active connection IDs
	activeConnectionIDs := make([]int, len(connections))
	activeConnectionMap := make(map[int]bool)
	for i, conn := range connections {
		activeConnectionIDs[i] = conn.ID
		activeConnectionMap[conn.ID] = true
	}

	// Sync connection pools with active connections
	// This closes pools for connections that are no longer monitored
	ps.poolManager.SyncPools(activeConnectionIDs)

	// Invalidate pools whose connection parameters have changed
	// (e.g. password updated via the UI)
	ps.poolManager.InvalidateChangedPools(connections, ps.serverSecret)

	// Clean up probes for connections that are no longer monitored
	var connectionsToRemove []int
	for connID := range ps.probesByConn {
		if !activeConnectionMap[connID] {
			connectionsToRemove = append(connectionsToRemove, connID)
		}
	}
	for _, connID := range connectionsToRemove {
		delete(ps.probesByConn, connID)
		ps.removeConnSlots(connID)
		logger.Infof("Removed probes for connection %d (no longer monitored)", connID)
	}

	// For each connection, ensure probe configs exist and initialize probes
	for _, conn := range connections {
		if _, exists := ps.probesByConn[conn.ID]; !exists {
			ps.probesByConn[conn.ID] = make(map[string]probes.MetricsProbe)
		}

		// Get global default probe configs (connection_id = 0). Disabled
		// globals are included: a server-level override may enable the
		// probe, and an inherited disabled row must stop it.
		globalConfigs := configsByConnection[0]

		// For each global probe, ensure a connection-specific config exists
		for _, globalConfig := range globalConfigs {
			// Check if there's a connection-specific config
			var config *probes.ProbeConfig
			if connConfigs, exists := configsByConnection[conn.ID]; exists {
				for i := range connConfigs {
					if connConfigs[i].Name == globalConfig.Name {
						config = &connConfigs[i]
						break
					}
				}
			}

			// If no connection-specific config, ensure one is created
			if config == nil {
				datastoreConn, err := ps.datastore.GetConnection()
				if err != nil {
					logger.Errorf("Error getting datastore connection for probe config creation: %v", err)
					continue
				}

				config, err = probes.EnsureProbeConfig(ctx, datastoreConn, conn.ID, globalConfig.Name)
				ps.datastore.ReturnConnection(datastoreConn)

				if err != nil {
					logger.Errorf("Error ensuring probe config for %s on connection %d: %v",
						globalConfig.Name, conn.ID, err)
					continue
				}
			}

			existingProbe := ps.probesByConn[conn.ID][config.Name]

			// A disabled probe must not run (issue #811). Dropping it
			// from the map is enough: its scheduling goroutine checks
			// isCurrentProbe before every execution and exits.
			if !config.IsEnabled {
				if existingProbe != nil {
					delete(ps.probesByConn[conn.ID], config.Name)
					logger.Infof("Stopped probe %s for connection %d (disabled)",
						config.Name, conn.ID)
				}
				continue
			}

			// Create probe if it doesn't exist or if interval changed
			if existingProbe == nil || existingProbe.GetConfig().CollectionIntervalSeconds != config.CollectionIntervalSeconds {
				probe := ps.createProbe(config)
				if probe != nil {
					ps.probesByConn[conn.ID][config.Name] = probe
					logger.Infof("Initialized probe %s for connection %d (interval: %ds, retention: %dd)",
						config.Name, conn.ID, config.CollectionIntervalSeconds, config.RetentionDays)

					// Start scheduling goroutine for new probes and when interval changes.
					// When interval changes, the old goroutine finds it has been
					// replaced on its next wake-up and exits gracefully.
					ps.wg.Add(1)
					go ps.scheduleProbeForConnection(probe, conn.ID)
				}
			}
		}
	}

	return nil
}

// configReloadLoop periodically reloads probe configurations
func (ps *ProbeScheduler) configReloadLoop() {
	defer ps.wg.Done()

	for {
		select {
		case <-ps.shutdownChan:
			return
		case <-ps.ctx.Done():
			return
		case <-ps.configReloader.C:
			logger.Info("Reloading probe configurations...")
			if err := ps.loadConfigs(ps.ctx); err != nil {
				logger.Errorf("Error reloading probe configurations: %v", err)
			}
		}
	}
}

// calculateInitialDelay calculates how long to wait before the first probe execution
// based on the last collection time. Returns 0 or negative if probe should run immediately.
func (ps *ProbeScheduler) calculateInitialDelay(probe probes.MetricsProbe, connectionID int, connectionName string, config *probes.ProbeConfig) time.Duration {
	// Get a datastore connection to query last collection time
	conn, err := ps.datastore.GetConnection()
	if err != nil {
		logger.Errorf("Warning: failed to get datastore connection for initial delay calculation: %v", err)
		return 0 // Run immediately if we can't determine last collection time
	}
	defer ps.datastore.ReturnConnection(conn)

	// Query last collection time for this probe/connection pair
	lastCollected, err := probes.GetLastCollectionTime(ps.ctx, conn, probe.GetName(), connectionID)
	if err != nil {
		logger.Errorf("Warning: failed to query last collection time for probe %s on %s: %v",
			probe.GetName(), connectionName, err)
		return 0 // Run immediately if we can't determine last collection time
	}

	// If no previous collection (zero time), run immediately
	if lastCollected.IsZero() {
		logger.Infof("No previous collection found for probe %s on %s, running immediately",
			probe.GetName(), connectionName)
		return 0
	}

	// Calculate when the next collection should happen
	interval := time.Duration(config.CollectionIntervalSeconds) * time.Second
	nextCollection := lastCollected.Add(interval)
	delay := time.Until(nextCollection)

	return delay
}

// scheduleProbeForConnection runs a probe at its configured interval for a specific connection
func (ps *ProbeScheduler) scheduleProbeForConnection(probe probes.MetricsProbe, connectionID int) {
	defer ps.wg.Done()

	config := probe.GetConfig()
	interval := time.Duration(config.CollectionIntervalSeconds) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Get connection info
	conn, err := ps.getMonitoredConnectionByID(connectionID)
	if err != nil {
		logger.Errorf("Connection %d not found for probe %s: %v", connectionID, config.Name, err)
		return
	}

	// Calculate initial delay based on last collection time
	initialDelay := ps.calculateInitialDelay(probe, connectionID, conn.Name, config)

	if initialDelay > 0 {
		logger.Infof("Delaying first execution of probe %s on %s by %v (last collected recently)",
			config.Name, conn.Name, initialDelay)

		// Wait for the initial delay before first execution
		select {
		case <-ps.shutdownChan:
			logger.Infof("Stopping probe scheduler for %s on %s during initial delay", config.Name, conn.Name)
			return
		case <-ps.ctx.Done():
			logger.Infof("Context canceled, stopping probe scheduler for %s on %s during initial delay", config.Name, conn.Name)
			return
		case <-time.After(initialDelay):
			// Initial delay elapsed; execute below
		}
	} else {
		// The probe is past due, has never run, or its last collection
		// time could not be determined. Rather than firing immediately,
		// which on a restart would start every probe on every connection
		// at once, wait out a per-probe random jitter.
		jitter := ps.initialStartupJitter(interval)
		if initialDelay < 0 {
			logger.Infof("Probe %s on %s is past due by %v, first execution jittered by %v",
				config.Name, conn.Name, -initialDelay, jitter)
		} else {
			logger.Infof("Probe %s on %s has no usable last collection time, first execution jittered by %v",
				config.Name, conn.Name, jitter)
		}

		if jitter > 0 {
			select {
			case <-ps.shutdownChan:
				logger.Infof("Stopping probe scheduler for %s on %s during startup jitter", config.Name, conn.Name)
				return
			case <-ps.ctx.Done():
				logger.Infof("Context canceled, stopping probe scheduler for %s on %s during startup jitter", config.Name, conn.Name)
				return
			case <-time.After(jitter):
			}
		}
	}

	// The configuration may have been reloaded whilst this goroutine
	// waited, disabling the probe or replacing it with a new interval.
	if !ps.isCurrentProbe(connectionID, probe) {
		logger.Infof("Probe %s for %s has changed, stopping scheduler", config.Name, conn.Name)
		return
	}
	ps.executeProbeForConnection(ps.ctx, probe, conn)

	// Realign the ticker with the first execution: it was created before
	// the initial wait, so a tick may already be buffered.
	restartTicker(ticker, interval)

	for {
		select {
		case <-ps.shutdownChan:
			logger.Infof("Stopping probe scheduler for %s on %s", config.Name, conn.Name)
			return
		case <-ps.ctx.Done():
			logger.Infof("Context canceled, stopping probe scheduler for %s on %s", config.Name, conn.Name)
			return
		case <-ticker.C:
			if !ps.isCurrentProbe(connectionID, probe) {
				// Probe was removed, disabled or replaced, stop this goroutine
				logger.Infof("Probe %s for %s has changed, stopping scheduler", config.Name, conn.Name)
				return
			}

			// Refresh connection info to pick up updated_at changes
			freshConn, err := ps.getMonitoredConnectionByID(connectionID)
			if err != nil {
				logger.Errorf("Error refreshing connection %d for probe %s: %v", connectionID, config.Name, err)
				continue
			}
			conn = freshConn

			ps.executeProbeForConnection(ps.ctx, probe, conn)
		}
	}
}

// isCurrentProbe reports whether probe is still the instance registered
// for its name on the connection. loadConfigs replaces the instance when
// the interval changes and removes it when the probe is disabled, so a
// goroutine whose probe is no longer current must stop. Comparing the
// instance rather than the interval also stops the old goroutine when a
// probe is disabled and re-enabled at the same interval between two of
// its ticks, which would otherwise leave two goroutines collecting.
func (ps *ProbeScheduler) isCurrentProbe(connectionID int, probe probes.MetricsProbe) bool {
	ps.probesMutex.RLock()
	defer ps.probesMutex.RUnlock()
	current, exists := ps.probesByConn[connectionID][probe.GetName()]
	return exists && current == probe
}

// getMonitoredConnectionByID retrieves a single monitored connection by its ID.
// This is used to refresh connection metadata (e.g. updated_at) each probe cycle.
func (ps *ProbeScheduler) getMonitoredConnectionByID(connectionID int) (database.MonitoredConnection, error) {
	return ps.datastore.GetMonitoredConnectionByID(connectionID)
}

// extensionStatus records what a probe run learned about the extension an
// ExtensionProbe depends on. A database-scoped probe runs against several
// databases, and an extension such as pg_stat_statements can be present in
// one and absent from another, so the statuses observed across a run are
// merged: presence anywhere means the probe has something to collect.
type extensionStatus int

const (
	// extensionUnknown means no execution reported either way, either
	// because the probe does not depend on an extension or because every
	// execution failed before it could tell.
	extensionUnknown extensionStatus = iota
	// extensionAbsent means every execution that reported found the
	// extension missing.
	extensionAbsent
	// extensionPresent means at least one execution found the extension
	// installed, whether or not it returned any rows.
	extensionPresent
)

// merge combines two observations, keeping the strongest: presence beats
// absence, and absence beats no observation at all.
func (s extensionStatus) merge(other extensionStatus) extensionStatus {
	if other > s {
		return other
	}
	return s
}

// classifyProbeResult turns the outcome of one probe.Execute call into an
// extension observation. A probe that returns ErrExtensionNotInstalled has
// told us the extension is missing in that database; a probe that returns
// successfully with a non-nil slice, even an empty one, has told us it is
// installed. Anything else tells us nothing.
func classifyProbeResult(metrics []map[string]any, err error) extensionStatus {
	switch {
	case errors.Is(err, probes.ErrExtensionNotInstalled):
		return extensionAbsent
	case err == nil && metrics != nil:
		return extensionPresent
	default:
		return extensionUnknown
	}
}

// logSlotWait logs a probe skipped because its context ended whilst it
// waited for one of the connection's pool slots, which every other probe
// on that server was holding; it is not a connection failure.
func logSlotWait(probeName, connName string, maxWaitSeconds int) {
	logger.Errorf("Skipping probe %s on %s: no connection slot became free within %d seconds; consider raising pool.max_connections_per_server or pool.monitored_max_wait_seconds",
		probeName, connName, maxWaitSeconds)
}

// executeProbeForConnection executes a probe against a single monitored connection
func (ps *ProbeScheduler) executeProbeForConnection(ctx context.Context, probe probes.MetricsProbe, conn database.MonitoredConnection) {
	config := probe.GetConfig()

	// Bound overall probe concurrency. Acquisition respects shutdown, so
	// a backlog of queued probes cannot hold up Stop.
	releaseSlots, acquired := ps.acquireProbeSlot(conn.ID)
	if !acquired {
		logger.Infof("Skipping probe %s on %s: scheduler is shutting down", config.Name, conn.Name)
		return
	}
	defer releaseSlots()
	// Check if connection details have been updated since the pool was created
	if ps.poolManager.CheckConnectionUpdated(conn.ID, conn.UpdatedAt) {
		logger.Infof("Connection %d (%s) was updated, invalidated cached pool", conn.ID, conn.Name)
	}

	startTime := ps.now()

	// Create a timeout context for this probe execution using configured timeout
	// This ensures that if a connection hangs, we don't wait forever
	monitoredTimeout := time.Duration(ps.config.GetMonitoredPoolMaxWaitSeconds()) * time.Second
	execCtx, cancel := context.WithTimeout(ctx, monitoredTimeout)
	defer cancel()

	// Collect all metrics before storing
	var allMetrics []map[string]any
	var databases []string
	timestamp := time.Now()

	var connectionError bool
	var connectionErrorMsg string
	var extStatus extensionStatus
	var executed bool
	if probe.IsDatabaseScoped() {
		// Execute probe for each database and collect metrics
		allMetrics, databases, connectionError, connectionErrorMsg, extStatus, executed = ps.executeProbeForAllDatabases(execCtx, probe, conn)
	} else {
		// Execute probe once for the connection
		allMetrics, connectionError, connectionErrorMsg, extStatus, executed = ps.executeProbeForServerWide(execCtx, probe, conn)
	}

	// Check if we hit the timeout. A probe that timed out after it had
	// connected is recorded as unavailable. One that timed out before any
	// connection was established, which happens when
	// monitored_max_wait_seconds is shorter than the time the dial takes
	// to fail, has failed to connect like any other, so it falls through
	// to store StoredConnectionError; returning here would leave the
	// connection shown as initializing rather than offline.
	if execCtx.Err() == context.DeadlineExceeded {
		logger.Errorf("Probe %s execution timed out for connection %s (timeout: %d seconds)",
			config.Name, conn.Name, ps.config.GetMonitoredPoolMaxWaitSeconds())
		if !connectionError {
			// Record timeout as unavailable
			var extName *string
			if ep, ok := probe.(probes.ExtensionProbe); ok {
				name := ep.GetExtensionName()
				extName = &name
			}
			reason := "probe execution timed out"
			ps.recordAvailability(conn.ID, config.Name, extName, false, &reason)
			return
		}
	}

	// If we have metrics, store them all at once
	metricsStored := 0
	var storeErr error
	if len(allMetrics) > 0 {
		metricsStored, storeErr = ps.storeMetrics(ctx, probe, conn.ID, timestamp, allMetrics)
	}

	// Log a single comprehensive message
	duration := time.Since(startTime)
	switch {
	case storeErr != nil:
		logger.Infof("Probe %s on %s completed in %.2fms (%d metrics collected, none stored)",
			config.Name, conn.Name, float64(duration.Microseconds())/1000.0, len(allMetrics))
	case metricsStored > 0:
		if probe.IsDatabaseScoped() && len(databases) > 0 {
			logger.Infof("Probe %s on %s in databases %v stored %d metrics in %.2fms",
				config.Name, conn.Name, databases, metricsStored, float64(duration.Microseconds())/1000.0)
		} else {
			logger.Infof("Probe %s on %s stored %d metrics in %.2fms",
				config.Name, conn.Name, metricsStored, float64(duration.Microseconds())/1000.0)
		}
	default:
		logger.Infof("Probe %s on %s completed in %.2fms (no metrics collected)",
			config.Name, conn.Name, float64(duration.Microseconds())/1000.0)
	}

	// Update connection_error column only when state changes
	errorChanged := false
	if connectionError {
		// Error occurred: update if new or message changed
		if conn.ConnectionError == nil || *conn.ConnectionError != connectionErrorMsg {
			errorChanged = true
		}
	} else {
		// No error: clear if previously had one
		if conn.ConnectionError != nil {
			errorChanged = true
		}
	}

	// Only a probe that ran on the server cancels a failed-connect write
	// still waiting; one skipped for want of a slot or a pool says
	// nothing about whether the server can be reached.
	switch {
	case connectionError && errorChanged:
		ps.scheduleFailedConnect(conn.ID, startTime, connectionErrorMsg)
	case !connectionError:
		if executed {
			ps.cancelFailedConnect(conn.ID)
		}
		if errorChanged {
			ps.storeConnectionError(conn.ID, nil)
		}
	}

	var extName *string
	if ep, ok := probe.(probes.ExtensionProbe); ok {
		name := ep.GetExtensionName()
		extName = &name
	}
	if shouldRecordAvailability(connectionError, executed, storeErr, extName) {
		available, reason := availabilityVerdict(metricsStored, extName, extStatus)
		ps.recordAvailability(conn.ID, config.Name, extName, available, reason)
	}
}

// shouldRecordAvailability decides whether a probe run that did not time
// out is recorded in probe_availability at all, from whether it hit a
// connection error, whether any execution of the probe completed (see
// executeProbeForServerWide and executeProbeForAllDatabases), the error
// from storing its metrics, and the extension the probe depends on (nil
// when it depends on none).
//
// A connection error has already been recorded on the connection. For
// the rest, recording a run as available advances
// probe_availability.last_collected, which the alerter reads as "this
// probe's data is current": the staleness check and the absence-driven
// recoveries rely on it, and the pg_settings TLS flags read it as the
// newest snapshot being re-confirmed. A run whose metrics could not be
// stored, or in which no execution of a probe without an extension
// completed, collected nothing current and so is not recorded. Nor is it
// recorded as unavailable: probe_unavailable fires on the first such
// record, and a failed store or query is more often a transient fault
// than the probe going away for good. Leaving the row as it was lets the
// staleness check report a failure that persists. An ExtensionProbe
// whose every execution failed is still recorded, as unavailable, by
// availabilityVerdict, which leaves last_collected alone.
func shouldRecordAvailability(connectionError, executed bool, storeErr error, extName *string) bool {
	switch {
	case connectionError, storeErr != nil:
		return false
	case !executed && extName == nil:
		return false
	default:
		return true
	}
}

// availabilityVerdict decides how a probe run that did not hit a
// connection error is recorded in probe_availability, from the number of
// metrics stored, the extension the probe depends on (nil when it depends
// on none) and what the run learned about that extension across every
// database it visited. It returns whether the probe is available and, when
// it is not, the reason to record.
//
// Every ExtensionProbe reports an absent extension with
// probes.ErrExtensionNotInstalled and a present one with a non-nil slice,
// so only extensionAbsent means "not installed". extensionUnknown means no
// execution got far enough to tell, because each one failed (and was
// logged as an error); recording that as a missing extension would send
// an operator looking for a problem that is not there.
func availabilityVerdict(metricsStored int, extName *string, extStatus extensionStatus) (bool, *string) {
	switch {
	case metricsStored > 0:
		return true, nil
	case extName == nil:
		// Non-extension probe with no metrics is normal (e.g., no
		// replication).
		return true, nil
	case extStatus == extensionPresent:
		// The extension is installed but had nothing to report this
		// cycle, which is not the same as it being missing: a quiet
		// Spock cluster or an empty pg_stat_statements must not read
		// as an absent extension.
		return true, nil
	case extStatus == extensionAbsent:
		reason := fmt.Sprintf("extension '%s' not installed", *extName)
		return false, &reason
	default:
		reason := fmt.Sprintf("probe execution failed for extension '%s'", *extName)
		return false, &reason
	}
}

// recordAvailability records probe availability to the database.
func (ps *ProbeScheduler) recordAvailability(connectionID int, probeName string, extensionName *string, isAvailable bool, unavailableReason *string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := ps.datastore.GetConnectionWithContext(ctx)
	if err != nil {
		logger.Errorf("Failed to get datastore connection for probe availability: %v", err)
		return
	}
	defer ps.datastore.ReturnConnection(conn)

	err = database.UpsertProbeAvailability(ctx, conn, connectionID, nil, probeName, extensionName, isAvailable, unavailableReason)
	if err != nil {
		logger.Errorf("Failed to upsert probe availability for %s on connection %d: %v", probeName, connectionID, err)
	}
}

// isClosedPoolError checks whether the error is a "closed pool" error from
// pgxpool. When one probe detects a real connection failure and calls
// RemovePool, the pool is closed. Other concurrent probes that already
// held a reference to that pool will then receive a "closed pool" error
// when they try to acquire a connection. These secondary errors are not
// genuine connection failures and must not be reported as such; the probe
// that detected the real error has already handled it.
func isClosedPoolError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "closed pool")
}

// executeProbeForAllDatabases executes a database-scoped probe for all
// databases and returns all collected metrics, the database list, whether
// the connection failed along with the message describing it, what the
// run learned about the probe's required extension, and whether the run
// executed: true when the probe ran without error (or found its extension
// missing) in at least one database, or the server had no database to
// run it in, and false when every attempt failed. A probe that reads a
// server-wide view (probes.ServerWideViewProbe) is executed only until one
// database reports its extension present, default database first.
func (ps *ProbeScheduler) executeProbeForAllDatabases(ctx context.Context, probe probes.MetricsProbe, conn database.MonitoredConnection) ([]map[string]any, []string, bool, string, extensionStatus, bool) {
	config := probe.GetConfig()
	var allMetrics []map[string]any
	extStatus := extensionUnknown
	// A probe reading a server-wide view needs only one database that
	// has its extension, so the visit ends at the first one that does
	// and returns successfully (GitHub issue #762).
	serverWideView := probes.ReadsServerWideView(probe)

	// Acquire a connection to the monitored server, detect its PostgreSQL
	// version and list the databases the probe should visit.
	monitoredDB, pgVersion, databases, connFailed, errMsg, ok := ps.prepareDatabaseScopedProbe(ctx, config, conn)
	if !ok {
		return allMetrics, databases, connFailed, errMsg, extStatus, false
	}

	// Execute the probe on the database the existing connection is already
	// attached to, which also returns that connection to the pool.
	defaultMetrics, currentDB, defaultStatus, executed, ok := ps.executeProbeOnDefaultDatabase(
		ctx, probe, conn, monitoredDB, databases, pgVersion)
	extStatus = extStatus.merge(defaultStatus)
	allMetrics = append(allMetrics, defaultMetrics...)
	if !ok || (serverWideView && defaultStatus == extensionPresent) {
		return allMetrics, databases, false, "", extStatus, executed
	}

	// Execute probe for remaining databases (skip the one we already did)
	for _, dbName := range databases {
		// Skip the database we already queried with the existing connection
		if dbName == currentDB {
			continue
		}

		// Check if context is canceled (e.g., during shutdown) before processing next database
		if ctx.Err() != nil {
			logger.Infof("Stopping probe %s execution on %s due to context cancellation", config.Name, conn.Name)
			break
		}

		metrics, status, dbExecuted := ps.executeProbeOnDatabase(ctx, probe, conn, dbName, pgVersion)
		extStatus = extStatus.merge(status)
		executed = executed || dbExecuted
		allMetrics = append(allMetrics, metrics...)
		if serverWideView && status == extensionPresent {
			break
		}
	}

	return allMetrics, databases, false, "", extStatus, executed
}

// prepareDatabaseScopedProbe acquires a connection to a monitored server
// for a database-scoped probe, detects and caches the server's PostgreSQL
// version, and lists the databases the probe should visit. It returns the
// connection (still held by the caller, which must return it to the pool),
// the detected version, the database list, whether the connection failed
// along with the message describing it, and whether the caller should
// carry on. When it reports that the caller should not carry on, any
// connection it acquired has already been returned to the pool.
func (ps *ProbeScheduler) prepareDatabaseScopedProbe(ctx context.Context, config *probes.ProbeConfig, conn database.MonitoredConnection) (*pgxpool.Conn, int, []string, bool, string, bool) {
	// Check if context is already canceled
	if ctx.Err() != nil {
		logger.Errorf("Error getting connection for probe %s on %s: context already canceled",
			config.Name, conn.Name)
		return nil, 0, nil, false, "", false
	}

	// Get connection to query pg_database (connects to default database)
	monitoredDB, err := ps.poolManager.GetConnection(ctx, conn, ps.serverSecret)
	if err != nil {
		// A "closed pool" error means another concurrent probe already
		// detected a real connection failure and called RemovePool. Do
		// not report this as a connection error; the original probe
		// already recorded the meaningful error message.
		if isClosedPoolError(err) {
			logger.Debugf("Skipping closed pool error for probe %s on %s (another probe already reported the connection failure)",
				config.Name, conn.Name)
			return nil, 0, nil, false, "", false
		}
		if errors.Is(err, database.ErrNoConnectionSlot) {
			logSlotWait(config.Name, conn.Name, ps.config.GetMonitoredPoolMaxWaitSeconds())
			return nil, 0, nil, false, "", false
		}

		// Check if this was a timeout/cancellation
		if ctx.Err() != nil {
			logger.Errorf("Error getting connection to %s for probe %s: timed out after %d seconds while waiting for a connection from the monitored connection pool: %v",
				conn.Name, config.Name, ps.config.GetMonitoredPoolMaxWaitSeconds(), err)
		} else {
			logger.Errorf("Error getting connection to monitored database %s for probe %s: %v",
				conn.Name, config.Name, err)
		}
		return nil, 0, nil, true, database.StoredConnectionError, false
	}

	// Detect and cache PostgreSQL version
	pgVersion, err := ps.poolManager.DetectAndCacheVersion(ctx, conn.ID, monitoredDB)
	if err != nil {
		logger.Debugf("Warning: failed to detect PostgreSQL version for %s: %v", conn.Name, err)
		pgVersion = 0 // Use 0 to indicate unknown version
	}

	// Query pg_database to get list of databases
	databases, err := ps.getDatabaseList(ctx, monitoredDB)
	if err != nil {
		// Return connection before returning
		ps.poolManager.ReturnConnection(conn.ID, monitoredDB)

		// Check if this was a timeout/cancellation
		if ctx.Err() != nil {
			logger.Errorf("Error getting database list for probe %s on %s: timed out after %d seconds while waiting for a connection from the monitored connection pool",
				config.Name, conn.Name, ps.config.GetMonitoredPoolMaxWaitSeconds())
		} else {
			logger.Errorf("Error getting database list for probe %s on connection %s: %v",
				config.Name, conn.Name, err)
		}
		return nil, 0, databases, false, "", false
	}

	return monitoredDB, pgVersion, databases, false, "", true
}

// executeProbeOnDefaultDatabase executes a database-scoped probe against
// the database the supplied connection is already attached to, and always
// returns that connection to the pool before it finishes. The default
// connection may not match databases[0] (the sorted list), so
// current_database() is queried to avoid labeling results with the wrong
// name. It returns the metrics collected, the name of that database, what
// the execution learned about the probe's required extension, whether the
// execution completed (see executedOK; true when there is no database to
// run in), and whether the caller should carry on with the remaining
// databases.
func (ps *ProbeScheduler) executeProbeOnDefaultDatabase(ctx context.Context, probe probes.MetricsProbe, conn database.MonitoredConnection, monitoredDB *pgxpool.Conn, databases []string, pgVersion int) ([]map[string]any, string, extensionStatus, bool, bool) {
	config := probe.GetConfig()
	var allMetrics []map[string]any
	var currentDB string
	extStatus := extensionUnknown

	if len(databases) == 0 {
		ps.poolManager.ReturnConnection(conn.ID, monitoredDB)
		return allMetrics, currentDB, extStatus, true, true
	}

	if err := monitoredDB.QueryRow(ctx, sqlmarker.Tag("SELECT current_database()")).Scan(&currentDB); err != nil {
		ps.poolManager.ReturnConnection(conn.ID, monitoredDB)
		logger.Errorf("Error querying current_database() for probe %s on %s: %v",
			config.Name, conn.Name, err)
		return allMetrics, currentDB, extStatus, false, false
	}

	// Execute probe on the current database using the existing connection
	metrics, err := probe.Execute(ctx, conn.Name, monitoredDB, pgVersion)
	extStatus = extStatus.merge(classifyProbeResult(metrics, err))
	if errors.Is(err, probes.ErrExtensionNotInstalled) {
		// Not a failure: the extension simply is not installed in
		// this database, and the scheduler records that separately.
		logger.Debugf("Probe %s skipped on %s/%s: %v",
			config.Name, conn.Name, currentDB, err)
	} else if err != nil {
		logger.Errorf("Error executing probe %s on default database %s/%s: %v",
			config.Name, conn.Name, currentDB, err)
	} else if len(metrics) > 0 {
		// Add database name to metrics
		for i := range metrics {
			metrics[i]["_database_name"] = currentDB
		}
		allMetrics = append(allMetrics, metrics...)
	}

	// Return the connection now that we're done with the default database
	ps.poolManager.ReturnConnection(conn.ID, monitoredDB)

	return allMetrics, currentDB, extStatus, executedOK(err), true
}

// executedOK reports whether one probe.Execute call completed: it
// returned without error, or found the probe's extension missing, which
// is a definite answer rather than a failure.
func executedOK(err error) bool {
	return err == nil || errors.Is(err, probes.ErrExtensionNotInstalled)
}

// executeProbeOnDatabase executes a database-scoped probe against one named
// database on a monitored connection, acquiring and returning its own
// connection, and reports the metrics collected, what the execution
// learned about the probe's required extension, and whether it completed
// (see executedOK). Every failure is logged and yields no metrics, so that
// the caller can move on to the next database.
func (ps *ProbeScheduler) executeProbeOnDatabase(ctx context.Context, probe probes.MetricsProbe, conn database.MonitoredConnection, dbName string, pgVersion int) ([]map[string]any, extensionStatus, bool) {
	config := probe.GetConfig()
	extStatus := extensionUnknown

	// Get connection for this specific database
	db, err := ps.poolManager.GetConnectionForDatabase(ctx, conn, dbName, ps.serverSecret)
	if err != nil {
		// Skip closed pool errors; the original probe already
		// reported the real connection failure.
		if isClosedPoolError(err) {
			logger.Debugf("Skipping closed pool error for probe %s on %s/%s (another probe already reported the connection failure)",
				config.Name, conn.Name, dbName)
			return nil, extStatus, false
		}

		if ctx.Err() != nil {
			logger.Errorf("Error getting connection to %s/%s for probe %s: timed out after %d seconds while waiting for a connection from the monitored connection pool: %v",
				conn.Name, dbName, config.Name, ps.config.GetMonitoredPoolMaxWaitSeconds(), err)
		} else {
			logger.Errorf("Error getting connection to %s/%s for probe %s: %v",
				conn.Name, dbName, config.Name, err)
		}
		return nil, extStatus, false
	}

	// Execute probe
	metrics, err := probe.Execute(ctx, conn.Name, db, pgVersion)

	// Return the connection immediately
	ps.poolManager.ReturnConnection(conn.ID, db)

	extStatus = extStatus.merge(classifyProbeResult(metrics, err))

	if errors.Is(err, probes.ErrExtensionNotInstalled) {
		// Not a failure: the extension simply is not installed in
		// this database, and the scheduler records that separately.
		logger.Debugf("Probe %s skipped on %s/%s: %v",
			config.Name, conn.Name, dbName, err)
		return nil, extStatus, true
	}

	if err != nil {
		logger.Errorf("Error executing probe %s on database %s/%s: %v",
			config.Name, conn.Name, dbName, err)
		return nil, extStatus, false
	}

	if len(metrics) > 0 {
		// Add database name to metrics
		for j := range metrics {
			metrics[j]["_database_name"] = dbName
		}
		return metrics, extStatus, true
	}

	return nil, extStatus, true
}

// databaseListQuery lists the databases the collector should visit on a
// monitored server. It runs on every collection cycle and, unlike the
// probe queries, does not pass through probes.WrapQuery, so it is tagged
// as Workbench-internal to keep it out of the server's Top Queries panel
// when monitoring queries are hidden. See sqlmarker.Tag for why the
// marker sits immediately after the leading keyword.
//
// Databases the monitoring user holds no CONNECT privilege on are
// filtered out here rather than attempted and failed: on RDS, rdsadmin
// allows connections according to pg_database but is refused by
// pg_hba.conf, and the same applies anywhere the monitoring user was
// never granted CONNECT.
var databaseListQuery = sqlmarker.Tag(`
		SELECT datname
		FROM pg_database
		WHERE datallowconn = true
		  AND NOT datistemplate
		  AND has_database_privilege(current_user, datname, 'CONNECT')
		ORDER BY datname
	`)

// getDatabaseList queries pg_database to get list of accessible databases
func (ps *ProbeScheduler) getDatabaseList(ctx context.Context, conn *pgxpool.Conn) ([]string, error) {
	rows, err := conn.Query(ctx, databaseListQuery)
	if err != nil {
		return nil, fmt.Errorf("failed to query pg_database: %w", err)
	}
	defer rows.Close()

	var databases []string
	for rows.Next() {
		var dbName string
		if err := rows.Scan(&dbName); err != nil {
			return nil, fmt.Errorf("failed to scan database name: %w", err)
		}
		databases = append(databases, dbName)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating database list: %w", err)
	}

	return databases, nil
}

// executeProbeForServerWide executes a server-wide probe and returns the
// collected metrics, whether the connection failed along with the message
// describing it, what the run learned about the probe's required
// extension, and whether the execution completed (see executedOK).
func (ps *ProbeScheduler) executeProbeForServerWide(ctx context.Context, probe probes.MetricsProbe, conn database.MonitoredConnection) ([]map[string]any, bool, string, extensionStatus, bool) {
	config := probe.GetConfig()
	var metrics []map[string]any
	extStatus := extensionUnknown

	// Check if context is already canceled
	if ctx.Err() != nil {
		logger.Errorf("Error getting connection for probe %s on %s: context already canceled",
			config.Name, conn.Name)
		return metrics, false, "", extStatus, false
	}

	// Get connection to the monitored server
	monitoredDB, err := ps.poolManager.GetConnection(ctx, conn, ps.serverSecret)
	if err != nil {
		// A "closed pool" error means another concurrent probe already
		// detected a real connection failure and called RemovePool. Do
		// not report this as a connection error; the original probe
		// already recorded the meaningful error message.
		if isClosedPoolError(err) {
			logger.Debugf("Skipping closed pool error for probe %s on %s (another probe already reported the connection failure)",
				config.Name, conn.Name)
			return metrics, false, "", extStatus, false
		}
		if errors.Is(err, database.ErrNoConnectionSlot) {
			logSlotWait(config.Name, conn.Name, ps.config.GetMonitoredPoolMaxWaitSeconds())
			return metrics, false, "", extStatus, false
		}

		// Check if this was a timeout/cancellation
		if ctx.Err() != nil {
			logger.Errorf("Error getting connection to %s for probe %s: timed out after %d seconds while waiting for a connection from the monitored connection pool: %v",
				conn.Name, config.Name, ps.config.GetMonitoredPoolMaxWaitSeconds(), err)
		} else {
			logger.Errorf("Error getting connection to monitored database %s for probe %s: %v",
				conn.Name, config.Name, err)
		}
		return metrics, true, database.StoredConnectionError, extStatus, false
	}

	// Detect and cache PostgreSQL version
	pgVersion, err := ps.poolManager.DetectAndCacheVersion(ctx, conn.ID, monitoredDB)
	if err != nil {
		logger.Debugf("Warning: failed to detect PostgreSQL version for %s: %v", conn.Name, err)
		pgVersion = 0 // Use 0 to indicate unknown version
	}

	// Execute probe
	metrics, err = probe.Execute(ctx, conn.Name, monitoredDB, pgVersion)

	// Return the connection immediately
	ps.poolManager.ReturnConnection(conn.ID, monitoredDB)

	extStatus = classifyProbeResult(metrics, err)

	if errors.Is(err, probes.ErrExtensionNotInstalled) {
		// Not a failure: the extension is not installed on this server,
		// and the scheduler records that separately.
		logger.Debugf("Probe %s skipped on %s: %v", config.Name, conn.Name, err)
		return nil, false, "", extStatus, true
	}

	if err != nil {
		// Check if this was a timeout during query execution
		if ctx.Err() != nil {
			logger.Errorf("Error executing probe %s on connection %s: query execution timed out after %d seconds",
				config.Name, conn.Name, ps.config.GetMonitoredPoolMaxWaitSeconds())
		} else {
			logger.Errorf("Error executing probe %s on connection %s: %v",
				config.Name, conn.Name, err)
		}
		return nil, false, "", extStatus, false
	}

	return metrics, false, "", extStatus, true
}

// storeMetrics stores collected metrics to the datastore and returns the
// number of metrics stored. It returns an error, already logged, when no
// datastore connection could be had or the probe's Store failed, so that
// the caller can tell a failed store from a run with nothing to store.
func (ps *ProbeScheduler) storeMetrics(ctx context.Context, probe probes.MetricsProbe, connectionID int, timestamp time.Time, metrics []map[string]any) (int, error) {
	config := probe.GetConfig()

	// Get datastore connection with configured timeout
	// Use a longer timeout here to allow probes to wait for a datastore connection
	// if the pool is temporarily exhausted during high load
	waitTimeout := time.Duration(ps.config.GetDatastorePoolMaxWaitSeconds()) * time.Second
	datastoreCtx, datastoreCancel := context.WithTimeout(context.Background(), waitTimeout)
	defer datastoreCancel()

	datastoreDB, err := ps.datastore.GetConnectionWithContext(datastoreCtx)
	if err != nil {
		// Check if this was a timeout
		if datastoreCtx.Err() != nil {
			logger.Errorf("Error storing metrics for probe %s: timed out after %d seconds while waiting for a connection from the datastore pool",
				config.Name, ps.config.GetDatastorePoolMaxWaitSeconds())
		} else {
			logger.Errorf("Error getting datastore connection for probe %s: %v", config.Name, err)
		}
		return 0, fmt.Errorf("get datastore connection for probe %s: %w", config.Name, err)
	}
	defer ps.datastore.ReturnConnection(datastoreDB)

	// Store metrics
	err = probe.Store(ctx, datastoreDB, connectionID, timestamp, metrics)
	if err != nil {
		logger.Errorf("Error storing metrics for probe %s: %v", config.Name, err)
		return 0, fmt.Errorf("store metrics for probe %s: %w", config.Name, err)
	}

	return len(metrics), nil
}

// createProbe creates a probe instance based on the configuration
func (ps *ProbeScheduler) createProbe(config *probes.ProbeConfig) probes.MetricsProbe {
	// Create probe instance based on probe name
	switch config.Name {
	// Server-wide probes
	case probes.ProbeNamePgStatActivity:
		return probes.NewPgStatActivityProbe(config)
	case probes.ProbeNamePgStatReplication:
		return probes.NewPgStatReplicationProbe(config)
	case probes.ProbeNamePgReplicationSlots:
		return probes.NewPgReplicationSlotsProbe(config)
	case probes.ProbeNamePgStatRecoveryPrefetch:
		return probes.NewPgStatRecoveryPrefetchProbe(config)
	case probes.ProbeNamePgStatSubscription:
		return probes.NewPgStatSubscriptionProbe(config)
	case probes.ProbeNamePgStatConnectionSecurity:
		return probes.NewPgStatConnectionSecurityProbe(config)
	case probes.ProbeNamePgStatIO:
		return probes.NewPgStatIOProbe(config)
	case probes.ProbeNamePgStatCheckpointer:
		return probes.NewPgStatCheckpointerProbe(config)
	case probes.ProbeNamePgStatWAL:
		return probes.NewPgStatWalProbe(config)
	case probes.ProbeNamePgSettings:
		return probes.NewPgSettingsProbe(config)
	case probes.ProbeNamePgHbaFileRules:
		return probes.NewPgHbaFileRulesProbe(config)
	case probes.ProbeNamePgIdentFileMappings:
		return probes.NewPgIdentFileMappingsProbe(config)
	case probes.ProbeNamePgServerInfo:
		return probes.NewPgServerInfoProbe(config)
	case probes.ProbeNamePgNodeRole:
		return probes.NewPgNodeRoleProbe(config)
	case probes.ProbeNamePgConnectivity:
		return probes.NewPgConnectivityProbe(config)
	case probes.ProbeNamePgDatabase:
		return probes.NewPgDatabaseProbe(config)
	// Database-scoped probes
	case probes.ProbeNamePgStatDatabase:
		return probes.NewPgStatDatabaseProbe(config)
	case probes.ProbeNamePgStatDatabaseConflicts:
		return probes.NewPgStatDatabaseConflictsProbe(config)
	case probes.ProbeNamePgStatAllTables:
		return probes.NewPgStatAllTablesProbe(config)
	case probes.ProbeNamePgStatAllIndexes:
		return probes.NewPgStatAllIndexesProbe(config)
	case probes.ProbeNamePgStatioAllSequences:
		return probes.NewPgStatioAllSequencesProbe(config)
	case probes.ProbeNamePgStatUserFunctions:
		return probes.NewPgStatUserFunctionsProbe(config)
	case probes.ProbeNamePgStatStatements:
		return probes.NewPgStatStatementsProbe(config)
	case probes.ProbeNamePgExtension:
		return probes.NewPgExtensionProbe(config)
	case probes.ProbeNameSpockExceptionLog:
		return probes.NewSpockExceptionLogProbe(config)
	case probes.ProbeNameSpockResolutions:
		return probes.NewSpockResolutionsProbe(config)
	// System Stats Extension probes (server-scoped)
	case probes.ProbeNamePgSysOsInfo:
		return probes.NewPgSysOsInfoProbe(config)
	case probes.ProbeNamePgSysCPUInfo:
		return probes.NewPgSysCPUInfoProbe(config)
	case probes.ProbeNamePgSysCPUUsageInfo:
		return probes.NewPgSysCPUUsageInfoProbe(config)
	case probes.ProbeNamePgSysMemoryInfo:
		return probes.NewPgSysMemoryInfoProbe(config)
	case probes.ProbeNamePgSysIoAnalysisInfo:
		return probes.NewPgSysIoAnalysisInfoProbe(config)
	case probes.ProbeNamePgSysDiskInfo:
		return probes.NewPgSysDiskInfoProbe(config)
	case probes.ProbeNamePgSysLoadAvgInfo:
		return probes.NewPgSysLoadAvgInfoProbe(config)
	case probes.ProbeNamePgSysProcessInfo:
		return probes.NewPgSysProcessInfoProbe(config)
	case probes.ProbeNamePgSysNetworkInfo:
		return probes.NewPgSysNetworkInfoProbe(config)
	case probes.ProbeNamePgSysCPUMemoryByProcess:
		return probes.NewPgSysCPUMemoryByProcessProbe(config)
	default:
		logger.Errorf("Warning: unknown probe type: %s", config.Name)
		return nil
	}
}

// Stop stops the probe scheduler
func (ps *ProbeScheduler) Stop() {
	logger.Startup("Stopping probe scheduler...")
	// Stop config reloader
	if ps.configReloader != nil {
		ps.configReloader.Stop()
	}
	// Cancel the context to interrupt any pending operations
	ps.cancel()
	// Close the shutdown channel to signal goroutines
	close(ps.shutdownChan)
	// Drop failed-connect writes still waiting on their timers; the next
	// start probes those servers again.
	ps.pendingFailuresMutex.Lock()
	for connectionID := range ps.pendingFailures {
		ps.dropPendingFailure(connectionID)
	}
	ps.pendingFailuresMutex.Unlock()
	// Wait for all goroutines to finish
	ps.wg.Wait()
	logger.Startup("Probe scheduler stopped")
}
