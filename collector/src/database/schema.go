/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package database

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/pkg/logger"
	"github.com/pgedge/ai-workbench/pkg/pgsettings"
	"github.com/pgedge/ai-workbench/pkg/redact"
	"github.com/pgedge/ai-workbench/pkg/rollback"
	"github.com/pgedge/ai-workbench/pkg/sqlredact"
)

// Migration represents a database schema migration
type Migration struct {
	Version     int
	Description string
	Up          func(pgx.Tx) error
}

// SchemaManager handles database schema migrations
type SchemaManager struct {
	migrations []Migration

	// useColdFrontForMetrics creates the metrics.* tables through pgEdge
	// ColdFront instead of as partitioned PostgreSQL tables; see
	// WithColdFrontMetrics. The migrations read it when they run.
	useColdFrontForMetrics bool
}

// addConstraintIfMissing emits an idempotent ALTER TABLE ... ADD CONSTRAINT
// block. PostgreSQL has no ALTER TABLE ... ADD CONSTRAINT IF NOT EXISTS,
// so the migration must guard the call by checking pg_constraint first;
// otherwise a re-run against a partially populated database (typical
// recovery scenario) aborts the surrounding transaction with
// duplicate_object and poisons every subsequent statement with
// SQLSTATE 25P02 ("current transaction is aborted ...").
//
// The check is on conrelid + conname so a constraint with the same name
// on a different table never masks a missing constraint here. The fully
// qualified table name (e.g. metrics.pg_stat_database) is resolved via
// regclass so callers pass the same identifier the surrounding DDL uses.
//
// The DROP CONSTRAINT IF EXISTS / ADD CONSTRAINT shortcut was rejected
// deliberately: it briefly removes the foreign key, and any concurrent
// writer would see a window with the parent unenforced. The DO block
// below leaves an existing constraint completely untouched.
//
// The inner BEGIN ... EXCEPTION WHEN duplicate_object block is the
// recommended PostgreSQL pattern for closing the TOCTOU race between
// the pg_constraint pre-check and the ALTER TABLE: two concurrent
// sessions could both pass the NOT EXISTS check before either
// acquires the table lock, and the loser would otherwise abort with
// SQLSTATE 42710. Catching the duplicate_object inside the DO block
// turns that race into a no-op. The pre-check is kept because it
// avoids touching the table at all on re-runs, which is the common
// case.
func addConstraintIfMissing(ctx context.Context, tx pgx.Tx, table, name, definition string) error {
	stmt := fmt.Sprintf(`
		DO $$
		BEGIN
			IF NOT EXISTS (
				SELECT 1 FROM pg_constraint
				WHERE conname = %s
				  AND conrelid = %s::regclass
			) THEN
				BEGIN
					ALTER TABLE %s
						ADD CONSTRAINT %s %s;
				EXCEPTION
					WHEN duplicate_object THEN
						NULL;
				END;
			END IF;
		END
		$$;
	`,
		quoteSQLLiteral(name),
		quoteSQLLiteral(table),
		table,
		name,
		definition,
	)
	if _, err := tx.Exec(ctx, stmt); err != nil {
		return fmt.Errorf(
			"failed to add constraint %s on %s: %w", name, table, err)
	}
	return nil
}

// quoteSQLLiteral escapes a Go string for safe inclusion as a single-
// quoted SQL string literal. Used by addConstraintIfMissing for the
// catalog lookup; the table identifier itself is interpolated unquoted
// because it must be a real PostgreSQL identifier. All callers in this
// file pass static literals, so this is defensive rather than load-
// bearing, but the helper still escapes single quotes correctly.
func quoteSQLLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// NewSchemaManager creates a new schema manager. Without options the
// metrics.* tables are partitioned PostgreSQL tables; pass
// WithColdFrontMetrics(true) to create them through pgEdge ColdFront.
// The options are variadic so that callers which only need the default
// schema, such as the server's integration tests, are unaffected.
func NewSchemaManager(opts ...SchemaManagerOption) *SchemaManager {
	sm := &SchemaManager{
		migrations: []Migration{},
	}
	for _, opt := range opts {
		opt(sm)
	}
	sm.registerMigrations()
	return sm
}

// LatestVersion returns the highest migration version registered with
// the schema manager. It reflects the newest schema the collector will
// converge to once NewDatastore() has applied every pending migration,
// so callers that need "the version the collector will end up at" can
// read it without a live database connection or a running migration.
//
// The value is derived from the registered migrations, so it stays
// correct automatically as new migrations are added; nothing needs to
// track the count separately. It returns 0 when no migrations are
// registered, which never happens for a SchemaManager built by
// NewSchemaManager but keeps the helper safe for a zero-value receiver.
func (sm *SchemaManager) LatestVersion() int {
	latest := 0
	for _, m := range sm.migrations {
		if m.Version > latest {
			latest = m.Version
		}
	}
	return latest
}

// registerMigrations registers all available migrations
func (sm *SchemaManager) registerMigrations() {
	// Consolidated Migration #1
	// This migration consolidates all previous migrations into a single migration.
	// It creates the complete schema from scratch with:
	// - All tables with proper TIMESTAMPTZ columns
	// - Standardized indexes on all metrics tables
	// - All seed data for probe configs and alert rules

	sm.migrations = append(sm.migrations, Migration{
		Version:     1,
		Description: "Complete schema with all tables, indexes, and seed data",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			// =====================================================================
			// PART 1: Core Infrastructure Tables
			// =====================================================================

			// Create schema_version table
			_, err := tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS schema_version (
					version INTEGER PRIMARY KEY,
					description TEXT NOT NULL,
					applied_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
				);

				COMMENT ON TABLE schema_version IS
					'Tracks applied schema migrations for version control';
				COMMENT ON COLUMN schema_version.version IS
					'Migration version number, used as primary key';
				COMMENT ON COLUMN schema_version.description IS
					'Human-readable description of what the migration does';
				COMMENT ON COLUMN schema_version.applied_at IS
					'Timestamp when the migration was applied';
			`)
			if err != nil {
				return fmt.Errorf("failed to create schema_version table: %w", err)
			}

			// Create connections table
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS connections (
					id SERIAL PRIMARY KEY,
					owner_username VARCHAR(255),
					owner_token VARCHAR(255),
					is_shared BOOLEAN NOT NULL DEFAULT FALSE,
					is_monitored BOOLEAN NOT NULL DEFAULT FALSE,
					enabled BOOLEAN NOT NULL DEFAULT TRUE,
					name VARCHAR(255) NOT NULL,
					host VARCHAR(255) NOT NULL,
					hostaddr VARCHAR(255),
					port INTEGER NOT NULL DEFAULT 5432,
					database_name VARCHAR(255) NOT NULL,
					username VARCHAR(255) NOT NULL,
					password_encrypted TEXT,
					sslmode VARCHAR(50),
					sslcert TEXT,
					sslkey TEXT,
					sslrootcert TEXT,
					cluster_id INTEGER,
					role VARCHAR(50) DEFAULT 'primary',
					connection_error TEXT,
					description TEXT DEFAULT '',
					membership_source VARCHAR(20) NOT NULL DEFAULT 'auto',
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					CONSTRAINT chk_owner CHECK (
						(owner_username IS NOT NULL AND owner_token IS NULL) OR
						(owner_username IS NULL AND owner_token IS NOT NULL)
					),
					CONSTRAINT chk_port CHECK (port > 0 AND port <= 65535)
				);

				COMMENT ON TABLE connections IS
					'PostgreSQL server connections that can be monitored by the collector';
				COMMENT ON COLUMN connections.id IS
					'Unique identifier for the connection';
				COMMENT ON COLUMN connections.owner_username IS
					'Username of the user who owns this connection (mutually exclusive with owner_token)';
				COMMENT ON COLUMN connections.owner_token IS
					'Service token that owns this connection (mutually exclusive with owner_username)';
				COMMENT ON COLUMN connections.is_shared IS
					'Whether the connection is shared among users or private';
				COMMENT ON COLUMN connections.is_monitored IS
					'Whether this connection is actively being monitored';
				COMMENT ON COLUMN connections.enabled IS
					'Whether this connection is enabled for alerting';
				COMMENT ON COLUMN connections.name IS
					'User-friendly name for the connection';
				COMMENT ON COLUMN connections.host IS
					'Hostname or IP address of the PostgreSQL server';
				COMMENT ON COLUMN connections.hostaddr IS
					'IP address to bypass DNS lookup (optional)';
				COMMENT ON COLUMN connections.port IS
					'Port number for PostgreSQL connection (default 5432)';
				COMMENT ON COLUMN connections.database_name IS
					'Maintenance database name for initial connection';
				COMMENT ON COLUMN connections.username IS
					'Username for PostgreSQL authentication';
				COMMENT ON COLUMN connections.password_encrypted IS
					'Encrypted password for authentication';
				COMMENT ON COLUMN connections.sslmode IS
					'SSL mode (disable, allow, prefer, require, verify-ca, verify-full)';
				COMMENT ON COLUMN connections.sslcert IS
					'Path to client SSL certificate';
				COMMENT ON COLUMN connections.sslkey IS
					'Path to client SSL key';
				COMMENT ON COLUMN connections.sslrootcert IS
					'Path to root SSL certificate';
				COMMENT ON COLUMN connections.cluster_id IS
					'Reference to the cluster this connection belongs to (NULL if unassigned)';
				COMMENT ON COLUMN connections.role IS
					'Role of the server in the cluster (primary, replica, standby, etc.)';
				COMMENT ON COLUMN connections.connection_error IS
					'Last connection error message, NULL when connection is healthy';
				COMMENT ON COLUMN connections.description IS
					'User-provided description';
				COMMENT ON COLUMN connections.membership_source IS
					'How the connection was assigned to its cluster: auto (by auto-detection) or manual (by a user)';
				COMMENT ON COLUMN connections.created_at IS
					'Timestamp when the connection was created';
				COMMENT ON COLUMN connections.updated_at IS
					'Timestamp when the connection was last updated';
				COMMENT ON CONSTRAINT chk_owner ON connections IS
					'Ensures exactly one of owner_username or owner_token is set';
				COMMENT ON CONSTRAINT chk_port ON connections IS
					'Ensures port is in valid range (1-65535)';

				CREATE INDEX IF NOT EXISTS idx_connections_name ON connections(name);
				CREATE INDEX IF NOT EXISTS idx_connections_owner_username ON connections(owner_username);
				CREATE INDEX IF NOT EXISTS idx_connections_owner_token ON connections(owner_token);
				CREATE INDEX IF NOT EXISTS idx_connections_is_monitored ON connections(is_monitored) WHERE is_monitored = TRUE;
				CREATE INDEX IF NOT EXISTS idx_connections_cluster_id ON connections(cluster_id);

				COMMENT ON INDEX idx_connections_name IS
					'Index for fast lookup of connections by name';
				COMMENT ON INDEX idx_connections_owner_username IS
					'Index for fast lookup of connections by owner username';
				COMMENT ON INDEX idx_connections_owner_token IS
					'Index for fast lookup of connections by owner token';
				COMMENT ON INDEX idx_connections_is_monitored IS
					'Partial index for efficiently finding actively monitored connections';
			`)
			if err != nil {
				return fmt.Errorf("failed to create connections table: %w", err)
			}

			// Create cluster_groups table
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS cluster_groups (
					id SERIAL PRIMARY KEY,
					owner_username VARCHAR(255),
					owner_token VARCHAR(255),
					is_shared BOOLEAN NOT NULL DEFAULT TRUE,
					is_default BOOLEAN NOT NULL DEFAULT FALSE,
					auto_group_key VARCHAR(255) UNIQUE,
					name VARCHAR(255) NOT NULL,
					description TEXT,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					CONSTRAINT cluster_groups_name_unique UNIQUE (name)
				);

				COMMENT ON TABLE cluster_groups IS
					'Groups for organizing database clusters hierarchically';
				COMMENT ON COLUMN cluster_groups.id IS
					'Unique identifier for the cluster group';
				COMMENT ON COLUMN cluster_groups.owner_username IS
					'Username of the user who owns this cluster group';
				COMMENT ON COLUMN cluster_groups.owner_token IS
					'Token that owns this cluster group (alternative to user ownership)';
				COMMENT ON COLUMN cluster_groups.is_shared IS
					'Whether this group is shared with all users (default true)';
				COMMENT ON COLUMN cluster_groups.is_default IS
					'Whether this is the default group for ungrouped servers/clusters (only one allowed)';
				COMMENT ON COLUMN cluster_groups.auto_group_key IS
					'Key linking to auto-detected group (e.g., auto for the default Servers/Clusters group)';
				COMMENT ON COLUMN cluster_groups.name IS
					'User-friendly name for the cluster group';
				COMMENT ON COLUMN cluster_groups.description IS
					'Optional description of the cluster group';
				COMMENT ON COLUMN cluster_groups.created_at IS
					'Timestamp when the cluster group was created';
				COMMENT ON COLUMN cluster_groups.updated_at IS
					'Timestamp when the cluster group was last updated';

				CREATE INDEX IF NOT EXISTS idx_cluster_groups_name ON cluster_groups(name);
				CREATE UNIQUE INDEX IF NOT EXISTS idx_cluster_groups_is_default
					ON cluster_groups (is_default) WHERE is_default = TRUE;

				-- Insert the default group
				INSERT INTO cluster_groups (name, description, is_shared, is_default)
				VALUES ('Servers/Clusters', 'Default group for all servers and clusters', TRUE, TRUE)
				ON CONFLICT DO NOTHING;
			`)
			if err != nil {
				return fmt.Errorf("failed to create cluster_groups table: %w", err)
			}

			// Create clusters table
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS clusters (
					id SERIAL PRIMARY KEY,
					group_id INTEGER REFERENCES cluster_groups(id) ON DELETE CASCADE,
					auto_cluster_key VARCHAR(255) UNIQUE,
					name VARCHAR(255) NOT NULL,
					description TEXT,
					replication_type VARCHAR(50),
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					CONSTRAINT clusters_group_name_unique UNIQUE (group_id, name)
				);

				COMMENT ON TABLE clusters IS
					'Database clusters that contain one or more server connections';
				COMMENT ON COLUMN clusters.id IS
					'Unique identifier for the cluster';
				COMMENT ON COLUMN clusters.group_id IS
					'Reference to the parent cluster group';
				COMMENT ON COLUMN clusters.auto_cluster_key IS
					'Key linking to auto-detected cluster (format: type:id, e.g., binary:123, spock:pg17)';
				COMMENT ON COLUMN clusters.name IS
					'User-friendly name for the cluster';
				COMMENT ON COLUMN clusters.description IS
					'Optional description of the cluster';
				COMMENT ON COLUMN clusters.created_at IS
					'Timestamp when the cluster was created';
				COMMENT ON COLUMN clusters.updated_at IS
					'Timestamp when the cluster was last updated';

				CREATE INDEX IF NOT EXISTS idx_clusters_group_id ON clusters(group_id);
				CREATE INDEX IF NOT EXISTS idx_clusters_name ON clusters(name);
			`)
			if err != nil {
				return fmt.Errorf("failed to create clusters table: %w", err)
			}

			// Add foreign key from connections to clusters.
			// Guarded with addConstraintIfMissing so a partial-state
			// re-run does not raise duplicate_object and abort the
			// migration transaction.
			if err := addConstraintIfMissing(ctx, tx,
				"connections",
				"fk_connections_cluster_id",
				"FOREIGN KEY (cluster_id) REFERENCES clusters(id) ON DELETE SET NULL",
			); err != nil {
				return err
			}

			// Create probe_configs table
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS probe_configs (
					id INTEGER GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
					connection_id INTEGER,
					is_enabled BOOLEAN NOT NULL DEFAULT TRUE,
					name TEXT NOT NULL,
					description TEXT NOT NULL,
					collection_interval_seconds INTEGER NOT NULL DEFAULT 60,
					retention_days INTEGER NOT NULL DEFAULT 28,
					scope TEXT NOT NULL DEFAULT 'global',
					group_id INTEGER REFERENCES cluster_groups(id) ON DELETE CASCADE,
					cluster_id INTEGER REFERENCES clusters(id) ON DELETE CASCADE,
					user_modified BOOLEAN NOT NULL DEFAULT FALSE,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					CONSTRAINT chk_name_not_empty CHECK (name <> ''),
					CONSTRAINT chk_collection_interval_positive CHECK (collection_interval_seconds > 0),
					CONSTRAINT chk_retention_days_positive CHECK (retention_days > 0),
					CONSTRAINT probe_configs_scope_check
						CHECK (scope IN ('global', 'group', 'cluster', 'server')),
					CONSTRAINT probe_configs_scope_ids_check CHECK (
						(scope = 'global' AND connection_id IS NULL AND group_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'group' AND group_id IS NOT NULL AND connection_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'cluster' AND cluster_id IS NOT NULL AND connection_id IS NULL AND group_id IS NULL)
						OR (scope = 'server' AND connection_id IS NOT NULL AND group_id IS NULL AND cluster_id IS NULL)
					)
				);

				COMMENT ON TABLE probe_configs IS
					'Configuration for monitoring probes';
				COMMENT ON COLUMN probe_configs.id IS
					'Unique identifier for the probe configuration';
				COMMENT ON COLUMN probe_configs.connection_id IS
					'Connection ID for per-server configuration. NULL means global default.';
				COMMENT ON COLUMN probe_configs.is_enabled IS
					'Whether the probe is currently enabled';
				COMMENT ON COLUMN probe_configs.name IS
					'Unique name of the probe';
				COMMENT ON COLUMN probe_configs.description IS
					'Description of what the probe monitors';
				COMMENT ON COLUMN probe_configs.collection_interval_seconds IS
					'How often to run the probe (in seconds)';
				COMMENT ON COLUMN probe_configs.retention_days IS
					'How long to keep collected data (in days)';
				COMMENT ON COLUMN probe_configs.scope IS
					'Configuration scope level: global, group, cluster, or server';
				COMMENT ON COLUMN probe_configs.group_id IS
					'Cluster group targeted when scope is group';
				COMMENT ON COLUMN probe_configs.cluster_id IS
					'Cluster targeted when scope is cluster';
				COMMENT ON COLUMN probe_configs.user_modified IS
					'Whether this config was explicitly modified by a user via the UI';
				COMMENT ON COLUMN probe_configs.created_at IS
					'When the probe configuration was created';
				COMMENT ON COLUMN probe_configs.updated_at IS
					'When the probe configuration was last updated';
				COMMENT ON CONSTRAINT chk_name_not_empty ON probe_configs IS
					'Probe name must not be empty';
				COMMENT ON CONSTRAINT chk_collection_interval_positive ON probe_configs IS
					'Collection interval must be positive';
				COMMENT ON CONSTRAINT chk_retention_days_positive ON probe_configs IS
					'Retention days must be positive';

				CREATE INDEX IF NOT EXISTS idx_probe_configs_enabled ON probe_configs(is_enabled);
				CREATE UNIQUE INDEX IF NOT EXISTS idx_probe_configs_unique_global
					ON probe_configs(name) WHERE scope = 'global';
				CREATE UNIQUE INDEX IF NOT EXISTS idx_probe_configs_unique_server
					ON probe_configs(name, connection_id) WHERE scope = 'server';
				CREATE UNIQUE INDEX IF NOT EXISTS idx_probe_configs_unique_cluster
					ON probe_configs(name, cluster_id) WHERE scope = 'cluster';
				CREATE UNIQUE INDEX IF NOT EXISTS idx_probe_configs_unique_group
					ON probe_configs(name, group_id) WHERE scope = 'group';
				CREATE INDEX IF NOT EXISTS idx_probe_configs_group_id ON probe_configs(group_id);
				CREATE INDEX IF NOT EXISTS idx_probe_configs_cluster_id ON probe_configs(cluster_id);

				COMMENT ON INDEX idx_probe_configs_enabled IS
					'Index for efficiently finding enabled probes';
			`)
			if err != nil {
				return fmt.Errorf("failed to create probe_configs table: %w", err)
			}

			// Idempotent FK so partial-state re-runs do not raise
			// duplicate_object on the connection_id reference.
			if err := addConstraintIfMissing(ctx, tx,
				"probe_configs",
				"probe_configs_connection_id_fkey",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// Insert default global probe configurations
			_, err = tx.Exec(ctx, `
				INSERT INTO probe_configs (connection_id, is_enabled, name, description, collection_interval_seconds, retention_days)
				VALUES
					-- Server-scoped probes
					(NULL, TRUE, 'pg_stat_activity', 'Monitors current database activity and backend processes', 60, 7),
					(NULL, TRUE, 'pg_stat_replication', 'Monitors replication status and lag (includes WAL receiver)', 30, 7),
					(NULL, TRUE, 'pg_replication_slots', 'Monitors replication slot WAL retention and statistics', 300, 7),
					(NULL, TRUE, 'pg_stat_recovery_prefetch', 'Monitors recovery prefetch statistics', 600, 7),
					(NULL, TRUE, 'pg_stat_subscription', 'Monitors logical replication subscription status and statistics', 300, 7),
					(NULL, TRUE, 'pg_stat_connection_security', 'Monitors connection security (SSL and GSSAPI)', 300, 7),
					(NULL, TRUE, 'pg_stat_io', 'Monitors I/O statistics by backend type', 900, 7),
					(NULL, TRUE, 'pg_stat_checkpointer', 'Monitors checkpoint and background writer statistics', 600, 7),
					(NULL, TRUE, 'pg_stat_wal', 'Monitors WAL generation and archiver statistics', 600, 7),
					(NULL, TRUE, 'pg_database', 'Monitors database catalog including transaction ID wraparound metrics', 300, 7),
					-- Database-scoped probes
					(NULL, TRUE, 'pg_stat_database', 'Monitors database-wide statistics', 300, 7),
					(NULL, TRUE, 'pg_stat_database_conflicts', 'Monitors database conflicts during recovery', 300, 7),
					(NULL, TRUE, 'pg_stat_all_tables', 'Monitors table access and I/O statistics', 300, 7),
					(NULL, TRUE, 'pg_stat_all_indexes', 'Monitors index access and I/O statistics', 300, 7),
					(NULL, TRUE, 'pg_statio_all_sequences', 'Monitors sequence I/O statistics', 300, 7),
					(NULL, TRUE, 'pg_stat_user_functions', 'Monitors user-defined function statistics', 300, 7),
					(NULL, TRUE, 'pg_stat_statements', 'Monitors SQL statement execution statistics', 300, 7),
					-- Configuration probes (change-tracked)
					(NULL, TRUE, 'pg_settings', 'Monitors PostgreSQL configuration settings (change-tracked)', 3600, 365),
					(NULL, TRUE, 'pg_hba_file_rules', 'Monitors pg_hba.conf authentication rules (change-tracked)', 3600, 365),
					(NULL, TRUE, 'pg_ident_file_mappings', 'Monitors pg_ident.conf user mappings (change-tracked)', 3600, 365),
					(NULL, TRUE, 'pg_server_info', 'Server identification and configuration (change-tracked)', 3600, 365),
					(NULL, TRUE, 'pg_node_role', 'Node role detection for cluster topology', 300, 30),
					(NULL, TRUE, 'pg_extension', 'Monitors installed PostgreSQL extensions and versions', 3600, 30),
					-- System Stats Extension probes
					(NULL, TRUE, 'pg_sys_os_info', 'Monitors operating system information', 600, 7),
					(NULL, TRUE, 'pg_sys_cpu_info', 'Monitors CPU information and configuration', 600, 7),
					(NULL, TRUE, 'pg_sys_cpu_usage_info', 'Monitors CPU usage statistics', 600, 7),
					(NULL, TRUE, 'pg_sys_memory_info', 'Monitors memory usage statistics', 600, 7),
					(NULL, TRUE, 'pg_sys_io_analysis_info', 'Monitors I/O analysis statistics', 600, 7),
					(NULL, TRUE, 'pg_sys_disk_info', 'Monitors disk information and usage', 600, 7),
					(NULL, TRUE, 'pg_sys_load_avg_info', 'Monitors system load averages', 600, 7),
					(NULL, TRUE, 'pg_sys_process_info', 'Monitors process information', 600, 7),
					(NULL, TRUE, 'pg_sys_network_info', 'Monitors network statistics', 600, 7),
					(NULL, TRUE, 'pg_sys_cpu_memory_by_process', 'Monitors CPU and memory usage by process', 600, 7),
					-- Connectivity probe
					(NULL, TRUE, 'pg_connectivity', 'Monitors database connectivity and response time', 30, 7)
				ON CONFLICT DO NOTHING;
			`)
			if err != nil {
				return fmt.Errorf("failed to insert default probe configurations: %w", err)
			}

			// Create metrics schema
			_, err = tx.Exec(ctx, `
				CREATE SCHEMA IF NOT EXISTS metrics;
				COMMENT ON SCHEMA metrics IS
					'Schema for storing monitoring probe metrics data';
			`)
			if err != nil {
				return fmt.Errorf("failed to create metrics schema: %w", err)
			}

			// =====================================================================
			// PART 2: Metrics Tables - PostgreSQL Statistics
			// =====================================================================

			// metrics.pg_stat_activity
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_activity", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_activity (
					connection_id INTEGER NOT NULL,
					pid INTEGER NOT NULL,
					datid OID,
					datname TEXT,
					usesysid OID,
					usename TEXT,
					state TEXT,
					application_name TEXT,
					client_addr INET,
					client_hostname TEXT,
					client_port INTEGER,
					leader_pid INTEGER,
					wait_event_type TEXT,
					wait_event TEXT,
					backend_type TEXT,
					backend_xid TEXT,
					backend_xmin TEXT,
					query TEXT,
					backend_start TIMESTAMPTZ,
					xact_start TIMESTAMPTZ,
					query_start TIMESTAMPTZ,
					state_change TIMESTAMPTZ,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, pid)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_activity IS
					'Metrics collected from pg_stat_activity view, showing current server activity';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_activity_conn_time
					ON metrics.pg_stat_activity(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_activity table: %w", err)
			}

			// metrics.pg_stat_all_tables (consolidated with pg_statio_all_tables)
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_all_tables", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_all_tables (
					connection_id INTEGER NOT NULL,
					database_name TEXT NOT NULL,
					schemaname TEXT NOT NULL,
					relname TEXT NOT NULL,
					seq_scan BIGINT,
					seq_tup_read BIGINT,
					idx_scan BIGINT,
					idx_tup_fetch BIGINT,
					n_tup_ins BIGINT,
					n_tup_upd BIGINT,
					n_tup_del BIGINT,
					n_tup_hot_upd BIGINT,
					n_live_tup BIGINT,
					n_dead_tup BIGINT,
					n_mod_since_analyze BIGINT,
					vacuum_count BIGINT,
					autovacuum_count BIGINT,
					analyze_count BIGINT,
					autoanalyze_count BIGINT,
					heap_blks_read BIGINT,
					heap_blks_hit BIGINT,
					idx_blks_read BIGINT,
					idx_blks_hit BIGINT,
					toast_blks_read BIGINT,
					toast_blks_hit BIGINT,
					tidx_blks_read BIGINT,
					tidx_blks_hit BIGINT,
					last_vacuum TIMESTAMPTZ,
					last_autovacuum TIMESTAMPTZ,
					last_analyze TIMESTAMPTZ,
					last_autoanalyze TIMESTAMPTZ,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, database_name, collected_at, schemaname, relname)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_all_tables IS
					'Table-level access and I/O statistics per database';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_all_tables_conn_time
					ON metrics.pg_stat_all_tables(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_stat_all_tables_conn_db_time
					ON metrics.pg_stat_all_tables(connection_id, database_name, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_stat_all_tables_object
					ON metrics.pg_stat_all_tables(connection_id, database_name, schemaname, relname, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_all_tables table: %w", err)
			}

			// metrics.pg_stat_all_indexes (consolidated with pg_statio_all_indexes)
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_all_indexes", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_all_indexes (
					connection_id INTEGER NOT NULL,
					database_name VARCHAR(255) NOT NULL,
					indexrelid OID NOT NULL,
					relid OID,
					schemaname TEXT,
					relname TEXT,
					indexrelname TEXT,
					idx_scan BIGINT,
					idx_tup_read BIGINT,
					idx_tup_fetch BIGINT,
					idx_blks_read BIGINT,
					idx_blks_hit BIGINT,
					last_idx_scan TIMESTAMPTZ,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, database_name, indexrelid)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_all_indexes IS
					'Index access and I/O statistics for all databases';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_all_indexes_conn_time
					ON metrics.pg_stat_all_indexes(connection_id, collected_at DESC);
				-- idx_pg_stat_all_indexes_conn_db_time was previously created here
				-- but was redundant with idx_pg_stat_all_indexes_object (which leads
				-- with the same columns) and the composite primary key. Migration
				-- #4 drops it; fresh installs skip the creation.
				CREATE INDEX IF NOT EXISTS idx_pg_stat_all_indexes_object
					ON metrics.pg_stat_all_indexes(connection_id, database_name, schemaname, indexrelname, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_all_indexes table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_stat_all_indexes",
				"fk_pg_stat_all_indexes_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_stat_statements
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_statements", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_statements (
					connection_id INTEGER NOT NULL,
					database_name TEXT NOT NULL,
					userid OID NOT NULL,
					dbid OID NOT NULL,
					queryid BIGINT NOT NULL,
					toplevel BOOLEAN NOT NULL DEFAULT TRUE,
					query TEXT,
					calls BIGINT,
					rows BIGINT,
					total_exec_time DOUBLE PRECISION,
					mean_exec_time DOUBLE PRECISION,
					min_exec_time DOUBLE PRECISION,
					max_exec_time DOUBLE PRECISION,
					stddev_exec_time DOUBLE PRECISION,
					shared_blks_hit BIGINT,
					shared_blks_read BIGINT,
					shared_blks_dirtied BIGINT,
					shared_blks_written BIGINT,
					local_blks_hit BIGINT,
					local_blks_read BIGINT,
					local_blks_dirtied BIGINT,
					local_blks_written BIGINT,
					temp_blks_read BIGINT,
					temp_blks_written BIGINT,
					shared_blk_read_time DOUBLE PRECISION,
					shared_blk_write_time DOUBLE PRECISION,
					local_blk_read_time DOUBLE PRECISION,
					local_blk_write_time DOUBLE PRECISION,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, database_name, collected_at, queryid, userid, dbid, toplevel)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_statements IS
					'Metrics collected from pg_stat_statements extension, showing query execution statistics per database';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_statements_conn_time
					ON metrics.pg_stat_statements(connection_id, collected_at DESC);
				-- idx_pg_stat_statements_conn_db_time was previously created here
				-- but was redundant with idx_pg_stat_statements_object (which leads
				-- with the same columns) and the composite primary key. Migration
				-- #4 drops it; fresh installs skip the creation.
				CREATE INDEX IF NOT EXISTS idx_pg_stat_statements_object
					ON metrics.pg_stat_statements(connection_id, database_name, queryid, collected_at DESC);
				-- Serves the windowed delta aggregation behind
				-- /api/v1/metrics/top-queries; migration #15 adds it to
				-- installations created before it existed and carries the
				-- reasoning behind the column order.
				CREATE INDEX IF NOT EXISTS idx_pg_stat_statements_identity_time
					ON metrics.pg_stat_statements(connection_id, queryid, userid, dbid,
						toplevel, collected_at, database_name)
					INCLUDE (calls, total_exec_time, rows, shared_blks_hit,
						shared_blks_read, min_exec_time, max_exec_time);

				COMMENT ON INDEX metrics.idx_pg_stat_statements_identity_time IS
					'Covers the windowed delta aggregation behind /api/v1/metrics/top-queries. The key columns are the statement identity that pg_stat_statements counters are cumulative within (queryid, userid, dbid, toplevel), then collected_at, then database_name: that is the order the aggregation needs both to keep one copy of a counter sampled through several databases and to LAG over each identity, so it reads the rows already sorted instead of sorting them. The INCLUDE columns are every counter the aggregation reads, which makes the scan index-only; the query text is deliberately excluded because it would roughly triple the size of the index.';
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_statements table: %w", err)
			}

			// metrics.pg_stat_database
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_database", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_database (
					connection_id INTEGER NOT NULL,
					database_name VARCHAR(255) NOT NULL,
					datid OID,
					datname TEXT,
					numbackends INTEGER,
					xact_commit BIGINT,
					xact_rollback BIGINT,
					blks_read BIGINT,
					blks_hit BIGINT,
					tup_returned BIGINT,
					tup_fetched BIGINT,
					tup_inserted BIGINT,
					tup_updated BIGINT,
					tup_deleted BIGINT,
					conflicts BIGINT,
					temp_files BIGINT,
					temp_bytes BIGINT,
					deadlocks BIGINT,
					checksum_failures BIGINT,
					blk_read_time DOUBLE PRECISION,
					blk_write_time DOUBLE PRECISION,
					session_time DOUBLE PRECISION,
					active_time DOUBLE PRECISION,
					idle_in_transaction_time DOUBLE PRECISION,
					sessions BIGINT,
					sessions_abandoned BIGINT,
					sessions_fatal BIGINT,
					sessions_killed BIGINT,
					checksum_last_failure TIMESTAMPTZ,
					stats_reset TIMESTAMPTZ,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, database_name)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_database IS 'Per-database statistics';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_database_conn_time
					ON metrics.pg_stat_database(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_stat_database_conn_db_time
					ON metrics.pg_stat_database(connection_id, database_name, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_database table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_stat_database",
				"fk_pg_stat_database_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_stat_database_conflicts
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_database_conflicts", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_database_conflicts (
					connection_id INTEGER NOT NULL,
					database_name VARCHAR(255) NOT NULL,
					datid OID,
					datname TEXT,
					confl_tablespace BIGINT,
					confl_lock BIGINT,
					confl_snapshot BIGINT,
					confl_bufferpin BIGINT,
					confl_deadlock BIGINT,
					confl_active_logicalslot BIGINT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, database_name)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_database_conflicts IS
					'Database conflict statistics (standby servers)';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_database_conflicts_conn_time
					ON metrics.pg_stat_database_conflicts(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_stat_database_conflicts_conn_db_time
					ON metrics.pg_stat_database_conflicts(connection_id, database_name, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_database_conflicts table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_stat_database_conflicts",
				"fk_pg_stat_database_conflicts_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_stat_checkpointer (consolidated with pg_stat_bgwriter)
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_checkpointer", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_checkpointer (
					connection_id INTEGER NOT NULL,
					num_timed BIGINT,
					num_requested BIGINT,
					restartpoints_timed BIGINT,
					restartpoints_req BIGINT,
					restartpoints_done BIGINT,
					write_time DOUBLE PRECISION,
					sync_time DOUBLE PRECISION,
					buffers_written BIGINT,
					buffers_clean BIGINT,
					maxwritten_clean BIGINT,
					buffers_alloc BIGINT,
					stats_reset TIMESTAMPTZ,
					bgwriter_stats_reset TIMESTAMPTZ,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_checkpointer IS
					'Checkpointer and background writer statistics';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_checkpointer_conn_time
					ON metrics.pg_stat_checkpointer(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_checkpointer table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_stat_checkpointer",
				"fk_pg_stat_checkpointer_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_stat_wal (consolidated with pg_stat_archiver)
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_wal", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_wal (
					connection_id INTEGER NOT NULL,
					wal_records BIGINT,
					wal_fpi BIGINT,
					wal_bytes NUMERIC,
					wal_buffers_full BIGINT,
					wal_write BIGINT,
					wal_sync BIGINT,
					wal_write_time DOUBLE PRECISION,
					wal_sync_time DOUBLE PRECISION,
					archived_count BIGINT,
					last_archived_wal TEXT,
					last_archived_time TIMESTAMPTZ,
					failed_count BIGINT,
					last_failed_wal TEXT,
					last_failed_time TIMESTAMPTZ,
					stats_reset TIMESTAMPTZ,
					archiver_stats_reset TIMESTAMPTZ,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_wal IS
					'WAL generation and archiver statistics';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_wal_conn_time
					ON metrics.pg_stat_wal(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_wal table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_stat_wal",
				"fk_pg_stat_wal_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_stat_replication (consolidated with pg_stat_wal_receiver)
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_replication", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_replication (
					connection_id INTEGER NOT NULL,
					pid INTEGER NOT NULL,
					usesysid OID,
					usename TEXT,
					state TEXT,
					application_name TEXT,
					client_addr INET,
					client_hostname TEXT,
					client_port INTEGER,
					backend_xmin TEXT,
					sent_lsn TEXT,
					write_lsn TEXT,
					flush_lsn TEXT,
					replay_lsn TEXT,
					write_lag INTERVAL,
					flush_lag INTERVAL,
					replay_lag INTERVAL,
					sync_priority INTEGER,
					sync_state TEXT,
					backend_start TIMESTAMPTZ,
					reply_time TIMESTAMPTZ,
					role TEXT,
					receiver_pid INTEGER,
					receiver_status TEXT,
					receive_start_lsn TEXT,
					receive_start_tli INTEGER,
					written_lsn TEXT,
					receiver_flushed_lsn TEXT,
					received_tli INTEGER,
					last_msg_send_time TIMESTAMPTZ,
					last_msg_receipt_time TIMESTAMPTZ,
					latest_end_lsn TEXT,
					latest_end_time TIMESTAMPTZ,
					receiver_slot_name TEXT,
					sender_host TEXT,
					sender_port INTEGER,
					conninfo TEXT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, pid)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_replication IS
					'Replication statistics for senders and receivers';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_replication_conn_time
					ON metrics.pg_stat_replication(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_replication table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_stat_replication",
				"fk_pg_stat_replication_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_replication_slots (consolidated with pg_stat_replication_slots)
			err = sm.execMetricsDDL(ctx, tx, "pg_replication_slots", `
				CREATE TABLE IF NOT EXISTS metrics.pg_replication_slots (
					connection_id INTEGER NOT NULL,
					slot_name TEXT NOT NULL,
					slot_type TEXT,
					active BOOLEAN,
					wal_status TEXT,
					safe_wal_size BIGINT,
					retained_bytes NUMERIC,
					spill_txns BIGINT,
					spill_count BIGINT,
					spill_bytes BIGINT,
					stream_txns BIGINT,
					stream_count BIGINT,
					stream_bytes BIGINT,
					total_txns BIGINT,
					total_count BIGINT,
					total_bytes BIGINT,
					stats_reset TIMESTAMPTZ,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, slot_name)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_replication_slots IS
					'Replication slot WAL retention and statistics metrics';

				CREATE INDEX IF NOT EXISTS idx_pg_replication_slots_conn_time
					ON metrics.pg_replication_slots(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_replication_slots_object
					ON metrics.pg_replication_slots(connection_id, slot_name, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_replication_slots table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_replication_slots",
				"fk_pg_replication_slots_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_stat_subscription (consolidated with pg_stat_subscription_stats)
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_subscription", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_subscription (
					connection_id INTEGER NOT NULL,
					subid OID NOT NULL,
					subname TEXT,
					worker_type TEXT,
					pid INTEGER,
					leader_pid INTEGER,
					relid OID,
					received_lsn TEXT,
					latest_end_lsn TEXT,
					last_msg_send_time TIMESTAMPTZ,
					last_msg_receipt_time TIMESTAMPTZ,
					latest_end_time TIMESTAMPTZ,
					apply_error_count BIGINT,
					sync_error_count BIGINT,
					stats_reset TIMESTAMPTZ,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, subid)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_subscription IS
					'Logical replication subscription statistics';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_subscription_conn_time
					ON metrics.pg_stat_subscription(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_stat_subscription_object
					ON metrics.pg_stat_subscription(connection_id, subid, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_subscription table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_stat_subscription",
				"fk_pg_stat_subscription_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_stat_recovery_prefetch
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_recovery_prefetch", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_recovery_prefetch (
					connection_id INTEGER NOT NULL,
					prefetch BIGINT,
					hit BIGINT,
					skip_init BIGINT,
					skip_new BIGINT,
					skip_fpw BIGINT,
					skip_rep BIGINT,
					wal_distance BIGINT,
					block_distance BIGINT,
					io_depth BIGINT,
					stats_reset TIMESTAMPTZ,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_recovery_prefetch IS
					'Recovery prefetch statistics (PG 15+)';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_recovery_prefetch_conn_time
					ON metrics.pg_stat_recovery_prefetch(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_recovery_prefetch table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_stat_recovery_prefetch",
				"fk_pg_stat_recovery_prefetch_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_stat_io
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_io", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_io (
					connection_id INTEGER NOT NULL,
					backend_type TEXT NOT NULL,
					object TEXT NOT NULL,
					context TEXT NOT NULL,
					reads BIGINT,
					read_time DOUBLE PRECISION,
					writes BIGINT,
					write_time DOUBLE PRECISION,
					writebacks BIGINT,
					writeback_time DOUBLE PRECISION,
					extends BIGINT,
					extend_time DOUBLE PRECISION,
					op_bytes BIGINT,
					hits BIGINT,
					evictions BIGINT,
					reuses BIGINT,
					fsyncs BIGINT,
					fsync_time DOUBLE PRECISION,
					stats_reset TIMESTAMPTZ,
					blks_zeroed BIGINT,
					blks_exists BIGINT,
					flushes BIGINT,
					truncates BIGINT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, backend_type, object, context)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_io IS
					'I/O statistics by backend type and context. When backend_type is slru, the object column contains the SLRU cache name rather than an I/O object type';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_io_conn_time
					ON metrics.pg_stat_io(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_stat_io_object
					ON metrics.pg_stat_io(connection_id, backend_type, object, context, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_io table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_stat_io",
				"fk_pg_stat_io_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_stat_connection_security (merged from pg_stat_ssl and pg_stat_gssapi)
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_connection_security", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_connection_security (
					connection_id INTEGER NOT NULL,
					pid INTEGER NOT NULL,
					ssl BOOLEAN,
					ssl_version TEXT,
					cipher TEXT,
					bits INTEGER,
					client_dn TEXT,
					client_serial TEXT,
					issuer_dn TEXT,
					gss_authenticated BOOLEAN,
					principal TEXT,
					gss_encrypted BOOLEAN,
					credentials_delegated BOOLEAN,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, pid)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_connection_security IS
					'Combined SSL and GSSAPI connection security statistics';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_connection_security_conn_time
					ON metrics.pg_stat_connection_security(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_stat_connection_security_object
					ON metrics.pg_stat_connection_security(connection_id, pid, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_connection_security table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_stat_connection_security",
				"fk_pg_stat_connection_security_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_stat_user_functions
			err = sm.execMetricsDDL(ctx, tx, "pg_stat_user_functions", `
				CREATE TABLE IF NOT EXISTS metrics.pg_stat_user_functions (
					connection_id INTEGER NOT NULL,
					database_name VARCHAR(255) NOT NULL,
					funcid OID NOT NULL,
					schemaname TEXT,
					funcname TEXT,
					calls BIGINT,
					total_time DOUBLE PRECISION,
					self_time DOUBLE PRECISION,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, database_name, funcid)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_stat_user_functions IS
					'Statistics for user-defined functions';

				CREATE INDEX IF NOT EXISTS idx_pg_stat_user_functions_conn_time
					ON metrics.pg_stat_user_functions(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_stat_user_functions_conn_db_time
					ON metrics.pg_stat_user_functions(connection_id, database_name, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_stat_user_functions_object
					ON metrics.pg_stat_user_functions(connection_id, database_name, schemaname, funcname, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_stat_user_functions table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_stat_user_functions",
				"fk_pg_stat_user_functions_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_statio_all_sequences
			err = sm.execMetricsDDL(ctx, tx, "pg_statio_all_sequences", `
				CREATE TABLE IF NOT EXISTS metrics.pg_statio_all_sequences (
					connection_id INTEGER NOT NULL,
					database_name VARCHAR(255) NOT NULL,
					relid OID NOT NULL,
					schemaname TEXT,
					relname TEXT,
					blks_read BIGINT,
					blks_hit BIGINT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, database_name, relid)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_statio_all_sequences IS
					'I/O statistics for all sequences';

				CREATE INDEX IF NOT EXISTS idx_pg_statio_all_sequences_conn_time
					ON metrics.pg_statio_all_sequences(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_statio_all_sequences_conn_db_time
					ON metrics.pg_statio_all_sequences(connection_id, database_name, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_statio_all_sequences table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_statio_all_sequences",
				"fk_pg_statio_all_sequences_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_database
			err = sm.execMetricsDDL(ctx, tx, "pg_database", `
				CREATE TABLE IF NOT EXISTS metrics.pg_database (
					connection_id INTEGER NOT NULL,
					datname TEXT NOT NULL,
					datdba OID,
					encoding INTEGER,
					datlocprovider "char",
					datistemplate BOOLEAN,
					datallowconn BOOLEAN,
					datconnlimit INTEGER,
					datfrozenxid XID,
					datminmxid XID,
					dattablespace OID,
					age_datfrozenxid BIGINT,
					age_datminmxid BIGINT,
					database_size_bytes BIGINT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, datname)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_database IS
					'Stores pg_database catalog metrics including transaction ID wraparound indicators';

				CREATE INDEX IF NOT EXISTS idx_pg_database_conn_time
					ON metrics.pg_database(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_database_conn_db_time
					ON metrics.pg_database(connection_id, datname, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_database table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_database",
				"fk_pg_database_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_settings
			err = sm.execMetricsDDL(ctx, tx, "pg_settings", `
				CREATE TABLE IF NOT EXISTS metrics.pg_settings (
					connection_id INTEGER NOT NULL,
					name TEXT NOT NULL,
					setting TEXT,
					unit TEXT,
					category TEXT,
					short_desc TEXT,
					extra_desc TEXT,
					context TEXT,
					vartype TEXT,
					source TEXT,
					min_val TEXT,
					max_val TEXT,
					enumvals TEXT[],
					boot_val TEXT,
					reset_val TEXT,
					sourcefile TEXT,
					sourceline INTEGER,
					pending_restart BOOLEAN,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, name)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_settings IS
					'PostgreSQL configuration settings - only stores snapshots when changes are detected';

				CREATE INDEX IF NOT EXISTS idx_pg_settings_conn_time
					ON metrics.pg_settings(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_settings_object
					ON metrics.pg_settings(connection_id, name, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_settings table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_settings",
				"fk_pg_settings_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_hba_file_rules
			err = sm.execMetricsDDL(ctx, tx, "pg_hba_file_rules", `
				CREATE TABLE IF NOT EXISTS metrics.pg_hba_file_rules (
					connection_id INTEGER NOT NULL,
					rule_number INTEGER NOT NULL,
					file_name TEXT,
					line_number INTEGER,
					type TEXT,
					database TEXT[],
					user_name TEXT[],
					address TEXT,
					netmask TEXT,
					auth_method TEXT,
					options TEXT[],
					error TEXT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, rule_number)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_hba_file_rules IS
					'PostgreSQL HBA configuration rules - only stores snapshots when changes are detected';

				CREATE INDEX IF NOT EXISTS idx_pg_hba_file_rules_conn_time
					ON metrics.pg_hba_file_rules(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_hba_file_rules_object
					ON metrics.pg_hba_file_rules(connection_id, rule_number, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_hba_file_rules table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_hba_file_rules",
				"fk_pg_hba_file_rules_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_ident_file_mappings
			err = sm.execMetricsDDL(ctx, tx, "pg_ident_file_mappings", `
				CREATE TABLE IF NOT EXISTS metrics.pg_ident_file_mappings (
					connection_id INTEGER NOT NULL,
					map_number INTEGER NOT NULL,
					file_name TEXT,
					line_number INTEGER,
					map_name TEXT,
					sys_name TEXT,
					pg_username TEXT,
					error TEXT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, map_number)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_ident_file_mappings IS
					'PostgreSQL ident mapping configuration - only stores snapshots when changes are detected';

				CREATE INDEX IF NOT EXISTS idx_pg_ident_file_mappings_conn_time
					ON metrics.pg_ident_file_mappings(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_ident_file_mappings_object
					ON metrics.pg_ident_file_mappings(connection_id, map_number, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_ident_file_mappings table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_ident_file_mappings",
				"fk_pg_ident_file_mappings_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_server_info
			err = sm.execMetricsDDL(ctx, tx, "pg_server_info", `
				CREATE TABLE IF NOT EXISTS metrics.pg_server_info (
					connection_id INTEGER NOT NULL,
					server_version TEXT,
					server_version_num INTEGER,
					system_identifier BIGINT,
					cluster_name TEXT,
					data_directory TEXT,
					max_connections INTEGER,
					max_wal_senders INTEGER,
					max_replication_slots INTEGER,
					installed_extensions TEXT[],
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_server_info IS
					'Server identification and configuration - only stores snapshots when changes detected';

				CREATE INDEX IF NOT EXISTS idx_pg_server_info_conn_time
					ON metrics.pg_server_info(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_server_info table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_server_info",
				"fk_pg_server_info_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_node_role
			err = sm.execMetricsDDL(ctx, tx, "pg_node_role", `
				CREATE TABLE IF NOT EXISTS metrics.pg_node_role (
					connection_id INTEGER NOT NULL,
					is_in_recovery BOOLEAN NOT NULL,
					timeline_id INTEGER,
					has_binary_standbys BOOLEAN NOT NULL DEFAULT FALSE,
					binary_standby_count INTEGER DEFAULT 0,
					is_streaming_standby BOOLEAN NOT NULL DEFAULT FALSE,
					upstream_host TEXT,
					upstream_port INTEGER,
					received_lsn TEXT,
					replayed_lsn TEXT,
					publication_count INTEGER DEFAULT 0,
					subscription_count INTEGER DEFAULT 0,
					active_subscription_count INTEGER DEFAULT 0,
					has_spock BOOLEAN NOT NULL DEFAULT FALSE,
					spock_node_id BIGINT,
					spock_node_name TEXT,
					spock_subscription_count INTEGER DEFAULT 0,
					primary_role TEXT NOT NULL,
					role_flags TEXT[] NOT NULL DEFAULT '{}',
					role_details JSONB,
					publisher_host VARCHAR(255),
					publisher_port INTEGER,
					has_active_logical_slots BOOLEAN DEFAULT FALSE,
					active_logical_slot_count INTEGER DEFAULT 0,
					postmaster_start_time TIMESTAMPTZ,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_node_role IS
					'Node role detection for cluster topology analysis';

				COMMENT ON COLUMN metrics.pg_node_role.postmaster_start_time IS
					'PostgreSQL postmaster start time for restart detection';

				CREATE INDEX IF NOT EXISTS idx_pg_node_role_conn_time
					ON metrics.pg_node_role(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_node_role table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_node_role",
				"fk_pg_node_role_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_extension
			err = sm.execMetricsDDL(ctx, tx, "pg_extension", `
				CREATE TABLE IF NOT EXISTS metrics.pg_extension (
					connection_id INTEGER NOT NULL,
					database_name TEXT NOT NULL,
					extname TEXT NOT NULL,
					extversion TEXT,
					extrelocatable BOOLEAN,
					schema_name TEXT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, database_name, extname, collected_at)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_extension IS
					'Installed PostgreSQL extensions and their versions per database';

				CREATE INDEX IF NOT EXISTS idx_pg_extension_conn_time
					ON metrics.pg_extension(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_extension table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_extension",
				"fk_pg_extension_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_connectivity
			err = sm.execMetricsDDL(ctx, tx, "pg_connectivity", `
				CREATE TABLE IF NOT EXISTS metrics.pg_connectivity (
					connection_id INTEGER NOT NULL,
					collected_at TIMESTAMPTZ NOT NULL,
					response_time_ms DOUBLE PRECISION NOT NULL,
					PRIMARY KEY (connection_id, collected_at),
					FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_connectivity IS
					'Stores connectivity check results and response times for monitored connections';

				CREATE INDEX IF NOT EXISTS idx_pg_connectivity_conn_time
					ON metrics.pg_connectivity (connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_connectivity table: %w", err)
			}

			// =====================================================================
			// PART 3: System Stats Extension Tables
			// =====================================================================

			// metrics.pg_sys_cpu_info
			err = sm.execMetricsDDL(ctx, tx, "pg_sys_cpu_info", `
				CREATE TABLE IF NOT EXISTS metrics.pg_sys_cpu_info (
					connection_id INTEGER NOT NULL,
					vendor TEXT,
					description TEXT,
					model_name TEXT,
					processor_type TEXT,
					logical_processor INTEGER,
					physical_processor INTEGER,
					no_of_cores INTEGER,
					architecture TEXT,
					clock_speed_hz BIGINT,
					cpu_type TEXT,
					cpu_family TEXT,
					byte_order TEXT,
					l1dcache_size BIGINT,
					l1icache_size BIGINT,
					l2cache_size BIGINT,
					l3cache_size BIGINT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at)
				) PARTITION BY RANGE (collected_at);

				CREATE INDEX IF NOT EXISTS idx_pg_sys_cpu_info_conn_time
					ON metrics.pg_sys_cpu_info(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_sys_cpu_info table: %w", err)
			}

			// metrics.pg_sys_cpu_usage_info
			err = sm.execMetricsDDL(ctx, tx, "pg_sys_cpu_usage_info", `
				CREATE TABLE IF NOT EXISTS metrics.pg_sys_cpu_usage_info (
					connection_id INTEGER NOT NULL,
					usermode_normal_process_percent REAL,
					usermode_niced_process_percent REAL,
					kernelmode_process_percent REAL,
					io_completion_percent REAL,
					servicing_irq_percent REAL,
					servicing_softirq_percent REAL,
					idle_mode_percent REAL,
					user_time_percent REAL,
					processor_time_percent REAL,
					privileged_time_percent REAL,
					interrupt_time_percent REAL,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_sys_cpu_usage_info IS
					'CPU usage statistics collected via system_stats extension';

				CREATE INDEX IF NOT EXISTS idx_pg_sys_cpu_usage_info_conn_time
					ON metrics.pg_sys_cpu_usage_info(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_sys_cpu_usage_info table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_sys_cpu_usage_info",
				"fk_pg_sys_cpu_usage_info_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_sys_cpu_memory_by_process
			err = sm.execMetricsDDL(ctx, tx, "pg_sys_cpu_memory_by_process", `
				CREATE TABLE IF NOT EXISTS metrics.pg_sys_cpu_memory_by_process (
					connection_id INTEGER NOT NULL,
					pid INTEGER NOT NULL,
					name TEXT,
					running_since_seconds BIGINT,
					cpu_usage REAL,
					memory_usage REAL,
					memory_bytes BIGINT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, pid)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_sys_cpu_memory_by_process IS
					'Per-process CPU and memory usage collected via system_stats extension';

				CREATE INDEX IF NOT EXISTS idx_pg_sys_cpu_memory_by_process_conn_time
					ON metrics.pg_sys_cpu_memory_by_process(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_sys_cpu_memory_by_process_object
					ON metrics.pg_sys_cpu_memory_by_process(connection_id, pid, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_sys_cpu_memory_by_process table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_sys_cpu_memory_by_process",
				"fk_pg_sys_cpu_memory_by_process_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_sys_memory_info
			err = sm.execMetricsDDL(ctx, tx, "pg_sys_memory_info", `
				CREATE TABLE IF NOT EXISTS metrics.pg_sys_memory_info (
					connection_id INTEGER NOT NULL,
					total_memory BIGINT,
					used_memory BIGINT,
					free_memory BIGINT,
					swap_total BIGINT,
					swap_used BIGINT,
					swap_free BIGINT,
					cache_total BIGINT,
					kernel_total BIGINT,
					kernel_paged BIGINT,
					kernel_non_paged BIGINT,
					total_page_file BIGINT,
					avail_page_file BIGINT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at)
				) PARTITION BY RANGE (collected_at);

				CREATE INDEX IF NOT EXISTS idx_pg_sys_memory_info_conn_time
					ON metrics.pg_sys_memory_info(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_sys_memory_info table: %w", err)
			}

			// metrics.pg_sys_disk_info
			err = sm.execMetricsDDL(ctx, tx, "pg_sys_disk_info", `
				CREATE TABLE IF NOT EXISTS metrics.pg_sys_disk_info (
					connection_id INTEGER NOT NULL,
					mount_point TEXT NOT NULL,
					drive_letter TEXT,
					file_system TEXT,
					drive_type TEXT,
					total_space BIGINT,
					used_space BIGINT,
					free_space BIGINT,
					total_inodes BIGINT,
					used_inodes BIGINT,
					free_inodes BIGINT,
					file_system_type TEXT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, mount_point)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_sys_disk_info IS
					'Disk information collected via system_stats extension';

				CREATE INDEX IF NOT EXISTS idx_pg_sys_disk_info_conn_time
					ON metrics.pg_sys_disk_info(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_sys_disk_info_object
					ON metrics.pg_sys_disk_info(connection_id, mount_point, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_sys_disk_info table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_sys_disk_info",
				"fk_pg_sys_disk_info_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_sys_io_analysis_info
			err = sm.execMetricsDDL(ctx, tx, "pg_sys_io_analysis_info", `
				CREATE TABLE IF NOT EXISTS metrics.pg_sys_io_analysis_info (
					connection_id INTEGER NOT NULL,
					device_name TEXT NOT NULL,
					total_reads BIGINT,
					total_writes BIGINT,
					read_bytes BIGINT,
					write_bytes BIGINT,
					read_time_ms BIGINT,
					write_time_ms BIGINT,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, device_name)
				) PARTITION BY RANGE (collected_at);

				CREATE INDEX IF NOT EXISTS idx_pg_sys_io_analysis_info_conn_time
					ON metrics.pg_sys_io_analysis_info(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_sys_io_analysis_info_object
					ON metrics.pg_sys_io_analysis_info(connection_id, device_name, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_sys_io_analysis_info table: %w", err)
			}

			// metrics.pg_sys_load_avg_info
			err = sm.execMetricsDDL(ctx, tx, "pg_sys_load_avg_info", `
				CREATE TABLE IF NOT EXISTS metrics.pg_sys_load_avg_info (
					connection_id INTEGER NOT NULL,
					load_avg_one_minute REAL,
					load_avg_five_minutes REAL,
					load_avg_ten_minutes REAL,
					load_avg_fifteen_minutes REAL,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_sys_load_avg_info IS
					'System load average collected via system_stats extension';

				CREATE INDEX IF NOT EXISTS idx_pg_sys_load_avg_info_conn_time
					ON metrics.pg_sys_load_avg_info(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_sys_load_avg_info table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_sys_load_avg_info",
				"fk_pg_sys_load_avg_info_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_sys_network_info
			err = sm.execMetricsDDL(ctx, tx, "pg_sys_network_info", `
				CREATE TABLE IF NOT EXISTS metrics.pg_sys_network_info (
					connection_id INTEGER NOT NULL,
					interface_name TEXT NOT NULL,
					ip_address TEXT,
					tx_bytes BIGINT,
					tx_packets BIGINT,
					tx_errors BIGINT,
					tx_dropped BIGINT,
					rx_bytes BIGINT,
					rx_packets BIGINT,
					rx_errors BIGINT,
					rx_dropped BIGINT,
					link_speed_mbps INTEGER,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at, interface_name)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_sys_network_info IS
					'Network information collected via system_stats extension';

				CREATE INDEX IF NOT EXISTS idx_pg_sys_network_info_conn_time
					ON metrics.pg_sys_network_info(connection_id, collected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_pg_sys_network_info_object
					ON metrics.pg_sys_network_info(connection_id, interface_name, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_sys_network_info table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_sys_network_info",
				"fk_pg_sys_network_info_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_sys_os_info
			err = sm.execMetricsDDL(ctx, tx, "pg_sys_os_info", `
				CREATE TABLE IF NOT EXISTS metrics.pg_sys_os_info (
					connection_id INTEGER NOT NULL,
					name TEXT,
					version TEXT,
					host_name TEXT,
					domain_name TEXT,
					handle_count BIGINT,
					process_count BIGINT,
					thread_count BIGINT,
					architecture TEXT,
					os_up_since_seconds BIGINT,
					last_bootup_time TIMESTAMPTZ,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_sys_os_info IS
					'OS information collected via system_stats extension';

				CREATE INDEX IF NOT EXISTS idx_pg_sys_os_info_conn_time
					ON metrics.pg_sys_os_info(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_sys_os_info table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_sys_os_info",
				"fk_pg_sys_os_info_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.pg_sys_process_info
			err = sm.execMetricsDDL(ctx, tx, "pg_sys_process_info", `
				CREATE TABLE IF NOT EXISTS metrics.pg_sys_process_info (
					connection_id INTEGER NOT NULL,
					total_processes INTEGER,
					running_processes INTEGER,
					sleeping_processes INTEGER,
					stopped_processes INTEGER,
					zombie_processes INTEGER,
					collected_at TIMESTAMPTZ NOT NULL,
					PRIMARY KEY (connection_id, collected_at)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.pg_sys_process_info IS
					'Process information collected via system_stats extension';

				CREATE INDEX IF NOT EXISTS idx_pg_sys_process_info_conn_time
					ON metrics.pg_sys_process_info(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create pg_sys_process_info table: %w", err)
			}
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.pg_sys_process_info",
				"fk_pg_sys_process_info_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// =====================================================================
			// PART 4: Alerting Tables
			// =====================================================================

			// alerter_settings
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS alerter_settings (
					id INTEGER PRIMARY KEY DEFAULT 1 CHECK (id = 1),
					retention_days INTEGER NOT NULL DEFAULT 90,
					default_anomaly_enabled BOOLEAN NOT NULL DEFAULT TRUE,
					default_anomaly_sensitivity REAL NOT NULL DEFAULT 3.0,
					baseline_refresh_interval_mins INTEGER NOT NULL DEFAULT 60,
					correlation_window_seconds INTEGER NOT NULL DEFAULT 120,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
				);

				COMMENT ON TABLE alerter_settings IS
					'Global settings for the alerter service (singleton table)';

				INSERT INTO alerter_settings (id) VALUES (1) ON CONFLICT DO NOTHING;
			`)
			if err != nil {
				return fmt.Errorf("failed to create alerter_settings table: %w", err)
			}

			// probe_availability
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS probe_availability (
					id BIGSERIAL PRIMARY KEY,
					connection_id INTEGER NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
					database_name TEXT,
					probe_name TEXT NOT NULL,
					extension_name TEXT,
					is_available BOOLEAN NOT NULL DEFAULT FALSE,
					last_checked TIMESTAMPTZ,
					last_collected TIMESTAMPTZ,
					unavailable_reason TEXT,
					UNIQUE(connection_id, database_name, probe_name)
				);

				COMMENT ON TABLE probe_availability IS
					'Tracks which probes have collected data for each connection/database';

				CREATE INDEX IF NOT EXISTS idx_probe_availability_connection
					ON probe_availability(connection_id);
				CREATE INDEX IF NOT EXISTS idx_probe_availability_probe
					ON probe_availability(probe_name);
				CREATE INDEX IF NOT EXISTS idx_probe_availability_conn_probe
					ON probe_availability(connection_id, probe_name);
			`)
			if err != nil {
				return fmt.Errorf("failed to create probe_availability table: %w", err)
			}

			// alert_rules
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS alert_rules (
					id BIGSERIAL PRIMARY KEY,
					name TEXT NOT NULL UNIQUE,
					description TEXT NOT NULL,
					category TEXT NOT NULL,
					metric_name TEXT NOT NULL,
					metric_unit TEXT,
					default_operator TEXT NOT NULL CHECK (default_operator IN ('>', '>=', '<', '<=', '==', '!=')),
					default_threshold REAL NOT NULL,
					default_severity TEXT NOT NULL CHECK (default_severity IN ('info', 'warning', 'critical')),
					default_enabled BOOLEAN NOT NULL DEFAULT TRUE,
					required_extension TEXT,
					is_built_in BOOLEAN NOT NULL DEFAULT FALSE,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
				);

				COMMENT ON TABLE alert_rules IS
					'Threshold-based alert rules for monitored metrics';

				CREATE INDEX IF NOT EXISTS idx_alert_rules_enabled ON alert_rules(default_enabled) WHERE default_enabled = TRUE;
			`)
			if err != nil {
				return fmt.Errorf("failed to create alert_rules table: %w", err)
			}

			// alert_thresholds
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS alert_thresholds (
					id BIGSERIAL PRIMARY KEY,
					rule_id BIGINT NOT NULL REFERENCES alert_rules(id) ON DELETE CASCADE,
					connection_id INTEGER REFERENCES connections(id) ON DELETE CASCADE,
					database_name TEXT,
					operator TEXT NOT NULL CHECK (operator IN ('>', '>=', '<', '<=', '==', '!=')),
					threshold REAL NOT NULL,
					severity TEXT NOT NULL CHECK (severity IN ('info', 'warning', 'critical')),
					enabled BOOLEAN NOT NULL DEFAULT TRUE,
					scope TEXT NOT NULL DEFAULT 'server',
					group_id INTEGER REFERENCES cluster_groups(id) ON DELETE CASCADE,
					cluster_id INTEGER REFERENCES clusters(id) ON DELETE CASCADE,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					CONSTRAINT alert_thresholds_scope_check
						CHECK (scope IN ('group', 'cluster', 'server')),
					CONSTRAINT alert_thresholds_scope_ids_check CHECK (
						(scope = 'group' AND group_id IS NOT NULL AND connection_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'cluster' AND cluster_id IS NOT NULL AND connection_id IS NULL AND group_id IS NULL)
						OR (scope = 'server' AND connection_id IS NOT NULL AND group_id IS NULL AND cluster_id IS NULL)
					)
				);

				COMMENT ON TABLE alert_thresholds IS
					'Per-connection threshold overrides for alert rules';
				COMMENT ON COLUMN alert_thresholds.scope IS
					'Threshold scope level: group, cluster, or server';
				COMMENT ON COLUMN alert_thresholds.group_id IS
					'Cluster group targeted when scope is group';
				COMMENT ON COLUMN alert_thresholds.cluster_id IS
					'Cluster targeted when scope is cluster';

				CREATE INDEX IF NOT EXISTS idx_alert_thresholds_rule ON alert_thresholds(rule_id);
				CREATE INDEX IF NOT EXISTS idx_alert_thresholds_connection ON alert_thresholds(connection_id);
				CREATE INDEX IF NOT EXISTS idx_alert_thresholds_group_id ON alert_thresholds(group_id);
				CREATE INDEX IF NOT EXISTS idx_alert_thresholds_cluster_id ON alert_thresholds(cluster_id);

				CREATE UNIQUE INDEX IF NOT EXISTS idx_alert_thresholds_unique_server
					ON alert_thresholds(rule_id, connection_id, COALESCE(database_name, ''))
					WHERE scope = 'server';
				CREATE UNIQUE INDEX IF NOT EXISTS idx_alert_thresholds_unique_cluster
					ON alert_thresholds(rule_id, cluster_id) WHERE scope = 'cluster';
				CREATE UNIQUE INDEX IF NOT EXISTS idx_alert_thresholds_unique_group
					ON alert_thresholds(rule_id, group_id) WHERE scope = 'group';

				CREATE INDEX IF NOT EXISTS idx_alert_thresholds_server_lookup
					ON alert_thresholds(rule_id, connection_id, database_name)
					WHERE scope = 'server';
			`)
			if err != nil {
				return fmt.Errorf("failed to create alert_thresholds table: %w", err)
			}

			// alerts
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS alerts (
					id BIGSERIAL PRIMARY KEY,
					alert_type TEXT NOT NULL CHECK (alert_type IN ('threshold', 'anomaly', 'connection')),
					rule_id BIGINT REFERENCES alert_rules(id) ON DELETE SET NULL,
					connection_id INTEGER NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
					database_name TEXT,
					probe_name TEXT,
					metric_name TEXT,
					metric_value REAL,
					threshold_value REAL,
					operator TEXT,
					severity TEXT NOT NULL CHECK (severity IN ('info', 'warning', 'critical')),
					title TEXT NOT NULL,
					description TEXT NOT NULL,
					object_name TEXT,
					correlation_id TEXT,
					status TEXT NOT NULL CHECK (status IN ('active', 'cleared', 'acknowledged')),
					triggered_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					cleared_at TIMESTAMPTZ,
					last_updated TIMESTAMPTZ,
					anomaly_score REAL,
					anomaly_details JSONB,
					ai_analysis TEXT,
					ai_analysis_metric_value REAL,
					last_reevaluated_at TIMESTAMPTZ,
					reevaluation_count INTEGER NOT NULL DEFAULT 0
				);

				COMMENT ON TABLE alerts IS
					'Active and historical alerts from threshold and anomaly detection';
				COMMENT ON COLUMN alerts.ai_analysis IS
					'Cached AI analysis markdown report';
				COMMENT ON COLUMN alerts.ai_analysis_metric_value IS
					'The metric_value when the AI analysis was generated';

				CREATE INDEX IF NOT EXISTS idx_alerts_connection ON alerts(connection_id);
				CREATE INDEX IF NOT EXISTS idx_alerts_triggered ON alerts(triggered_at DESC);
				CREATE INDEX IF NOT EXISTS idx_alerts_active
					ON alerts(connection_id, alert_type)
					WHERE status = 'active';
				CREATE INDEX IF NOT EXISTS idx_alerts_conn_triggered
					ON alerts(connection_id, triggered_at DESC);
				CREATE INDEX IF NOT EXISTS idx_alerts_active_triggered
					ON alerts(triggered_at DESC)
					WHERE status = 'active';
			`)
			if err != nil {
				return fmt.Errorf("failed to create alerts table: %w", err)
			}

			// alert_acknowledgments
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS alert_acknowledgments (
					id BIGSERIAL PRIMARY KEY,
					alert_id BIGINT NOT NULL REFERENCES alerts(id) ON DELETE CASCADE,
					acknowledged_by TEXT NOT NULL,
					acknowledged_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					acknowledge_type TEXT NOT NULL CHECK (acknowledge_type IN ('acknowledge', 'dismiss', 'false_positive')),
					message TEXT NOT NULL DEFAULT '',
					false_positive BOOLEAN NOT NULL DEFAULT FALSE
				);

				COMMENT ON TABLE alert_acknowledgments IS
					'User acknowledgments of alerts for learning and audit trail';

				CREATE INDEX IF NOT EXISTS idx_alert_acknowledgments_alert ON alert_acknowledgments(alert_id);
				CREATE INDEX IF NOT EXISTS idx_alert_acknowledgments_user ON alert_acknowledgments(acknowledged_by);
			`)
			if err != nil {
				return fmt.Errorf("failed to create alert_acknowledgments table: %w", err)
			}

			// blackouts
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS blackouts (
					id BIGSERIAL PRIMARY KEY,
					connection_id INTEGER REFERENCES connections(id) ON DELETE CASCADE,
					database_name TEXT,
					reason TEXT NOT NULL,
					start_time TIMESTAMPTZ NOT NULL,
					end_time TIMESTAMPTZ NOT NULL,
					created_by TEXT NOT NULL,
					scope TEXT NOT NULL DEFAULT 'server',
					group_id INTEGER REFERENCES cluster_groups(id) ON DELETE CASCADE,
					cluster_id INTEGER REFERENCES clusters(id) ON DELETE CASCADE,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					CHECK (end_time > start_time),
					CONSTRAINT blackouts_scope_check
						CHECK (scope IN ('estate', 'group', 'cluster', 'server')),
					CONSTRAINT blackouts_scope_ids_check CHECK (
						(scope = 'estate' AND connection_id IS NULL AND group_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'group' AND group_id IS NOT NULL AND connection_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'cluster' AND cluster_id IS NOT NULL AND connection_id IS NULL AND group_id IS NULL)
						OR (scope = 'server')
					)
				);

				COMMENT ON TABLE blackouts IS
					'Manual blackout periods during which alerts are suppressed';
				COMMENT ON COLUMN blackouts.scope IS
					'Blackout scope level: estate, group, cluster, or server';
				COMMENT ON COLUMN blackouts.group_id IS
					'Cluster group targeted when scope is group';
				COMMENT ON COLUMN blackouts.cluster_id IS
					'Cluster targeted when scope is cluster';

				CREATE INDEX IF NOT EXISTS idx_blackouts_active ON blackouts(start_time, end_time);
				CREATE INDEX IF NOT EXISTS idx_blackouts_connection ON blackouts(connection_id);
				CREATE INDEX IF NOT EXISTS idx_blackouts_group_id ON blackouts(group_id);
				CREATE INDEX IF NOT EXISTS idx_blackouts_cluster_id ON blackouts(cluster_id);
			`)
			if err != nil {
				return fmt.Errorf("failed to create blackouts table: %w", err)
			}

			// blackout_schedules
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS blackout_schedules (
					id BIGSERIAL PRIMARY KEY,
					connection_id INTEGER REFERENCES connections(id) ON DELETE CASCADE,
					database_name TEXT,
					name TEXT NOT NULL,
					cron_expression TEXT NOT NULL,
					duration_minutes INTEGER NOT NULL CHECK (duration_minutes > 0),
					timezone TEXT NOT NULL DEFAULT 'UTC',
					reason TEXT NOT NULL,
					enabled BOOLEAN NOT NULL DEFAULT TRUE,
					created_by TEXT NOT NULL,
					scope TEXT NOT NULL DEFAULT 'server',
					group_id INTEGER REFERENCES cluster_groups(id) ON DELETE CASCADE,
					cluster_id INTEGER REFERENCES clusters(id) ON DELETE CASCADE,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					CONSTRAINT blackout_schedules_scope_check
						CHECK (scope IN ('estate', 'group', 'cluster', 'server')),
					CONSTRAINT blackout_schedules_scope_ids_check CHECK (
						(scope = 'estate' AND connection_id IS NULL AND group_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'group' AND group_id IS NOT NULL AND connection_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'cluster' AND cluster_id IS NOT NULL AND connection_id IS NULL AND group_id IS NULL)
						OR (scope = 'server')
					)
				);

				COMMENT ON TABLE blackout_schedules IS
					'Scheduled recurring blackout periods using cron expressions';
				COMMENT ON COLUMN blackout_schedules.scope IS
					'Blackout scope level: estate, group, cluster, or server';
				COMMENT ON COLUMN blackout_schedules.group_id IS
					'Cluster group targeted when scope is group';
				COMMENT ON COLUMN blackout_schedules.cluster_id IS
					'Cluster targeted when scope is cluster';

				CREATE INDEX IF NOT EXISTS idx_blackout_schedules_enabled ON blackout_schedules(enabled) WHERE enabled = TRUE;
				CREATE INDEX IF NOT EXISTS idx_blackout_schedules_connection ON blackout_schedules(connection_id);
				CREATE INDEX IF NOT EXISTS idx_blackout_schedules_group_id ON blackout_schedules(group_id);
				CREATE INDEX IF NOT EXISTS idx_blackout_schedules_cluster_id ON blackout_schedules(cluster_id);
			`)
			if err != nil {
				return fmt.Errorf("failed to create blackout_schedules table: %w", err)
			}

			// =====================================================================
			// PART 5: Anomaly Detection Tables
			// =====================================================================

			// metric_definitions
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS metric_definitions (
					id BIGSERIAL PRIMARY KEY,
					name TEXT NOT NULL UNIQUE,
					category TEXT NOT NULL,
					description TEXT NOT NULL,
					unit TEXT,
					anomaly_enabled BOOLEAN NOT NULL DEFAULT TRUE,
					min_value REAL,
					max_value REAL
				);

				COMMENT ON TABLE metric_definitions IS
					'Definitions of metrics that can be monitored for anomalies';
			`)
			if err != nil {
				return fmt.Errorf("failed to create metric_definitions table: %w", err)
			}

			// metric_baselines
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS metric_baselines (
					id BIGSERIAL PRIMARY KEY,
					connection_id INTEGER NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
					database_name TEXT,
					metric_name TEXT NOT NULL,
					period_type TEXT NOT NULL CHECK (period_type IN ('all', 'hourly', 'daily', 'weekly')),
					day_of_week INTEGER CHECK (day_of_week >= 0 AND day_of_week <= 6),
					hour_of_day INTEGER CHECK (hour_of_day >= 0 AND hour_of_day <= 23),
					mean REAL NOT NULL,
					stddev REAL NOT NULL,
					min REAL NOT NULL,
					max REAL NOT NULL,
					sample_count BIGINT NOT NULL DEFAULT 0,
					last_calculated TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
				);

				COMMENT ON TABLE metric_baselines IS
					'Statistical baselines for metrics used in anomaly detection';

				CREATE INDEX IF NOT EXISTS idx_metric_baselines_conn_metric
					ON metric_baselines(connection_id, metric_name, period_type);
				CREATE UNIQUE INDEX IF NOT EXISTS idx_metric_baselines_unique
					ON metric_baselines(
						connection_id,
						COALESCE(database_name, ''),
						metric_name,
						period_type,
						COALESCE(day_of_week, -1),
						COALESCE(hour_of_day, -1)
					);
			`)
			if err != nil {
				return fmt.Errorf("failed to create metric_baselines table: %w", err)
			}

			// correlation_groups
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS correlation_groups (
					id BIGSERIAL PRIMARY KEY,
					connection_id INTEGER NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
					database_name TEXT,
					start_time TIMESTAMPTZ NOT NULL,
					end_time TIMESTAMPTZ,
					anomaly_count INTEGER NOT NULL DEFAULT 1,
					root_cause_guess TEXT
				);

				COMMENT ON TABLE correlation_groups IS
					'Groups of related anomalies detected within a correlation window';

				CREATE INDEX IF NOT EXISTS idx_correlation_groups_connection ON correlation_groups(connection_id);
				CREATE INDEX IF NOT EXISTS idx_correlation_groups_time ON correlation_groups(start_time DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create correlation_groups table: %w", err)
			}

			// anomaly_candidates
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS anomaly_candidates (
					id BIGSERIAL PRIMARY KEY,
					connection_id INTEGER NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
					database_name TEXT,
					metric_name TEXT NOT NULL,
					metric_value REAL NOT NULL,
					z_score REAL NOT NULL,
					detected_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					context JSONB NOT NULL DEFAULT '{}',
					tier1_pass BOOLEAN NOT NULL DEFAULT FALSE,
					tier2_score REAL,
					tier2_pass BOOLEAN,
					tier3_result TEXT,
					tier3_pass BOOLEAN,
					tier3_error TEXT,
					final_decision TEXT CHECK (final_decision IN ('alert', 'suppress', 'pending')),
					alert_id BIGINT REFERENCES alerts(id) ON DELETE SET NULL,
					embedding_id BIGINT,
					processed_at TIMESTAMPTZ
				);

				COMMENT ON TABLE anomaly_candidates IS
					'Anomaly candidates being processed through the tiered detection system';

				CREATE INDEX IF NOT EXISTS idx_anomaly_candidates_connection ON anomaly_candidates(connection_id);
				CREATE INDEX IF NOT EXISTS idx_anomaly_candidates_detected ON anomaly_candidates(detected_at DESC);
				CREATE INDEX IF NOT EXISTS idx_anomaly_candidates_lookup
					ON anomaly_candidates(connection_id, metric_name, detected_at DESC)
					WHERE final_decision = 'pending';
			`)
			if err != nil {
				return fmt.Errorf("failed to create anomaly_candidates table: %w", err)
			}

			// =====================================================================
			// PART 6: Notification Tables
			// =====================================================================

			// notification_channels
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS notification_channels (
					id BIGSERIAL PRIMARY KEY,
					owner_username VARCHAR(255),
					owner_token VARCHAR(255),
					enabled BOOLEAN NOT NULL DEFAULT TRUE,
					channel_type TEXT NOT NULL CHECK (channel_type IN ('slack', 'mattermost', 'telegram', 'webhook', 'email')),
					name TEXT NOT NULL,
					description TEXT,
					webhook_url_encrypted TEXT,
					endpoint_url TEXT,
					http_method TEXT DEFAULT 'POST',
					headers_json JSONB DEFAULT '{}',
					auth_type TEXT,
					auth_credentials_encrypted TEXT,
					smtp_host TEXT,
					smtp_port INTEGER DEFAULT 587,
					smtp_username TEXT,
					smtp_password_encrypted TEXT,
					smtp_use_tls BOOLEAN DEFAULT TRUE,
					from_address TEXT,
					from_name TEXT,
					telegram_bot_token_encrypted TEXT,
					telegram_chat_id TEXT,
					template_alert_fire TEXT,
					template_alert_clear TEXT,
					template_reminder TEXT,
					reminder_enabled BOOLEAN NOT NULL DEFAULT FALSE,
					reminder_interval_hours INTEGER DEFAULT 24,
					is_estate_default BOOLEAN NOT NULL DEFAULT FALSE,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					CONSTRAINT chk_notification_channel_owner CHECK (
						(owner_username IS NOT NULL AND owner_token IS NULL) OR
						(owner_username IS NULL AND owner_token IS NOT NULL)
					)
				);

				COMMENT ON TABLE notification_channels IS
					'Notification channels for delivering alerts (Slack, Mattermost, Telegram, webhook, email)';
				COMMENT ON COLUMN notification_channels.is_estate_default IS
					'When true, this channel is enabled by default for all servers in the estate';
				COMMENT ON COLUMN notification_channels.telegram_bot_token_encrypted IS
					'Telegram Bot API token, encrypted with the server secret. Used to build the sendMessage URL https://api.telegram.org/bot<token>/sendMessage; it is a bearer credential and must never be logged or returned to a client.';
				COMMENT ON COLUMN notification_channels.telegram_chat_id IS
					'Telegram chat the alerter posts to. Stored as text because the Bot API accepts either a numeric chat ID or an @channelusername.';

				CREATE INDEX IF NOT EXISTS idx_notification_channels_enabled ON notification_channels(enabled) WHERE enabled = TRUE;
				CREATE INDEX IF NOT EXISTS idx_notification_channels_owner_username ON notification_channels(owner_username);
				CREATE INDEX IF NOT EXISTS idx_notification_channels_owner_token ON notification_channels(owner_token);
			`)
			if err != nil {
				return fmt.Errorf("failed to create notification_channels table: %w", err)
			}

			// email_recipients
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS email_recipients (
					id BIGSERIAL PRIMARY KEY,
					channel_id BIGINT NOT NULL REFERENCES notification_channels(id) ON DELETE CASCADE,
					email_address TEXT NOT NULL,
					display_name TEXT,
					enabled BOOLEAN NOT NULL DEFAULT TRUE,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
				);

				COMMENT ON TABLE email_recipients IS
					'Email recipients for email notification channels';

				CREATE INDEX IF NOT EXISTS idx_email_recipients_channel_id ON email_recipients(channel_id);
				CREATE INDEX IF NOT EXISTS idx_email_recipients_channel_enabled ON email_recipients(channel_id, enabled) WHERE enabled = TRUE;
			`)
			if err != nil {
				return fmt.Errorf("failed to create email_recipients table: %w", err)
			}

			// connection_notification_channels
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS connection_notification_channels (
					id BIGSERIAL PRIMARY KEY,
					connection_id INTEGER NOT NULL REFERENCES connections(id) ON DELETE CASCADE,
					channel_id BIGINT NOT NULL REFERENCES notification_channels(id) ON DELETE CASCADE,
					enabled BOOLEAN NOT NULL DEFAULT TRUE,
					reminder_enabled_override BOOLEAN,
					reminder_interval_hours_override INTEGER,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					CONSTRAINT connection_channel_unique UNIQUE (connection_id, channel_id)
				);

				COMMENT ON TABLE connection_notification_channels IS
					'Links connections to notification channels for alert delivery';

				CREATE INDEX IF NOT EXISTS idx_connection_notification_channels_connection_id ON connection_notification_channels(connection_id);
				CREATE INDEX IF NOT EXISTS idx_connection_notification_channels_channel_id ON connection_notification_channels(channel_id);
			`)
			if err != nil {
				return fmt.Errorf("failed to create connection_notification_channels table: %w", err)
			}

			// notification_history
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS notification_history (
					id BIGSERIAL PRIMARY KEY,
					alert_id BIGINT REFERENCES alerts(id) ON DELETE SET NULL,
					channel_id BIGINT REFERENCES notification_channels(id) ON DELETE SET NULL,
					connection_id INTEGER REFERENCES connections(id) ON DELETE SET NULL,
					notification_type TEXT NOT NULL CHECK (notification_type IN ('alert_fire', 'alert_clear', 'reminder')),
					status TEXT NOT NULL CHECK (status IN ('pending', 'sent', 'failed', 'retrying')),
					payload_json JSONB,
					response_code INTEGER,
					response_body TEXT,
					error_message TEXT,
					attempt_count INTEGER NOT NULL DEFAULT 1,
					max_attempts INTEGER NOT NULL DEFAULT 3,
					next_retry_at TIMESTAMPTZ,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					sent_at TIMESTAMPTZ
				);

				COMMENT ON TABLE notification_history IS
					'History of notification delivery attempts and their outcomes';

				CREATE INDEX IF NOT EXISTS idx_notification_history_alert_id ON notification_history(alert_id);
				CREATE INDEX IF NOT EXISTS idx_notification_history_channel_id ON notification_history(channel_id);
				CREATE INDEX IF NOT EXISTS idx_notification_history_pending_retry ON notification_history(status, next_retry_at) WHERE status IN ('pending', 'retrying');
				CREATE INDEX IF NOT EXISTS idx_notification_history_created_at ON notification_history(created_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create notification_history table: %w", err)
			}

			// notification_reminder_state
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS notification_reminder_state (
					id BIGSERIAL PRIMARY KEY,
					alert_id BIGINT NOT NULL REFERENCES alerts(id) ON DELETE CASCADE,
					channel_id BIGINT NOT NULL REFERENCES notification_channels(id) ON DELETE CASCADE,
					last_reminder_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					reminder_count INTEGER NOT NULL DEFAULT 0,
					CONSTRAINT alert_channel_reminder_unique UNIQUE (alert_id, channel_id)
				);

				COMMENT ON TABLE notification_reminder_state IS
					'Tracks reminder notification state for active alerts per channel';

				CREATE INDEX IF NOT EXISTS idx_notification_reminder_state_alert_id ON notification_reminder_state(alert_id);
				CREATE INDEX IF NOT EXISTS idx_notification_reminder_state_last_reminder ON notification_reminder_state(last_reminder_at);
				CREATE INDEX IF NOT EXISTS idx_notification_reminder_state_alert_channel
					ON notification_reminder_state(alert_id, channel_id);
			`)
			if err != nil {
				return fmt.Errorf("failed to create notification_reminder_state table: %w", err)
			}

			// notification_channel_overrides
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS notification_channel_overrides (
					id BIGSERIAL PRIMARY KEY,
					channel_id BIGINT NOT NULL
						REFERENCES notification_channels(id) ON DELETE CASCADE,
					scope TEXT NOT NULL
						CHECK (scope IN ('group', 'cluster', 'server')),
					connection_id INTEGER
						REFERENCES connections(id) ON DELETE CASCADE,
					group_id INTEGER
						REFERENCES cluster_groups(id) ON DELETE CASCADE,
					cluster_id INTEGER
						REFERENCES clusters(id) ON DELETE CASCADE,
					enabled BOOLEAN NOT NULL DEFAULT TRUE,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					CONSTRAINT nco_scope_ids_check CHECK (
						(scope = 'group' AND group_id IS NOT NULL
						 AND connection_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'cluster' AND cluster_id IS NOT NULL
							AND connection_id IS NULL AND group_id IS NULL)
						OR (scope = 'server' AND connection_id IS NOT NULL
							AND group_id IS NULL AND cluster_id IS NULL)
					)
				);

				COMMENT ON TABLE notification_channel_overrides IS
					'Hierarchical overrides for notification channels at group, cluster, or server level';
				COMMENT ON COLUMN notification_channel_overrides.channel_id IS
					'The notification channel being overridden';
				COMMENT ON COLUMN notification_channel_overrides.scope IS
					'Override scope level: group, cluster, or server';
				COMMENT ON COLUMN notification_channel_overrides.connection_id IS
					'Server connection when scope is server';
				COMMENT ON COLUMN notification_channel_overrides.group_id IS
					'Cluster group when scope is group';
				COMMENT ON COLUMN notification_channel_overrides.cluster_id IS
					'Cluster when scope is cluster';
				COMMENT ON COLUMN notification_channel_overrides.enabled IS
					'Whether the channel is enabled at this scope level';

				CREATE UNIQUE INDEX IF NOT EXISTS idx_nco_unique_server
					ON notification_channel_overrides(channel_id, connection_id)
					WHERE scope = 'server';
				CREATE UNIQUE INDEX IF NOT EXISTS idx_nco_unique_cluster
					ON notification_channel_overrides(channel_id, cluster_id)
					WHERE scope = 'cluster';
				CREATE UNIQUE INDEX IF NOT EXISTS idx_nco_unique_group
					ON notification_channel_overrides(channel_id, group_id)
					WHERE scope = 'group';

				CREATE INDEX IF NOT EXISTS idx_nco_scope
					ON notification_channel_overrides(scope);
				CREATE INDEX IF NOT EXISTS idx_nco_channel_id
					ON notification_channel_overrides(channel_id);
				CREATE INDEX IF NOT EXISTS idx_nco_connection_id
					ON notification_channel_overrides(connection_id);
				CREATE INDEX IF NOT EXISTS idx_nco_group_id
					ON notification_channel_overrides(group_id);
				CREATE INDEX IF NOT EXISTS idx_nco_cluster_id
					ON notification_channel_overrides(cluster_id);
			`)
			if err != nil {
				return fmt.Errorf("failed to create notification_channel_overrides table: %w", err)
			}

			// conversations
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS conversations (
					id TEXT PRIMARY KEY,
					username TEXT NOT NULL,
					title TEXT NOT NULL,
					provider TEXT NOT NULL DEFAULT '',
					model TEXT NOT NULL DEFAULT '',
					connection TEXT NOT NULL DEFAULT '',
					messages JSONB NOT NULL,
					created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
					updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
				);

				CREATE INDEX IF NOT EXISTS idx_conversations_username
					ON conversations(username);

				CREATE INDEX IF NOT EXISTS idx_conversations_updated_at
					ON conversations(updated_at DESC);

				CREATE INDEX IF NOT EXISTS idx_conversations_username_updated
					ON conversations(username, updated_at DESC);

				COMMENT ON TABLE conversations IS
					'Stores chat conversation history per user';
				COMMENT ON COLUMN conversations.id IS
					'Unique conversation identifier (conv_<nanos> format)';
				COMMENT ON COLUMN conversations.username IS
					'Owner username for access control';
				COMMENT ON COLUMN conversations.title IS
					'Auto-generated title from first user message';
				COMMENT ON COLUMN conversations.provider IS
					'LLM provider used (e.g. anthropic, openai)';
				COMMENT ON COLUMN conversations.model IS
					'LLM model used (e.g. claude-3-sonnet)';
				COMMENT ON COLUMN conversations.connection IS
					'Database connection name if applicable';
				COMMENT ON COLUMN conversations.messages IS
					'JSONB array of message objects with role, content, timestamps';
				COMMENT ON COLUMN conversations.created_at IS
					'Timestamp when conversation was first created';
				COMMENT ON COLUMN conversations.updated_at IS
					'Timestamp of last message or modification';
			`)
			if err != nil {
				return fmt.Errorf("failed to create conversations table: %w", err)
			}

			// cluster_node_relationships
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS cluster_node_relationships (
					id SERIAL PRIMARY KEY,
					cluster_id INTEGER NOT NULL
						REFERENCES clusters(id) ON DELETE CASCADE,
					source_connection_id INTEGER NOT NULL
						REFERENCES connections(id) ON DELETE CASCADE,
					target_connection_id INTEGER NOT NULL
						REFERENCES connections(id) ON DELETE CASCADE,
					relationship_type VARCHAR(50) NOT NULL,
					is_auto_detected BOOLEAN NOT NULL DEFAULT FALSE,
					created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
					CONSTRAINT chk_no_self_relationship
						CHECK (source_connection_id != target_connection_id),
					CONSTRAINT uq_relationship
						UNIQUE (cluster_id, source_connection_id,
								target_connection_id, relationship_type)
				);

				COMMENT ON TABLE cluster_node_relationships IS
					'Replication relationships between nodes within a cluster';
				COMMENT ON COLUMN cluster_node_relationships.id IS
					'Unique identifier for the relationship';
				COMMENT ON COLUMN cluster_node_relationships.cluster_id IS
					'Reference to the cluster containing both nodes';
				COMMENT ON COLUMN cluster_node_relationships.source_connection_id IS
					'Connection receiving data (e.g., standby or subscriber)';
				COMMENT ON COLUMN cluster_node_relationships.target_connection_id IS
					'Connection providing data (e.g., primary or publisher)';
				COMMENT ON COLUMN cluster_node_relationships.relationship_type IS
					'Type of replication: streams_from, subscribes_to, or replicates_with';
				COMMENT ON COLUMN cluster_node_relationships.is_auto_detected IS
					'TRUE when created by auto-detection, FALSE when manually created';
				COMMENT ON COLUMN cluster_node_relationships.created_at IS
					'Timestamp when the relationship was created';
				COMMENT ON COLUMN cluster_node_relationships.updated_at IS
					'Timestamp when the relationship was last updated';

				CREATE INDEX IF NOT EXISTS idx_cnr_cluster_id
					ON cluster_node_relationships(cluster_id);
				CREATE INDEX IF NOT EXISTS idx_cnr_source_connection_id
					ON cluster_node_relationships(source_connection_id);
				CREATE INDEX IF NOT EXISTS idx_cnr_target_connection_id
					ON cluster_node_relationships(target_connection_id);
			`)
			if err != nil {
				return fmt.Errorf("failed to create cluster_node_relationships table: %w", err)
			}

			// =====================================================================
			// PART 7: pgvector Support (Optional)
			// =====================================================================

			// Check if pgvector extension is available. Under ColdFront
			// the optional setup is skipped here: it runs inside
			// SAVEPOINTs, which pg_duckdb does not allow in a
			// transaction that has already written to Iceberg, as this
			// one has by creating the metrics tables in PART 2, and it
			// cannot move ahead of them because it needs
			// anomaly_candidates (PART 5) and chat_memories (below).
			// EnsureColdFrontEmbeddings creates the same objects after
			// the migrations, each in a transaction of its own.
			var vectorAvailable bool
			if !sm.useColdFrontForMetrics {
				err = tx.QueryRow(ctx, `
				SELECT EXISTS(SELECT 1 FROM pg_available_extensions WHERE name = 'vector')
			`).Scan(&vectorAvailable)
				if err != nil {
					return fmt.Errorf("failed to check vector extension availability: %w", err)
				}
			}

			// The messages below are always shown: each is logged once,
			// when migration #1 runs, and says why a feature is off.
			switch {
			case sm.useColdFrontForMetrics:
				logger.Startup("pgvector setup deferred: metrics are stored in " +
					"ColdFront, so the anomaly and chat memory embeddings are " +
					"created after the migrations")
			case vectorAvailable:
				// pgvector setup runs inside its own SAVEPOINT so a
				// failure here (extension actually missing despite
				// pg_available_extensions, HNSW operator not
				// installed, etc.) only rolls back this block instead
				// of poisoning the outer migration transaction. The
				// previous shape ate the error with logger.Infof and
				// left the surrounding tx aborted, so the next
				// statement failed with SQLSTATE 25P02 and the user
				// saw the wrong error.
				if err := runPgVectorSetup(ctx, tx); err != nil {
					logger.Startupf("pgvector setup skipped, so alerter Tier 2 "+
						"anomaly matching and chat memory embeddings are disabled: %v", err)
					vectorAvailable = false
				}
			default:
				logger.Startup("pgvector extension not available, so alerter " +
					"Tier 2 anomaly matching and chat memory embeddings are disabled")
			}

			// chat_memories
			_, err = tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS chat_memories (
					id         BIGSERIAL PRIMARY KEY,
					username   TEXT NOT NULL,
					scope      TEXT NOT NULL DEFAULT 'user'
						CHECK (scope IN ('user', 'system')),
					category   TEXT NOT NULL,
					content    TEXT NOT NULL,
					pinned     BOOLEAN NOT NULL DEFAULT FALSE,
					model_name TEXT NOT NULL DEFAULT '',
					created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
					updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
				);

				CREATE INDEX IF NOT EXISTS idx_chat_memories_username
					ON chat_memories(username);
				CREATE INDEX IF NOT EXISTS idx_chat_memories_category
					ON chat_memories(category);
				CREATE INDEX IF NOT EXISTS idx_chat_memories_pinned
					ON chat_memories(pinned) WHERE pinned = TRUE;

				COMMENT ON TABLE chat_memories IS
					'Stores per-user and system-level chat memories with optional vector embeddings';
				COMMENT ON COLUMN chat_memories.id IS
					'Auto-generated unique identifier';
				COMMENT ON COLUMN chat_memories.username IS
					'Owner username for access control';
				COMMENT ON COLUMN chat_memories.scope IS
					'Memory scope: user for personal, system for shared';
				COMMENT ON COLUMN chat_memories.category IS
					'Classification category for the memory';
				COMMENT ON COLUMN chat_memories.content IS
					'Text content of the memory';
				COMMENT ON COLUMN chat_memories.pinned IS
					'TRUE when memory is pinned and should not be auto-pruned';
				COMMENT ON COLUMN chat_memories.model_name IS
					'Name of the model used to generate the embedding';
				COMMENT ON COLUMN chat_memories.created_at IS
					'Timestamp when the memory was created';
				COMMENT ON COLUMN chat_memories.updated_at IS
					'Timestamp when the memory was last modified';
			`)
			if err != nil {
				return fmt.Errorf("failed to create chat_memories table: %w", err)
			}

			// Add vector embedding column to chat_memories when
			// pgvector is available. Same SAVEPOINT treatment as the
			// anomaly_embeddings block above: an ALTER TABLE failure
			// must not leave the outer transaction aborted, because
			// the migration still has more statements to run after
			// this point.
			if vectorAvailable {
				if err := runChatMemoryEmbeddingSetup(ctx, tx); err != nil {
					logger.Startupf("chat_memories embedding setup skipped, so "+
						"chat memory embeddings are disabled: %v", err)
				}
			}

			// =====================================================================
			// PART 8: Seed Data - Built-in Alert Rules
			// =====================================================================

			_, err = tx.Exec(ctx, `
				INSERT INTO alert_rules (name, description, category, metric_name, metric_unit, default_operator, default_threshold, default_severity, default_enabled, required_extension, is_built_in)
				VALUES
					-- Connection alerts
					('high_max_connections', 'max_connections setting is very high; consider using a connection pooler', 'connections', 'pg_settings.max_connections', 'connections', '>', 500, 'warning', TRUE, NULL, TRUE),
					('connection_utilization', 'Connection utilization above threshold', 'connections', 'connection_utilization_percent', 'percent', '>', 80, 'warning', TRUE, NULL, TRUE),
					('session_count_anomaly', 'Unusual session count detected; primarily used for anomaly detection of unexpected changes in active session counts', 'connections', 'pg_stat_activity.count', 'sessions', '>', 200, 'warning', TRUE, NULL, TRUE),

					-- Replication alerts
					('replication_lag_bytes', 'Replication lag in bytes exceeds threshold', 'replication', 'pg_stat_replication.lag_bytes', 'bytes', '>', 104857600, 'warning', TRUE, NULL, TRUE),
					('replication_slot_inactive', 'Replication slot is inactive', 'replication', 'pg_replication_slots.inactive', NULL, '==', 1, 'critical', TRUE, NULL, TRUE),
					('replication_standby_disconnected', 'Standby server is not receiving WAL from primary', 'replication', 'pg_stat_replication.standby_disconnected', NULL, '==', 1, 'critical', TRUE, NULL, TRUE),
					('subscription_worker_down', 'Logical replication subscription worker is not running (includes Spock subscriptions)', 'replication', 'pg_node_role.subscription_worker_down', NULL, '==', 1, 'critical', TRUE, NULL, TRUE),

					-- Storage alerts
					('disk_usage_percent', 'Disk usage exceeds threshold', 'storage', 'pg_sys_disk_info.used_percent', 'percent', '>', 80, 'warning', TRUE, 'system_stats', TRUE),
					('disk_usage_critical', 'Disk usage critically high', 'storage', 'pg_sys_disk_info.used_percent', 'percent', '>', 95, 'critical', TRUE, 'system_stats', TRUE),
					('table_bloat_ratio', 'Table bloat ratio exceeds threshold', 'storage', 'table_bloat_ratio', 'percent', '>', 50, 'warning', TRUE, NULL, TRUE),

					-- Performance alerts
					('cpu_usage_high', 'CPU usage exceeds threshold', 'performance', 'pg_sys_cpu_usage_info.processor_time_percent', 'percent', '>', 80, 'warning', TRUE, 'system_stats', TRUE),
					('memory_usage_high', 'Memory usage exceeds threshold', 'performance', 'pg_sys_memory_info.used_percent', 'percent', '>', 85, 'warning', TRUE, 'system_stats', TRUE),
					('load_average_high', 'System load average exceeds threshold', 'performance', 'pg_sys_load_avg_info.load_avg_fifteen_minutes', 'load average', '>', 4, 'warning', TRUE, 'system_stats', TRUE),
					('long_running_queries', 'Queries running longer than threshold', 'performance', 'pg_stat_activity.max_query_duration_seconds', 'seconds', '>', 600, 'warning', TRUE, NULL, TRUE),
					('blocked_queries', 'Blocked queries detected', 'performance', 'pg_stat_activity.blocked_count', 'queries', '>', 5, 'warning', TRUE, NULL, TRUE),

					-- Transaction alerts
					('long_running_transaction', 'Transaction running too long', 'transactions', 'pg_stat_activity.max_xact_duration_seconds', 'seconds', '>', 3600, 'warning', TRUE, NULL, TRUE),
					('idle_in_transaction', 'Connection idle in transaction too long', 'transactions', 'pg_stat_activity.idle_in_transaction_seconds', 'seconds', '>', 300, 'warning', TRUE, NULL, TRUE),
					('transaction_wraparound', 'Transaction ID wraparound approaching; the oldest database transaction ID age exceeds this percentage of the wraparound limit', 'transactions', 'age_percent', 'percent', '>', 75, 'critical', TRUE, NULL, TRUE),

					-- Lock alerts
					('deadlocks_detected', 'Deadlocks detected', 'locks', 'pg_stat_database.deadlocks_delta', 'deadlocks', '>', 0, 'warning', TRUE, NULL, TRUE),
					('lock_wait_time', 'Lock wait time exceeds threshold', 'locks', 'pg_stat_activity.max_lock_wait_seconds', 'seconds', '>', 30, 'warning', TRUE, NULL, TRUE),

					-- WAL and Checkpoint alerts
					('checkpoint_warning', 'Requested checkpoints in the last hour exceed the threshold on a server that is not in recovery; frequent requested checkpoints usually mean max_wal_size is too small', 'wal', 'pg_stat_checkpointer.checkpoints_req_delta', 'checkpoints/hour', '>', 12, 'warning', TRUE, NULL, TRUE),
					('wal_archive_failed', 'WAL archiving failures detected in the last hour', 'wal', 'pg_stat_archiver.failed_count_delta', 'failures/hour', '>', 0, 'critical', TRUE, NULL, TRUE),

					-- Vacuum alerts
					('autovacuum_not_running', 'Table has had dead tuples over its autovacuum threshold in every sample for at least 30 minutes but has not been vacuumed; indicates autovacuum may be blocked or unable to keep up', 'maintenance', 'table_last_autovacuum_hours', 'hours', '>', 1, 'warning', TRUE, NULL, TRUE),
					('dead_tuple_ratio', 'Dead tuple ratio too high on a table with at least 10000 dead tuples', 'maintenance', 'pg_stat_all_tables.dead_tuple_percent', 'percent', '>', 50, 'warning', TRUE, NULL, TRUE),

					-- Statement alerts
					('slow_query_count', 'High number of slow queries', 'queries', 'pg_stat_statements.slow_query_count', 'queries', '>', 10, 'warning', TRUE, 'pg_stat_statements', TRUE),
					('cache_hit_ratio_low', 'Buffer cache hit ratio below threshold in a database reading at least 100 blocks per second from outside shared buffers', 'queries', 'pg_stat_database.cache_hit_ratio', 'percent', '<', 50, 'info', TRUE, NULL, TRUE),

					-- Error alerts
					('temp_files_created', 'Temporary files being created', 'performance', 'pg_stat_database.temp_files_delta', 'files', '>', 100, 'warning', TRUE, NULL, TRUE),

					-- Availability alerts
					('metric_staleness', 'Metrics collection is stale; dashboards may show outdated data', 'availability', 'probe_staleness_ratio', 'ratio', '>', 3, 'warning', TRUE, NULL, TRUE)
				ON CONFLICT (name) DO NOTHING;
			`)
			if err != nil {
				return fmt.Errorf("failed to insert built-in alert rules: %w", err)
			}

			return nil
		},
	})

	// Migration #2: Add dismissed column to clusters table
	// Dismissed clusters are soft-deleted auto-detected clusters that
	// should not be recreated by auto-detection refresh cycles.
	sm.migrations = append(sm.migrations, Migration{
		Version:     2,
		Description: "Add dismissed column to clusters table",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				ALTER TABLE clusters
					ADD COLUMN IF NOT EXISTS dismissed BOOLEAN NOT NULL DEFAULT FALSE;

				COMMENT ON COLUMN clusters.dismissed IS
					'Whether the cluster has been soft-deleted (dismissed) by a user; dismissed clusters are hidden from the UI and auto-detection will not reassign connections to them';
			`)
			if err != nil {
				return fmt.Errorf("failed to add dismissed column to clusters: %w", err)
			}

			return nil
		},
	})

	// Migration #3: Add Spock exception_log and resolutions metrics tables,
	// seed the matching probe_configs rows, and seed six new built-in alert
	// rules covering Spock recent-count thresholds and replication-slot WAL
	// retention warn/critical tiers. The migration is forward-only and
	// idempotent: CREATE TABLE IF NOT EXISTS for the metrics tables and
	// ON CONFLICT DO NOTHING on the seed rows.
	sm.migrations = append(sm.migrations, Migration{
		Version:     3,
		Description: "Add Spock metrics tables and seed Spock/slot retention alert rules",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			// metrics.spock_exception_log
			//
			// Captures rows pulled from spock.exception_log within a rolling
			// 15-minute source-side window. The composite primary key prefixes
			// the natural Spock identity columns with collector keys
			// (connection_id, database_name, collected_at) so re-collected
			// rows from a still-open window slot in cleanly. database_name is
			// part of the key because the probe is database-scoped: when Spock
			// is installed in more than one database on the same monitored
			// connection, the probe writes one set of rows per database and
			// the natural Spock keys (remote_origin, remote_commit_ts,
			// command_counter, retry_errored_at) collide across databases
			// without the database_name discriminator.
			err := sm.execMetricsDDL(ctx, tx, "spock_exception_log", `
				CREATE TABLE IF NOT EXISTS metrics.spock_exception_log (
					connection_id INTEGER NOT NULL,
					database_name TEXT NOT NULL,
					collected_at TIMESTAMPTZ NOT NULL,
					remote_origin OID NOT NULL,
					remote_commit_ts TIMESTAMPTZ NOT NULL,
					command_counter INTEGER NOT NULL,
					retry_errored_at TIMESTAMPTZ NOT NULL,
					remote_xid BIGINT NOT NULL,
					local_origin OID,
					local_commit_ts TIMESTAMPTZ,
					table_schema TEXT,
					table_name TEXT,
					operation TEXT,
					local_tup JSONB,
					remote_old_tup JSONB,
					remote_new_tup JSONB,
					ddl_statement TEXT,
					ddl_user TEXT,
					error_message TEXT,
					PRIMARY KEY (connection_id, database_name, collected_at, remote_origin, remote_commit_ts, command_counter, retry_errored_at)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.spock_exception_log IS
					'Rolling 15-minute snapshots of rows from the Spock extension''s exception_log catalog';
				COMMENT ON COLUMN metrics.spock_exception_log.database_name IS
					'Source database the row was collected from; included in the primary key to disambiguate rows when Spock is installed in multiple databases on the same monitored connection';

				CREATE INDEX IF NOT EXISTS idx_spock_exception_log_conn_time
					ON metrics.spock_exception_log(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create metrics.spock_exception_log: %w", err)
			}
			// Use addConstraintIfMissing rather than the prior
			// DROP CONSTRAINT IF EXISTS / ADD CONSTRAINT pair. The
			// drop/add pattern is unsafe under concurrent writers
			// because there is a window where the FK is absent; the
			// catalog-check variant leaves an existing constraint
			// completely untouched.
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.spock_exception_log",
				"fk_spock_exception_log_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// metrics.spock_resolutions
			//
			// Captures rows pulled from spock.resolutions within a rolling
			// 15-minute source-side window. xid and pg_lsn columns are stored
			// as TEXT so they round-trip cleanly via the standard COPY path.
			// database_name is part of the primary key because the per-
			// database resolutions.id sequence is independent across
			// databases; without the discriminator two rows with the same id
			// collected from different databases on the same monitored
			// connection would collide on the composite key.
			err = sm.execMetricsDDL(ctx, tx, "spock_resolutions", `
				CREATE TABLE IF NOT EXISTS metrics.spock_resolutions (
					connection_id INTEGER NOT NULL,
					database_name TEXT NOT NULL,
					collected_at TIMESTAMPTZ NOT NULL,
					id INTEGER NOT NULL,
					node_name NAME NOT NULL,
					log_time TIMESTAMPTZ NOT NULL,
					relname TEXT,
					idxname TEXT,
					conflict_type TEXT,
					conflict_resolution TEXT,
					local_origin INTEGER,
					local_tuple TEXT,
					local_xid TEXT,
					local_timestamp TIMESTAMPTZ,
					remote_origin INTEGER,
					remote_tuple TEXT,
					remote_xid TEXT,
					remote_timestamp TIMESTAMPTZ,
					remote_lsn TEXT,
					PRIMARY KEY (connection_id, database_name, collected_at, id, node_name)
				) PARTITION BY RANGE (collected_at);

				COMMENT ON TABLE metrics.spock_resolutions IS
					'Rolling 15-minute snapshots of rows from the Spock extension''s resolutions catalog';
				COMMENT ON COLUMN metrics.spock_resolutions.database_name IS
					'Source database the row was collected from; included in the primary key to disambiguate rows because the spock.resolutions.id sequence is per-database, not per-connection';

				CREATE INDEX IF NOT EXISTS idx_spock_resolutions_conn_time
					ON metrics.spock_resolutions(connection_id, collected_at DESC);
			`)
			if err != nil {
				return fmt.Errorf("failed to create metrics.spock_resolutions: %w", err)
			}
			// See the note above the spock_exception_log helper call.
			if err := sm.addMetricsConstraint(ctx, tx,
				"metrics.spock_resolutions",
				"fk_spock_resolutions_connection_id",
				"FOREIGN KEY (connection_id) REFERENCES connections(id) ON DELETE CASCADE",
			); err != nil {
				return err
			}

			// Seed global probe_configs for the two new probes. ON CONFLICT
			// DO NOTHING preserves any operator override that may already
			// exist (matching the v1 seed's behavior).
			_, err = tx.Exec(ctx, `
				INSERT INTO probe_configs (connection_id, is_enabled, name, description, collection_interval_seconds, retention_days)
				VALUES
					(NULL, TRUE, 'spock_exception_log', 'Captures rows added to spock.exception_log in a rolling 15-minute window', 60, 7),
					(NULL, TRUE, 'spock_resolutions', 'Captures rows added to spock.resolutions in a rolling 15-minute window', 60, 7)
				ON CONFLICT DO NOTHING;
			`)
			if err != nil {
				return fmt.Errorf("failed to seed Spock probe_configs: %w", err)
			}

			// Seed built-in alert rules. ON CONFLICT (name) DO NOTHING
			// preserves operator overrides on previously seeded rules.
			// The two slot-retention rules carry required_extension = NULL
			// because slot retention applies to every PostgreSQL deployment.
			_, err = tx.Exec(ctx, `
				INSERT INTO alert_rules (name, description, category, metric_name, metric_unit, default_operator, default_threshold, default_severity, default_enabled, required_extension, is_built_in)
				VALUES
					-- Spock exception_log content rules.
					('spock_recent_exceptions_present', 'Spock has logged at least one exception in the last 15 minutes', 'replication', 'spock_exception_log.recent_count', 'exceptions', '>=', 1, 'warning', TRUE, 'spock', TRUE),
					('spock_recent_exceptions_high', 'Spock has logged a high number of exceptions in the last 15 minutes', 'replication', 'spock_exception_log.recent_count', 'exceptions', '>=', 10, 'critical', TRUE, 'spock', TRUE),

					-- Spock resolutions content rules.
					('spock_recent_resolutions_present', 'Spock has auto-resolved at least one conflict in the last 15 minutes', 'replication', 'spock_resolutions.recent_count', 'resolutions', '>=', 1, 'warning', TRUE, 'spock', TRUE),
					('spock_recent_resolutions_high', 'Spock has auto-resolved a high number of conflicts in the last 15 minutes', 'replication', 'spock_resolutions.recent_count', 'resolutions', '>=', 25, 'critical', TRUE, 'spock', TRUE),

					-- Replication slot WAL retention tiers.
					('replication_slot_retention_warn', 'A replication slot is retaining more than 1 GiB of WAL', 'replication', 'pg_replication_slots.max_retained_bytes', 'bytes', '>=', 1073741824, 'warning', TRUE, NULL, TRUE),
					('replication_slot_retention_high', 'A replication slot is retaining more than 10 GiB of WAL', 'replication', 'pg_replication_slots.max_retained_bytes', 'bytes', '>=', 10737418240, 'critical', TRUE, NULL, TRUE)
				ON CONFLICT (name) DO NOTHING;
			`)
			if err != nil {
				return fmt.Errorf("failed to seed Spock and slot retention alert rules: %w", err)
			}

			return nil
		},
	})

	// Migration #4: Datastore schema performance improvements.
	//
	// Two independent changes bundled into one migration:
	//
	//   1. Add a partial index on anomaly_candidates that matches the
	//      alerter's hot "unprocessed candidates" predicate, so the
	//      sweeper stops sequential-scanning the full ~2M-row table on
	//      every poll. The index only covers rows where
	//      processed_at IS NULL AND tier1_pass = TRUE, so it stays tiny.
	//
	//   2. Drop two redundant secondary indexes on the partitioned
	//      metrics tables (pg_stat_all_indexes and pg_stat_statements).
	//      Each redundant index leads with (connection_id, database_name,
	//      collected_at DESC) and is covered by the more specific
	//      "_object" index that already exists on each table. Dropping
	//      the partitioned parent index cascades to every attached
	//      child-partition index automatically (child indexes are
	//      "owned" by the partitioned parent, not standalone), so no
	//      pg_inherits walk is required.
	//
	// A plain CREATE INDEX (not CONCURRENTLY) is used for (1). The
	// table is on the order of ~2M rows and the partial WHERE clause
	// keeps the index very small, so a brief AccessExclusive lock is
	// acceptable and keeps the migration transactional. DROP INDEX in
	// (2) is fast and safe inside the same transaction.
	sm.migrations = append(sm.migrations, Migration{
		Version:     4,
		Description: "Add anomaly_candidates unprocessed partial index and drop redundant metrics indexes",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			// (1) Partial index for the alerter's hot
			// GetUnprocessedAnomalyCandidates query. The predicate
			// matches exactly so the planner can use the index, and
			// the leading column (detected_at ASC) matches the query's
			// ORDER BY for an index-only sort.
			//
			// Plain CREATE INDEX takes a brief AccessExclusive lock
			// but is transactional; CREATE INDEX CONCURRENTLY cannot
			// run inside a transaction. The table is ~2M rows and the
			// partial WHERE leaves only a small queue behind, so the
			// lock window is short.
			_, err := tx.Exec(ctx, `
				CREATE INDEX IF NOT EXISTS idx_anomaly_candidates_unprocessed
					ON anomaly_candidates (detected_at ASC)
					WHERE processed_at IS NULL AND tier1_pass = TRUE;

				COMMENT ON INDEX idx_anomaly_candidates_unprocessed IS
					'Hot path index for the alerter sweeper query that pulls unprocessed tier-1 candidates ordered by detected_at; partial WHERE keeps the index tiny because it only covers rows still in the queue';
			`)
			if err != nil {
				return fmt.Errorf("failed to create idx_anomaly_candidates_unprocessed: %w", err)
			}

			// (2) Drop the redundant partitioned indexes. On databases
			// originally migrated under v1..v3 these indexes will
			// exist on the parent partitioned table with attached
			// child indexes on every weekly partition; DROP INDEX on
			// the parent cascades to those children. On fresh v4
			// installs the indexes were never created, so the
			// IF EXISTS clause keeps the migration idempotent. Under
			// ColdFront the metrics views never had these indexes.
			if sm.useColdFrontForMetrics {
				return nil
			}
			_, err = tx.Exec(ctx, `
				DROP INDEX IF EXISTS metrics.idx_pg_stat_all_indexes_conn_db_time;
				DROP INDEX IF EXISTS metrics.idx_pg_stat_statements_conn_db_time;
			`)
			if err != nil {
				return fmt.Errorf("failed to drop redundant metrics indexes: %w", err)
			}

			return nil
		},
	})

	// Migration #5: Add earliest_sample_at column to metric_baselines.
	// The alerter's warmup gate uses this timestamp to decide whether a
	// baseline has accumulated enough lookback-window coverage to drive
	// anomaly detection; NULL means the warmup gate fails closed for
	// the row until the next baseline refresh populates a value.
	sm.migrations = append(sm.migrations, Migration{
		Version:     5,
		Description: "Add earliest_sample_at column to metric_baselines",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				ALTER TABLE metric_baselines
					ADD COLUMN IF NOT EXISTS earliest_sample_at TIMESTAMPTZ;

				COMMENT ON COLUMN metric_baselines.earliest_sample_at IS
					'Timestamp of the earliest sample observed for this (connection, metric) pair within the alerter baseline lookback window. Used by the alerter''s warmup gate to decide whether the baseline is mature enough to drive anomaly detection. NULL means the warmup gate fails closed for this row until the next baseline refresh populates a value.';
			`)
			if err != nil {
				return fmt.Errorf("failed to add earliest_sample_at column to metric_baselines: %w", err)
			}

			return nil
		},
	})

	// Migration #6 widens the two embedding columns from the original
	// vector(1536) declaration to halfvec(4000), so non-OpenAI providers
	// (Gemini 3072, Voyage, Ollama) can store embeddings of any size up
	// to 4000 dimensions. The application zero-pads every vector to 4000
	// before storage and searching, which leaves cosine distance
	// unchanged. See GitHub issue #294.
	sm.migrations = append(sm.migrations, Migration{
		Version:     6,
		Description: "Widen embedding columns to halfvec(4000) for multi-provider support",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			// Under ColdFront migration #1 skipped the pgvector setup, so
			// there is no embedding column to widen, and the upgrade's
			// SAVEPOINT is avoided. EnsureColdFrontEmbeddings creates the
			// columns at halfvec(4000) directly.
			if sm.useColdFrontForMetrics {
				return nil
			}

			if err := upgradeEmbeddingColumnToHalfvec(ctx, tx,
				"chat_memories", "embedding",
				"idx_chat_memories_embedding",
				"CREATE INDEX IF NOT EXISTS idx_chat_memories_embedding "+
					"ON public.chat_memories USING hnsw (embedding halfvec_cosine_ops)",
			); err != nil {
				return fmt.Errorf(
					"failed to widen chat_memories.embedding: %w", err)
			}

			if err := upgradeEmbeddingColumnToHalfvec(ctx, tx,
				"anomaly_embeddings", "embedding",
				"idx_anomaly_embeddings_vector",
				"CREATE INDEX IF NOT EXISTS idx_anomaly_embeddings_vector "+
					"ON public.anomaly_embeddings USING hnsw (embedding halfvec_cosine_ops)",
			); err != nil {
				return fmt.Errorf(
					"failed to widen anomaly_embeddings.embedding: %w", err)
			}

			return nil
		},
	})

	// Migration #7: Add relation-size columns to the table and index
	// metrics tables so the object-detail dashboards can report storage
	// footprint alongside the access statistics already collected for the
	// same relations. The columns land on the partitioned parent tables;
	// PostgreSQL 14-18 propagate ADD COLUMN to existing and future
	// partitions automatically, so no per-partition DDL is needed.
	sm.migrations = append(sm.migrations, Migration{
		Version:     7,
		Description: "Add table_size and index_size columns to table and index metrics",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			err := sm.execMetricsAlter(ctx, tx, `
				ALTER TABLE metrics.pg_stat_all_tables
					ADD COLUMN IF NOT EXISTS table_size BIGINT;

				COMMENT ON COLUMN metrics.pg_stat_all_tables.table_size IS
					'On-disk size of the table in bytes as reported by pg_table_size: heap plus TOAST plus free-space and visibility maps. Indexes are excluded because they are reported per index in metrics.pg_stat_all_indexes; TOAST is included so tables with large or toasted columns are not undercounted.';

				ALTER TABLE metrics.pg_stat_all_indexes
					ADD COLUMN IF NOT EXISTS index_size BIGINT;

				COMMENT ON COLUMN metrics.pg_stat_all_indexes.index_size IS
					'On-disk size of the index in bytes as reported by pg_relation_size, the standard index size figure covering the index relation''s main fork.';
			`)
			if err != nil {
				return fmt.Errorf("failed to add relation-size columns to metrics tables: %w", err)
			}

			return nil
		},
	})

	// Migration #8 realigns three built-in alert rules with the metric
	// semantics the alerter actually implements. See GitHub issue #406.
	//
	// checkpoint_warning previously read "more than 50 requested
	// checkpoints", but the metric only ever reported the increase seen
	// between two consecutive samples of a 600 second probe, so the rule
	// could not fire. The metric now reports requested checkpoints per
	// hour, and the shipped threshold drops to a level a real server can
	// reach. The threshold update is deliberately conditional on the row
	// still carrying the old shipped default, so an operator who has
	// tuned the value keeps it.
	//
	// wal_archive_failed and transaction_wraparound keep their thresholds
	// and only gain descriptions and units that state the window and the
	// denominator, because both were previously silent about them.
	sm.migrations = append(sm.migrations, Migration{
		Version:     8,
		Description: "Realign checkpoint, WAL archiving and wraparound alert rule semantics",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				UPDATE alert_rules
				SET default_threshold = 12
				WHERE name = 'checkpoint_warning'
				  AND is_built_in
				  AND default_threshold = 50;

				UPDATE alert_rules
				SET description = 'Requested checkpoints in the last hour exceed the threshold; frequent requested checkpoints usually mean max_wal_size is too small',
				    metric_unit = 'checkpoints/hour'
				WHERE name = 'checkpoint_warning'
				  AND is_built_in;

				UPDATE alert_rules
				SET description = 'WAL archiving failures detected in the last hour',
				    metric_unit = 'failures/hour'
				WHERE name = 'wal_archive_failed'
				  AND is_built_in;

				UPDATE alert_rules
				SET description = 'Transaction ID wraparound approaching; the oldest database transaction ID age exceeds this percentage of the wraparound limit'
				WHERE name = 'transaction_wraparound'
				  AND is_built_in;

				COMMENT ON COLUMN alert_rules.metric_unit IS
					'Unit the metric is reported in. Rate-style units name their window explicitly (for example ''checkpoints/hour''), because the alerter evaluates those metrics over a fixed one hour window rather than reporting an absolute counter.';
			`)
			if err != nil {
				return fmt.Errorf("failed to realign built-in alert rule semantics: %w", err)
			}

			return nil
		},
	})

	sm.migrations = append(sm.migrations, Migration{
		Version:     9,
		Description: "Add maintenance_runs table to persist background task completions",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				CREATE TABLE IF NOT EXISTS maintenance_runs (
					task TEXT PRIMARY KEY,
					last_run_at TIMESTAMPTZ NOT NULL
				);

				COMMENT ON TABLE maintenance_runs IS
					'Records when each periodic background maintenance task last completed, so the schedule survives a collector restart. Without this the partition dropper only ran after a fixed period of unbroken uptime, and a collector that restarted more often than that never enforced retention at all.';
				COMMENT ON COLUMN maintenance_runs.task IS
					'Stable identifier for the maintenance task, for example partition_retention for the metrics partition dropper.';
				COMMENT ON COLUMN maintenance_runs.last_run_at IS
					'Timestamp at which the task last completed successfully; the next run is scheduled relative to this rather than to process start.';
			`)
			if err != nil {
				return fmt.Errorf("failed to create maintenance_runs table: %w", err)
			}

			return nil
		},
	})

	// Migration #10: Record pg_stat_statements_info.stats_reset alongside
	// each pg_stat_statements sample so the server's rate derivation can
	// tell a genuine counter reset from ordinary growth. See GitHub issue
	// #402. As with migration 7, the column lands on the partitioned
	// parent and PostgreSQL 14-18 propagate ADD COLUMN to existing and
	// future partitions automatically, so no per-partition DDL is needed.
	sm.migrations = append(sm.migrations, Migration{
		Version:     10,
		Description: "Add stats_reset column to pg_stat_statements metrics",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			err := sm.execMetricsAlter(ctx, tx, `
				ALTER TABLE metrics.pg_stat_statements
					ADD COLUMN IF NOT EXISTS stats_reset TIMESTAMPTZ;

				COMMENT ON COLUMN metrics.pg_stat_statements.stats_reset IS
					'Value of pg_stat_statements_info.stats_reset on the monitored server at collection time: when the extension''s statistics were last reset with pg_stat_statements_reset(). NULL where the pg_stat_statements_info view is unavailable (pg_stat_statements before 1.9, shipped with PostgreSQL 14). A change in this value between two consecutive samples tells the server''s rate derivation that the cumulative counters were reset, so the pair must not be treated as a delta.';
			`)
			if err != nil {
				return fmt.Errorf("failed to add stats_reset column to pg_stat_statements metrics: %w", err)
			}

			return nil
		},
	})

	// Migration #11 finishes the fixed-window realignment that #8 began.
	// See GitHub issue #409.
	//
	// deadlocks_detected and temp_files_created previously reported the
	// increase seen between two consecutive samples, so their meaning
	// changed with the probe interval. The alerter now sums positive
	// per-sample deltas over a one hour window, and the descriptions and
	// units state that. Thresholds are untouched: more than zero
	// deadlocks and more than 100 temporary files per hour keep their
	// meaning under the new window, and any operator tuning survives.
	//
	// table_bloat_ratio duplicated dead_tuple_ratio with a different
	// denominator and its registry entry is removed. The rule row stays
	// so historical alerts remain attributable, but it is disabled and
	// its open alerts are cleared the same way the alerter resolves one.
	sm.migrations = append(sm.migrations, Migration{
		Version:     11,
		Description: "Report deadlocks and temporary files per hour and retire table_bloat_ratio",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				UPDATE alert_rules
				SET description = 'Deadlocks detected in the last hour',
				    metric_unit = 'deadlocks/hour'
				WHERE name = 'deadlocks_detected'
				  AND is_built_in;

				UPDATE alert_rules
				SET description = 'Temporary files created in the last hour exceed the threshold; usually means work_mem is too small for sort and hash operations',
				    metric_unit = 'files/hour'
				WHERE name = 'temp_files_created'
				  AND is_built_in;

				UPDATE alert_rules
				SET default_enabled = FALSE,
				    description = 'Retired: duplicated dead_tuple_ratio with a different denominator. Kept so historical alerts remain attributable.'
				WHERE name = 'table_bloat_ratio'
				  AND is_built_in;

				UPDATE alerts
				SET status = 'cleared',
				    cleared_at = NOW()
				WHERE status IN ('active', 'acknowledged')
				  AND rule_id = (SELECT id FROM alert_rules WHERE name = 'table_bloat_ratio');
			`)
			if err != nil {
				return fmt.Errorf("failed to realign deadlock and temporary file alert rules and retire table_bloat_ratio: %w", err)
			}

			return nil
		},
	})

	// Migration #12: Add query_id to the activity metrics so an activity
	// sample can be joined to metrics.pg_stat_statements.queryid, which is
	// what lets the server attribute a client address to a query (GitHub
	// issue #384). The column lands on the partitioned parent table;
	// PostgreSQL 14-18 propagate ADD COLUMN to existing and future
	// partitions automatically, so no per-partition DDL is needed.
	sm.migrations = append(sm.migrations, Migration{
		Version:     12,
		Description: "Add query_id column to activity metrics",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			err := sm.execMetricsAlter(ctx, tx, `
				ALTER TABLE metrics.pg_stat_activity
					ADD COLUMN IF NOT EXISTS query_id BIGINT;

				COMMENT ON COLUMN metrics.pg_stat_activity.query_id IS
					'pg_stat_activity.query_id of the statement the backend was running when sampled. NULL on servers before PostgreSQL 14, where the column does not exist, where compute_query_id is off, and for idle backends. It is the join key to metrics.pg_stat_statements.queryid, and because pg_stat_activity is a point-in-time view the association is best-effort: only statements in flight at sample time are captured.';
			`)
			if err != nil {
				return fmt.Errorf("failed to add query_id column to activity metrics: %w", err)
			}

			return nil
		},
	})

	// Migration #13: Store an estimated available memory figure alongside
	// each pg_sys_memory_info sample. See GitHub issue #429.
	//
	// The system_stats extension does not expose the kernel's
	// MemAvailable: pg_sys_memory_info() returns the same twelve columns
	// in versions 1.0 through 4.0, and the only availability-ish column,
	// avail_page_file, is a Windows page file figure. The collector
	// reaches the monitored host only over SQL through that extension, so
	// /proc/meminfo is out of reach and the kernel figure cannot be
	// obtained today. The collector therefore estimates the value as
	// free_memory + cache_total and stores it, rather than computing it
	// in the client, so that when system_stats later gains MemAvailable
	// the probe can swap its source while the column, its retention and
	// the chart drawn from it all stay as they are.
	//
	// As with migrations 7 and 10, the column lands on the partitioned
	// parent and PostgreSQL 14-18 propagate ADD COLUMN to existing and
	// future partitions automatically, so no per-partition DDL is needed.
	sm.migrations = append(sm.migrations, Migration{
		Version:     13,
		Description: "Add estimated available_memory column to pg_sys_memory_info metrics",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			err := sm.execMetricsAlter(ctx, tx, `
				ALTER TABLE metrics.pg_sys_memory_info
					ADD COLUMN IF NOT EXISTS available_memory BIGINT;

				COMMENT ON COLUMN metrics.pg_sys_memory_info.available_memory IS
					'Estimated memory available for new workloads without swapping, in bytes: the sum of free_memory and cache_total at collection time. This is an estimate, not the kernel''s MemAvailable, because the system_stats extension does not expose that figure and the collector reads the monitored host only over SQL. It overestimates availability where non-reclaimable slab is large or where much of the page cache is dirty, since neither can be reclaimed on demand. NULL where either input was missing or was not an integer value.';
			`)
			if err != nil {
				return fmt.Errorf("failed to add available_memory column to pg_sys_memory_info metrics: %w", err)
			}

			return nil
		},
	})

	// Migration #14: add Telegram as a notification channel type. See
	// GitHub issue #475.
	//
	// Telegram delivers through the Bot API rather than an incoming
	// webhook URL, so a channel needs two pieces of configuration: a bot
	// token (a bearer credential, stored encrypted like every other
	// channel secret) and the chat to post into.
	//
	// The channel_type CHECK has to be widened to accept 'telegram'. A
	// CHECK constraint cannot be altered in place, so it is dropped and
	// re-added. addConstraintIfMissing is deliberately not used here: it
	// only adds a constraint that is absent and will leave an existing,
	// narrower definition in place, which is exactly the case this
	// migration has to fix. The original constraint was declared inline
	// on the column, so PostgreSQL auto-named it
	// notification_channels_channel_type_check; the widened one is added
	// under an explicit name so future migrations need not guess. Both
	// names are dropped IF EXISTS first, which makes the statement
	// idempotent whichever of the two an install currently carries.
	//
	// Widening a CHECK is strictly more permissive: every row that
	// satisfied the old predicate satisfies the new one. The migration
	// runs inside a transaction that holds ACCESS EXCLUSIVE on the table
	// from the first ALTER onwards, so no concurrent session can insert
	// a row in the window between the DROP and the ADD, and the ADD's
	// validation scan cannot fail on pre-existing data.
	sm.migrations = append(sm.migrations, Migration{
		Version:     14,
		Description: "Add Telegram notification channel support",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				ALTER TABLE notification_channels
					ADD COLUMN IF NOT EXISTS telegram_bot_token_encrypted TEXT;

				ALTER TABLE notification_channels
					ADD COLUMN IF NOT EXISTS telegram_chat_id TEXT;

				COMMENT ON COLUMN notification_channels.telegram_bot_token_encrypted IS
					'Telegram Bot API token, encrypted with the server secret. Used to build the sendMessage URL https://api.telegram.org/bot<token>/sendMessage; it is a bearer credential and must never be logged or returned to a client.';

				COMMENT ON COLUMN notification_channels.telegram_chat_id IS
					'Telegram chat the alerter posts to. Stored as text because the Bot API accepts either a numeric chat ID or an @channelusername.';

				COMMENT ON TABLE notification_channels IS
					'Notification channels for delivering alerts (Slack, Mattermost, Telegram, webhook, email)';

				ALTER TABLE notification_channels
					DROP CONSTRAINT IF EXISTS notification_channels_channel_type_check;

				ALTER TABLE notification_channels
					DROP CONSTRAINT IF EXISTS chk_notification_channels_channel_type;

				ALTER TABLE notification_channels
					ADD CONSTRAINT chk_notification_channels_channel_type
					CHECK (channel_type IN ('slack', 'mattermost', 'telegram', 'webhook', 'email'));
			`)
			if err != nil {
				return fmt.Errorf("failed to add Telegram notification channel support: %w", err)
			}

			return nil
		},
	})

	// Migration #15: Add the covering index that the windowed top-queries
	// aggregation reads. See GitHub issue #387.
	//
	// /api/v1/metrics/top-queries now differences the cumulative
	// pg_stat_statements counters across a requested window, with a LAG
	// partitioned by the statement identity (queryid, userid, dbid,
	// toplevel) and ordered by collected_at, after first keeping one copy
	// per identity and collected_at of a counter the probe sampled through
	// several databases. Neither existing index offers that order:
	// idx_pg_stat_statements_conn_time leads with collected_at after the
	// connection, and both the primary key and idx_pg_stat_statements_object
	// put database_name ahead of queryid and collected_at ahead of the rest
	// of the identity. The aggregation therefore had to sort every row in
	// the window, which on a 30-day window of 1.3 million samples spilled
	// several hundred megabytes to temporary files.
	//
	// The key columns are the connection, then the identity in the order
	// the window declares it, then collected_at, then database_name, which
	// is what lets the planner satisfy the whole ORDER BY of the sample scan
	// from the index: connection_id is an equality, the identity columns
	// give the partitioning, collected_at gives the ordering within each
	// partition, and the trailing database_name makes the copy the DISTINCT
	// ON keeps a stable choice. Because the table is partitioned by
	// collected_at, the per-partition scans are combined with a Merge
	// Append, which preserves that order across partitions.
	//
	// The INCLUDE list is every counter the aggregation reads. Without it
	// the scan has to visit the heap for each of those million-odd rows in
	// index order, which is random access over the whole window and
	// measured slower than the sort it replaced. The query text is left
	// out: it is the widest column in the table by a wide margin, and
	// including it took the index from about 305MB to about 889MB against
	// a 1756MB table on the test fixture. The server resolves the text
	// separately, once per row of the page it returns, through
	// idx_pg_stat_statements_object.
	//
	// On that fixture the index took a 30-day page from 11.5 to 5.5
	// seconds, and cost about 39% on insert time and 56% on WAL volume for
	// a realistic collector batch.
	//
	// A plain CREATE INDEX is used rather than CREATE INDEX CONCURRENTLY,
	// which cannot run inside a transaction and so cannot be used by this
	// migration framework at all. Creating an index on a partitioned parent
	// builds one on every attached partition, so on an installation with a
	// long retention this takes a while and blocks the collector's inserts
	// while it runs: about 15 seconds for 2.6 million rows on the test
	// fixture. IF NOT EXISTS keeps the migration idempotent and makes it a
	// no-op on installations created after the index joined the
	// consolidated schema.
	sm.migrations = append(sm.migrations, Migration{
		Version:     15,
		Description: "Add covering index for the windowed top-queries aggregation",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			// A ColdFront view cannot be indexed.
			if sm.useColdFrontForMetrics {
				return nil
			}

			_, err := tx.Exec(ctx, `
				CREATE INDEX IF NOT EXISTS idx_pg_stat_statements_identity_time
					ON metrics.pg_stat_statements(connection_id, queryid, userid, dbid,
						toplevel, collected_at, database_name)
					INCLUDE (calls, total_exec_time, rows, shared_blks_hit,
						shared_blks_read, min_exec_time, max_exec_time);

				COMMENT ON INDEX metrics.idx_pg_stat_statements_identity_time IS
					'Covers the windowed delta aggregation behind /api/v1/metrics/top-queries. The key columns are the statement identity that pg_stat_statements counters are cumulative within (queryid, userid, dbid, toplevel), then collected_at, then database_name: that is the order the aggregation needs both to keep one copy of a counter sampled through several databases and to LAG over each identity, so it reads the rows already sorted instead of sorting them. The INCLUDE columns are every counter the aggregation reads, which makes the scan index-only; the query text is deliberately excluded because it would roughly triple the size of the index.';
			`)
			if err != nil {
				return fmt.Errorf("failed to create idx_pg_stat_statements_identity_time: %w", err)
			}

			return nil
		},
	})

	// Migration #16: Seed the probe_unavailable built-in alert rule. See
	// GitHub issue #512.
	//
	// metric_staleness cannot report a probe that has stopped collecting
	// because the alerter's staleness evaluator skips probes whose
	// availability flag is false, and it must: a probe whose extension
	// will never be installed sits at is_available = FALSE for ever and
	// would otherwise pin a permanent staleness alert to every such probe
	// on every connection. The probe an operator actually cares about,
	// the one that was collecting yesterday and is not collecting today,
	// was skipped along with those, so nothing reported it at all.
	//
	// The new rule reports exactly that transition. Its metric is the
	// availability flag, which the alerter supplies as 0 for an
	// unavailable probe and 1 for one that is collecting, so the seeded
	// "< 1" is violated for as long as the probe stays unavailable;
	// metric_unit is NULL because the value is a flag rather than a
	// quantity, matching replication_slot_inactive and the other boolean
	// rules. required_extension is NULL because the rule applies to every
	// probe on every deployment.
	//
	// ON CONFLICT (name) DO NOTHING preserves an operator's edits on an
	// installation that already carries a rule of this name, in the same
	// way as the seeds in migrations #1 and #3.
	sm.migrations = append(sm.migrations, Migration{
		Version:     16,
		Description: "Seed the probe_unavailable built-in alert rule",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				INSERT INTO alert_rules (name, description, category, metric_name, metric_unit, default_operator, default_threshold, default_severity, default_enabled, required_extension, is_built_in)
				VALUES
					('probe_unavailable', 'A probe that was collecting has stopped being available; metric collection for it has stopped', 'availability', 'probe_available', NULL, '<', 1, 'warning', TRUE, NULL, TRUE)
				ON CONFLICT (name) DO NOTHING;
			`)
			if err != nil {
				return fmt.Errorf("failed to seed the probe_unavailable alert rule: %w", err)
			}

			return nil
		},
	})

	// Migration #17: make connections.description NOT NULL.
	//
	// The column was declared TEXT DEFAULT '' but left nullable, and
	// the server's INSERT names the column explicitly, so a connection
	// created without a description stored NULL rather than the
	// default. The server scans the column into a plain string, so one
	// such row made every connection list request fail for every user
	// (GitHub issue #540). The server now writes '' and reads NULL as
	// '', but existing rows are backfilled here and the constraint is
	// added so that no other writer can reintroduce a NULL.
	//
	// Every statement is idempotent: the UPDATE touches only NULL rows,
	// and re-applying SET NOT NULL or SET DEFAULT is a no-op. The table
	// is locked before the backfill so that an older server still
	// running cannot insert a NULL between the UPDATE and SET NOT NULL
	// and fail the migration; the connections table holds one row per
	// monitored server, so the lock is held only briefly.
	sm.migrations = append(sm.migrations, Migration{
		Version:     17,
		Description: "Backfill and require connections.description",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				LOCK TABLE connections IN ACCESS EXCLUSIVE MODE;

				UPDATE connections SET description = '' WHERE description IS NULL;

				ALTER TABLE connections
					ALTER COLUMN description SET DEFAULT '',
					ALTER COLUMN description SET NOT NULL;

				COMMENT ON COLUMN connections.description IS
					'User-provided description; the empty string when none was given';
			`)
			if err != nil {
				return fmt.Errorf("failed to make connections.description NOT NULL: %w", err)
			}

			return nil
		},
	})

	// Migration #18: Record what the alerter's last "keep" re-evaluation
	// of an acknowledged anomaly alert was based on. See GitHub issue
	// #575.
	//
	// The alerter sent each acknowledged anomaly alert back to the LLM
	// every time it fell due, although the prompt's inputs rarely change
	// between runs, so most of those paid calls repeated a question that
	// had already been answered. It now stores a hash of the prompt
	// inputs when the LLM answers "keep", and skips the call while the
	// hash is unchanged. NULL means there is no answer to reuse, which is
	// the right state for every existing alert, so no backfill is needed.
	sm.migrations = append(sm.migrations, Migration{
		Version:     18,
		Description: "Add reevaluation_fingerprint column to alerts",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				ALTER TABLE alerts
					ADD COLUMN IF NOT EXISTS reevaluation_fingerprint TEXT;

				COMMENT ON COLUMN alerts.reevaluation_fingerprint IS
					'Hex SHA-256 of the prompt inputs behind the last LLM re-evaluation of this acknowledged anomaly alert that answered keep: the alert details, its acknowledgement, past acknowledgements of the metric, the other alerts on the server and the cluster context, but not the re-evaluation count. The alerter skips the LLM call while the hash is unchanged. NULL when there is no answer to reuse, including after a failed call or one made without the full context, so the alert goes to the LLM again when next due.';
			`)
			if err != nil {
				return fmt.Errorf("failed to add alerts.reevaluation_fingerprint: %w", err)
			}

			return nil
		},
	})

	// Migration #19: Allow system alerts that belong to no monitored
	// connection. See GitHub issue #582.
	//
	// The alerter raises a 'system' alert when an embedding or reasoning
	// provider keeps failing, because anomaly detection then degrades
	// silently. Such an alert concerns the alerter itself rather than a
	// monitored server, so connection_id becomes nullable, NULL exactly
	// when alert_type is 'system'. The foreign key and its ON DELETE
	// CASCADE are kept for every other alert.
	//
	// The original alert_type CHECK was declared inline and so carries a
	// generated name; the DO block drops every single-column CHECK on
	// alert_type whatever it is called, and a named one replaces it. The
	// partial unique index is the database-side guarantee that at most
	// one open system alert exists per tier and provider, whose key the
	// alerter stores in metric_name. Every statement is idempotent.
	sm.migrations = append(sm.migrations, Migration{
		Version:     19,
		Description: "Allow system alerts with no connection",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				DO $$
				DECLARE
					con RECORD;
				BEGIN
					FOR con IN
						SELECT c.conname
						FROM pg_constraint c
						JOIN pg_attribute a
						  ON a.attrelid = c.conrelid
						 AND a.attnum = ANY (c.conkey)
						WHERE c.conrelid = 'alerts'::regclass
						  AND c.contype = 'c'
						  AND a.attname = 'alert_type'
						  AND cardinality(c.conkey) = 1
					LOOP
						EXECUTE format('ALTER TABLE alerts DROP CONSTRAINT %I', con.conname);
					END LOOP;
				END
				$$;

				ALTER TABLE alerts
					ADD CONSTRAINT alerts_alert_type_check
					CHECK (alert_type IN ('threshold', 'anomaly', 'connection', 'system'));

				ALTER TABLE alerts ALTER COLUMN connection_id DROP NOT NULL;

				ALTER TABLE alerts DROP CONSTRAINT IF EXISTS alerts_system_connection_check;
				ALTER TABLE alerts
					ADD CONSTRAINT alerts_system_connection_check
					CHECK ((alert_type = 'system') = (connection_id IS NULL));

				CREATE UNIQUE INDEX IF NOT EXISTS idx_alerts_system_open
					ON alerts(metric_name)
					WHERE alert_type = 'system' AND status <> 'cleared';

				COMMENT ON TABLE alerts IS
					'Active and historical alerts from threshold, anomaly and connection detection, plus system alerts about the alerter itself';
				COMMENT ON COLUMN alerts.alert_type IS
					'threshold, anomaly or connection for alerts about a monitored server; system for alerts about the alerter itself, such as a failing LLM provider';
				COMMENT ON COLUMN alerts.connection_id IS
					'Monitored connection the alert concerns; NULL exactly when alert_type is system';
				COMMENT ON INDEX idx_alerts_system_open IS
					'At most one open (active or acknowledged) system alert per key, which the alerter stores in metric_name';
			`)
			if err != nil {
				return fmt.Errorf("failed to allow system alerts in alerts: %w", err)
			}

			return nil
		},
	})

	// Migration #20: Index anomaly_candidates for the alerter's batched
	// retention delete, and drop a duplicate anomaly_embeddings index.
	// See GitHub issue #615.
	//
	// The alerter now deletes aged candidates a batch at a time, oldest
	// first by processed_at; idx_anomaly_candidates_processed lets each
	// batch start from the oldest row instead of scanning the table.
	//
	// Each candidate deleted cascades into anomaly_embeddings, and each
	// embedding deleted fires the ON DELETE SET NULL action of
	// fk_anomaly_candidates_embedding, which looks up anomaly_candidates
	// by embedding_id. Likewise each alert the retention sweep deletes
	// looks up anomaly_candidates by alert_id. Neither column was
	// indexed, so every one of those lookups was a sequential scan of
	// anomaly_candidates. Both indexes are partial on IS NOT NULL: the
	// lookups compare with =, which implies it, and most candidates
	// never have an alert.
	//
	// idx_anomaly_embeddings_candidate duplicated the index behind
	// UNIQUE(candidate_id), anomaly_embeddings_candidate_id_key, and was
	// pure write and vacuum overhead on a table that can run to tens of
	// gigabytes. The table exists only where pgvector is installed,
	// hence IF EXISTS. The drop comes last because it takes an ACCESS
	// EXCLUSIVE lock on anomaly_embeddings that is held until the
	// migration commits, so running it first would block every reader
	// of that table whilst the indexes above build.
	//
	// Plain CREATE INDEX is used, as in migration #4, because CREATE
	// INDEX CONCURRENTLY cannot run inside the migration transaction; it
	// blocks writes to anomaly_candidates only whilst the indexes build.
	sm.migrations = append(sm.migrations, Migration{
		Version:     20,
		Description: "Index anomaly_candidates for batched retention and drop duplicate anomaly_embeddings index",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				CREATE INDEX IF NOT EXISTS idx_anomaly_candidates_processed
					ON anomaly_candidates (processed_at)
					WHERE processed_at IS NOT NULL;
				CREATE INDEX IF NOT EXISTS idx_anomaly_candidates_embedding
					ON anomaly_candidates (embedding_id)
					WHERE embedding_id IS NOT NULL;
				CREATE INDEX IF NOT EXISTS idx_anomaly_candidates_alert
					ON anomaly_candidates (alert_id)
					WHERE alert_id IS NOT NULL;

				COMMENT ON INDEX idx_anomaly_candidates_processed IS
					'Serves the alerter retention sweep, which deletes processed candidates in batches, oldest processed_at first';
				COMMENT ON INDEX idx_anomaly_candidates_embedding IS
					'Serves the ON DELETE SET NULL lookup of fk_anomaly_candidates_embedding when anomaly_embeddings rows are deleted';
				COMMENT ON INDEX idx_anomaly_candidates_alert IS
					'Serves the ON DELETE SET NULL lookup of the alert_id foreign key when alerts are deleted';

				DROP INDEX IF EXISTS public.idx_anomaly_embeddings_candidate;
			`)
			if err != nil {
				return fmt.Errorf("failed to index anomaly_candidates for retention: %w", err)
			}

			return nil
		},
	})

	// Migration #21 retunes four built-in alert rules that fired on
	// conditions nobody could act on. See GitHub issue #616.
	//
	// The alerter's metric queries gained gates in the same change:
	// cache_hit_ratio only reports intervals reading at least 100 blocks
	// per second, dead_tuple_percent only tables with at least 10000 dead
	// tuples, table_last_autovacuum_hours only tables past their trigger
	// for 30 minutes, and checkpoints_req_delta skips servers in recovery.
	// Two rules also get new defaults: cache_hit_ratio_low drops from a
	// warning below 80 percent to information below 50, and
	// dead_tuple_ratio rises from 20 percent, which is autovacuum's own
	// default trigger, to 50.
	//
	// Each default is rewritten only while it still holds the old shipped
	// value, column by column, so a threshold or severity an operator has
	// tuned through the API survives, and a tuned threshold does not stop
	// the severity from moving. alert_thresholds rows are per-scope
	// operator overrides and are left alone. Descriptions are not
	// editable through the API, so they are rewritten unconditionally to
	// state the new gates. Fresh installs get the same values from the
	// seed in migration #1, which makes this migration a no-op there.
	sm.migrations = append(sm.migrations, Migration{
		Version:     21,
		Description: "Retune cache hit, dead tuple, autovacuum and checkpoint alert rule defaults",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				UPDATE alert_rules
				SET default_threshold = 50
				WHERE name = 'cache_hit_ratio_low'
				  AND is_built_in
				  AND default_threshold = 80;

				UPDATE alert_rules
				SET default_severity = 'info'
				WHERE name = 'cache_hit_ratio_low'
				  AND is_built_in
				  AND default_severity = 'warning';

				UPDATE alert_rules
				SET default_threshold = 50
				WHERE name = 'dead_tuple_ratio'
				  AND is_built_in
				  AND default_threshold = 20;

				UPDATE alert_rules
				SET description = 'Buffer cache hit ratio below threshold in a database reading at least 100 blocks per second from outside shared buffers'
				WHERE name = 'cache_hit_ratio_low'
				  AND is_built_in;

				UPDATE alert_rules
				SET description = 'Dead tuple ratio too high on a table with at least 10000 dead tuples'
				WHERE name = 'dead_tuple_ratio'
				  AND is_built_in;

				UPDATE alert_rules
				SET description = 'Table has had dead tuples over its autovacuum threshold in every sample for at least 30 minutes but has not been vacuumed; indicates autovacuum may be blocked or unable to keep up'
				WHERE name = 'autovacuum_not_running'
				  AND is_built_in;

				UPDATE alert_rules
				SET description = 'Requested checkpoints in the last hour exceed the threshold on a server that is not in recovery; frequent requested checkpoints usually mean max_wal_size is too small'
				WHERE name = 'checkpoint_warning'
				  AND is_built_in;

				COMMENT ON COLUMN alert_rules.default_threshold IS
					'Threshold the rule fires against wherever no alert_thresholds row overrides it; built-in defaults are only changed by migrations while they still hold the previous shipped value';
				COMMENT ON COLUMN alert_rules.default_severity IS
					'Severity (info, warning or critical) of alerts the rule raises wherever no alert_thresholds row overrides it';
			`)
			if err != nil {
				return fmt.Errorf("failed to retune built-in alert rule defaults: %w", err)
			}

			return nil
		},
	})

	// Migration #22 records which kind of model produced each Tier 3
	// verdict. The alerter can now classify candidates with a decision
	// model, falling back to the reasoning model when the decision model
	// fails, so tier3_result alone no longer says where a verdict came
	// from. See GitHub issue #626.
	//
	// Both columns are nullable and added without a default, which is a
	// metadata-only change; rows classified before the upgrade, and
	// rows Tier 3 has not reached, keep NULL. The tier3_source CHECK is
	// added NOT VALID and validated by migration 23.
	sm.migrations = append(sm.migrations, Migration{
		Version:     22,
		Description: "Record the source and model of Tier 3 anomaly classifications",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				ALTER TABLE anomaly_candidates
					ADD COLUMN IF NOT EXISTS tier3_source TEXT,
					ADD COLUMN IF NOT EXISTS tier3_model TEXT;

				COMMENT ON COLUMN anomaly_candidates.tier3_source IS
					'Kind of model whose outcome set tier3_pass: decision for a decision model, reasoning for the reasoning model; when classification failed and the candidate was raised by default, the last kind tried. NULL if Tier 3 has not classified the candidate';
				COMMENT ON COLUMN anomaly_candidates.tier3_model IS
					'Provider and model, as provider/model, that tier3_source names';
			`)
			if err != nil {
				return fmt.Errorf("failed to add Tier 3 source columns to anomaly_candidates: %w", err)
			}

			// A CHECK added in the same statement as its column makes
			// PostgreSQL scan the whole table under the ACCESS EXCLUSIVE
			// lock that ADD COLUMN takes, and that lock is held until
			// the migration commits. Adding it NOT VALID skips the scan
			// whilst still checking every new row; migration 23
			// validates it in its own transaction, which needs only a
			// SHARE UPDATE EXCLUSIVE lock and so does not block writers.
			return addConstraintIfMissing(ctx, tx,
				"anomaly_candidates",
				"anomaly_candidates_tier3_source_check",
				"CHECK (tier3_source IN ('decision', 'reasoning')) NOT VALID")
		},
	})

	// Migration 23: Validate the tier3_source CHECK that migration 22
	// added NOT VALID. It runs in a transaction of its own so that the
	// scan holds only a SHARE UPDATE EXCLUSIVE lock, under which the
	// alerter can keep writing Tier 3 verdicts. Validating a constraint
	// that is already valid does nothing, so a re-run is harmless.
	sm.migrations = append(sm.migrations, Migration{
		Version:     23,
		Description: "Validate the Tier 3 source check on anomaly_candidates",
		Up: func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `
				ALTER TABLE anomaly_candidates
					VALIDATE CONSTRAINT anomaly_candidates_tier3_source_check;
			`)
			if err != nil {
				return fmt.Errorf("failed to validate the Tier 3 source check on anomaly_candidates: %w", err)
			}
			return nil
		},
	})

	// Migration 24: Mask the secrets that metrics.pg_hba_file_rules
	// stored before the pg_hba_file_rules probe masked them itself
	// (issue #680). The SQL matches maskHBAOptions and maskHBAError in
	// collector/src/probes/pg_hba_file_rules_probe.go, so the masked
	// history equals what the probe now collects and the next
	// collection writes no new snapshot; the two must change together.
	// Each UPDATE touches only the rows whose value it changes, and
	// masking a masked value changes nothing, so a re-run is harmless.
	sm.migrations = append(sm.migrations, Migration{
		Version:     24,
		Description: "Mask secrets stored in pg_hba_file_rules options and errors",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()
			// Under ColdFront there is nothing to rewrite: an existing
			// datastore cannot be switched to ColdFront, so its metrics
			// tables were created empty during this same startup by a
			// collector whose probes already mask these values.
			if sm.useColdFrontForMetrics {
				return nil
			}
			// The values of ldapbindpasswd and radiussecrets, the
			// options PostgreSQL reports with a credential as the
			// value, keeping the element order.
			if _, err := tx.Exec(ctx, `
				UPDATE metrics.pg_hba_file_rules
				SET options = ARRAY(
				    SELECT regexp_replace(o,
				        '^(ldapbindpasswd|radiussecrets)=.*$', '\1=********')
				    FROM unnest(options) WITH ORDINALITY AS u(o, n)
				    ORDER BY n)
				WHERE EXISTS (
				    SELECT 1 FROM unnest(options) AS o
				    WHERE o ~ '^(ldapbindpasswd|radiussecrets)='
				      AND o NOT IN ('ldapbindpasswd=********',
				                    'radiussecrets=********'))
			`); err != nil {
				return fmt.Errorf("failed to mask secret options in pg_hba_file_rules: %w", err)
			}
			// Each line of an error is cut at its first double quote
			// or colon and the rest replaced, as "********" after a
			// quote or ": ********" after a colon. The 'n' flag makes
			// ^ match at the start of every line.
			if _, err := tx.Exec(ctx, `
				UPDATE metrics.pg_hba_file_rules
				SET error = regexp_replace(
				        regexp_replace(error,
				            '^([^":\n]*)"[^\n]*', '\1"********"', 'gn'),
				        '^([^":\n]*):[^\n]*', '\1: ********', 'gn')
				WHERE error ~ '[":]'
				  AND error <> regexp_replace(
				        regexp_replace(error,
				            '^([^":\n]*)"[^\n]*', '\1"********"', 'gn'),
				        '^([^":\n]*):[^\n]*', '\1: ********', 'gn')
			`); err != nil {
				return fmt.Errorf("failed to mask error text in pg_hba_file_rules: %w", err)
			}
			return nil
		},
	})

	// Migration #25 removes credentials from pg_settings snapshots that
	// were stored before the probe started redacting them. See GitHub
	// issue #643.
	//
	// PostgreSQL shows primary_conninfo, password included, to members of
	// pg_read_all_settings, so a standby's replication password was
	// copied into metrics.pg_settings and returned by the server. The
	// probe now redacts it before storing, using pgsettings.RedactValue,
	// and this migration applies the same function to the rows already
	// stored. The conninfo parsing lives in Go, so the rewrite is done
	// here rather than in SQL: each distinct value of a credential-bearing
	// setting is redacted once and every row holding it is updated.
	sm.migrations = append(sm.migrations, Migration{
		Version:     25,
		Description: "Redact credentials in stored pg_settings values",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			// Under ColdFront the table is empty, as for migration 24,
			// so only the comments apply.
			if !sm.useColdFrontForMetrics {
				if err := redactStoredPgSettings(ctx, tx); err != nil {
					return fmt.Errorf("failed to redact stored pg_settings values: %w", err)
				}
			}

			_, err := tx.Exec(ctx, `
				COMMENT ON COLUMN metrics.pg_settings.setting IS
					'Current value of the setting; credentials (the password in primary_conninfo, the whole of ssl_passphrase_command and of extension settings named like a secret) are redacted to ********';
				COMMENT ON COLUMN metrics.pg_settings.reset_val IS
					'Value the setting would reset to, redacted as for setting';
				COMMENT ON COLUMN metrics.pg_settings.boot_val IS
					'Value the setting takes at server start when not otherwise set, redacted as for setting';
			`)
			if err != nil {
				return fmt.Errorf("failed to comment pg_settings value columns: %w", err)
			}

			return nil
		},
	})

	// Migration #26 removes passwords from statement text that was stored
	// before the probes started redacting it. See GitHub issue #643.
	//
	// PostgreSQL keeps utility statements such as ALTER ROLE ... PASSWORD
	// and CREATE SUBSCRIPTION ... CONNECTION verbatim in pg_stat_activity
	// and pg_stat_statements, so the probes copied the secrets into the
	// datastore. The probes now redact the text with sqlredact.RedactQuery
	// before storing it, and this migration applies the same function to
	// the rows already stored. The tables can be large, so only rows that
	// match a cheap ILIKE pre-filter are read and rewritten; the tables
	// are still scanned once per column.
	sm.migrations = append(sm.migrations, Migration{
		Version:     26,
		Description: "Redact passwords in stored statement text",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			// Under ColdFront the tables are empty, as for migration
			// 24, so only the comments apply.
			if !sm.useColdFrontForMetrics {
				if err := redactStoredStatementText(ctx, tx); err != nil {
					return fmt.Errorf("failed to redact stored statement text: %w", err)
				}
			}

			_, err := tx.Exec(ctx, `
				COMMENT ON COLUMN metrics.pg_stat_activity.query IS
					'Text of the backend''s most recent query; passwords and other secrets in string constants are redacted to ********';
				COMMENT ON COLUMN metrics.pg_stat_statements.query IS
					'Representative statement text; passwords and other secrets in string constants are redacted to ********';
				COMMENT ON COLUMN metrics.spock_exception_log.ddl_statement IS
					'DDL statement that failed to apply, with passwords and other secrets in string constants redacted to ********';
				COMMENT ON COLUMN metrics.spock_exception_log.error_message IS
					'Error reported when the change failed to apply, with secrets in any quoted statement text redacted to ********';
			`)
			if err != nil {
				return fmt.Errorf("failed to comment statement text columns: %w", err)
			}

			return nil
		},
	})

	// Migration 27: mask passwords in stored connection alert descriptions
	//
	// A connection alert's description is the monitored connection's
	// error, and a libpq error can quote the connection string, password
	// included. The alerter masks new descriptions with pkg/redact and
	// rewrites open alerts on each pass, but cleared alerts keep the text
	// they were raised with, so this rewrites every connection alert once
	// with the same rules. Only rows whose text changes are updated. See
	// GitHub issue #679.
	sm.migrations = append(sm.migrations, Migration{
		Version:     27,
		Description: "Mask passwords in connection alert descriptions",
		Up: func(tx pgx.Tx) error {
			return maskConnectionAlertDescriptions(context.Background(), tx)
		},
	})

	// Migration #28 describes the redaction of the shell-command settings
	// on metrics.pg_settings.setting. See GitHub issue #676.
	//
	// pgsettings.RedactValue now keeps the program name of
	// archive_command, archive_cleanup_command, restore_command and
	// recovery_end_command, and the names of the environment variables
	// assigned before it, rather than replacing the whole value. No
	// stored row needs rewriting: migration 25 applies RedactValue from
	// the collector that runs it, so a database it reaches in this
	// version is redacted the new way, and one it reached in an earlier
	// version holds these values replaced in full, which cannot be
	// restored and which RedactValue leaves as they are. Only the column
	// comment changes.
	sm.migrations = append(sm.migrations, Migration{
		Version:     28,
		Description: "Describe the shell-command redaction of pg_settings values",
		Up: func(tx pgx.Tx) error {
			ctx := context.Background()

			_, err := tx.Exec(ctx, `
				COMMENT ON COLUMN metrics.pg_settings.setting IS
					'Current value of the setting; credentials are redacted to ********: the password in primary_conninfo, everything but the program name and the names of leading environment variables in archive_command, archive_cleanup_command, restore_command and recovery_end_command, and the whole of ssl_passphrase_command and of extension settings named like a secret';
			`)
			if err != nil {
				return fmt.Errorf("failed to comment pg_settings value columns: %w", err)
			}

			return nil
		},
	})

	// Migration #29: mark deleted connections rather than deleting them
	// in the request (issue #669). Deleting a connection row cascades
	// through every metrics.* table, which takes longer than any HTTP
	// request can wait once a connection has collected for a while. The
	// DELETE endpoint now sets deleted_at and stops monitoring; the
	// server purges the connection's metrics in bounded batches in the
	// background and then removes the row. Every reader of connections
	// skips rows with deleted_at set. ADD COLUMN without a default is a
	// catalog-only change, so the brief ACCESS EXCLUSIVE lock it takes
	// does not rewrite the table.
	sm.migrations = append(sm.migrations, Migration{
		Version:     29,
		Description: "Add connections.deleted_at for background connection deletion",
		Up: func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `
				ALTER TABLE connections
					ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ;

				COMMENT ON COLUMN connections.deleted_at IS
					'When the connection was deleted; NULL for a live connection. A deleted connection is hidden from every reader and is no longer monitored, whilst the server purges its metrics in the background and then removes the row';

				CREATE INDEX IF NOT EXISTS idx_connections_deleted_at
					ON connections (deleted_at)
					WHERE deleted_at IS NOT NULL;

				COMMENT ON INDEX idx_connections_deleted_at IS
					'Partial index for finding deleted connections still awaiting the background purge';
			`)
			if err != nil {
				return fmt.Errorf("failed to add connections.deleted_at: %w", err)
			}
			return nil
		},
	})

	// Migration #30: a server-scope blackout or blackout schedule must
	// name its connection (issue #732). The scope check let a server row
	// carry any IDs, and the alerter matches a server row on
	// connection_id alone, treating a NULL connection_id as every
	// connection, which is an estate blackout under another name; the
	// server now has to tell estate rows apart to refuse them to callers
	// who cannot see every connection. Existing server rows are first
	// rewritten to what the alerter already does with them: group_id and
	// cluster_id, which it ignores on a server row, are cleared, and a
	// row with no connection_id becomes estate. A row with no
	// connection_id that names a database matched only that database on
	// every connection, and the alerter ignores database_name on an
	// estate row, so such a row is first made to suppress nothing, as
	// the comment inside the migration describes. The server has refused
	// a server row without a connection since scopes were introduced, so
	// only a row written by hand can be affected.
	sm.migrations = append(sm.migrations, Migration{
		Version:     30,
		Description: "Require a connection on server-scope blackouts and schedules",
		Up: func(tx pgx.Tx) error {
			// A server row with no connection but a database_name matches
			// that database on every connection. Estate ignores
			// database_name, so before such a row becomes estate it must
			// stop suppressing anything: a future blackout is deleted, an
			// active one ends now, one already over is kept as history,
			// and a schedule is disabled for an administrator to review.
			_, err := tx.Exec(context.Background(), `
				DELETE FROM blackouts
				WHERE scope = 'server' AND connection_id IS NULL
				  AND database_name IS NOT NULL AND start_time >= NOW();
				UPDATE blackouts
				SET end_time = NOW()
				WHERE scope = 'server' AND connection_id IS NULL
				  AND database_name IS NOT NULL AND end_time > NOW();

				UPDATE blackouts
				SET scope = CASE WHEN connection_id IS NULL THEN 'estate' ELSE 'server' END,
				    group_id = NULL,
				    cluster_id = NULL
				WHERE scope = 'server'
				  AND (connection_id IS NULL OR group_id IS NOT NULL OR cluster_id IS NOT NULL);

				ALTER TABLE blackouts
					DROP CONSTRAINT IF EXISTS blackouts_scope_ids_check;
				ALTER TABLE blackouts
					ADD CONSTRAINT blackouts_scope_ids_check CHECK (
						(scope = 'estate' AND connection_id IS NULL AND group_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'group' AND group_id IS NOT NULL AND connection_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'cluster' AND cluster_id IS NOT NULL AND connection_id IS NULL AND group_id IS NULL)
						OR (scope = 'server' AND connection_id IS NOT NULL AND group_id IS NULL AND cluster_id IS NULL)
					);

				COMMENT ON CONSTRAINT blackouts_scope_ids_check ON blackouts IS
					'Each scope names exactly the ID it targets: none for estate, group_id for group, cluster_id for cluster and connection_id for server';
				COMMENT ON COLUMN blackouts.connection_id IS
					'Connection targeted when scope is server; NULL for every other scope';

				UPDATE blackout_schedules
				SET enabled = FALSE, updated_at = NOW()
				WHERE scope = 'server' AND connection_id IS NULL
				  AND database_name IS NOT NULL;

				UPDATE blackout_schedules
				SET scope = CASE WHEN connection_id IS NULL THEN 'estate' ELSE 'server' END,
				    group_id = NULL,
				    cluster_id = NULL
				WHERE scope = 'server'
				  AND (connection_id IS NULL OR group_id IS NOT NULL OR cluster_id IS NOT NULL);

				ALTER TABLE blackout_schedules
					DROP CONSTRAINT IF EXISTS blackout_schedules_scope_ids_check;
				ALTER TABLE blackout_schedules
					ADD CONSTRAINT blackout_schedules_scope_ids_check CHECK (
						(scope = 'estate' AND connection_id IS NULL AND group_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'group' AND group_id IS NOT NULL AND connection_id IS NULL AND cluster_id IS NULL)
						OR (scope = 'cluster' AND cluster_id IS NOT NULL AND connection_id IS NULL AND group_id IS NULL)
						OR (scope = 'server' AND connection_id IS NOT NULL AND group_id IS NULL AND cluster_id IS NULL)
					);

				COMMENT ON CONSTRAINT blackout_schedules_scope_ids_check ON blackout_schedules IS
					'Each scope names exactly the ID it targets: none for estate, group_id for group, cluster_id for cluster and connection_id for server';
				COMMENT ON COLUMN blackout_schedules.connection_id IS
					'Connection targeted when scope is server; NULL for every other scope';
			`)
			if err != nil {
				return fmt.Errorf("failed to require a connection on server-scope blackouts: %w", err)
			}
			return nil
		},
	})

	// Migration #31: the alerter publishes its effective Tier 1 anomaly
	// scoring settings (issue #348), so that the server can score the
	// anomaly comparison view the same way the alerter scores samples.
	// NULL means the alerter has not published yet and the server uses
	// the defaults. ADD COLUMN without a default is a catalog-only change.
	sm.migrations = append(sm.migrations, Migration{
		Version:     31,
		Description: "Add alerter_settings.tier1_scoring for the published Tier 1 scoring settings",
		Up: func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `
				ALTER TABLE alerter_settings
					ADD COLUMN IF NOT EXISTS tier1_scoring JSONB;

				COMMENT ON COLUMN alerter_settings.tier1_scoring IS
					'Effective Tier 1 anomaly scoring settings published by the alerter (warmup, variance floor, z cap, default sensitivity, per-metric floors); read by the server';
			`)
			if err != nil {
				return fmt.Errorf("failed to add alerter_settings.tier1_scoring: %w", err)
			}
			return nil
		},
	})

	// Migration #32: the collector now copies the parent settings onto
	// every server-level probe_configs row whose user_modified flag is
	// FALSE on each reload (issue #810). Before this release the
	// PUT /api/v1/probe-configs/{id} endpoint edited a server row
	// without setting that flag, so an override made that way would be
	// lost on upgrade. The endpoint always set updated_at, whereas the
	// collector creates the row with updated_at equal to created_at, so
	// a server row updated after it was created is treated as an
	// explicit override and keeps its settings.
	sm.migrations = append(sm.migrations, Migration{
		Version:     32,
		Description: "Mark server probe configs edited through the API as user overrides",
		Up: func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `
				UPDATE probe_configs
				SET user_modified = TRUE
				WHERE scope = 'server'
				  AND NOT user_modified
				  AND updated_at > created_at;

				COMMENT ON COLUMN probe_configs.user_modified IS
					'Whether this config is an explicit override set by a user; the collector keeps a server row that is not in step with its cluster, group or global parent';
			`)
			if err != nil {
				return fmt.Errorf("failed to mark edited server probe configs as overrides: %w", err)
			}
			return nil
		},
	})

	// Migration #33: seed the TLS post-quantum built-in alert rules. See
	// GitHub issue #950.
	//
	// Hybrid post-quantum key exchange protects TLS sessions recorded
	// today from decryption by a future quantum computer. PostgreSQL 18
	// offers it through ssl_groups (with OpenSSL 3.5 or later) and only
	// over TLS 1.3, and PostgreSQL 17 and earlier cannot offer it at all,
	// so three rules report the three ways a server can lack it. Each
	// reads a flag the alerter derives from the newest pg_settings
	// snapshot, which is 1 whilst the condition holds and 0 once it is
	// fixed or when ssl is off, so the seeded "== 1" clears on its own.
	// metric_unit is NULL because each value is a flag, matching the
	// other boolean rules; severity is info because none of the three
	// affects the server's operation today. The needs-upgrade rule is
	// seeded disabled: only a major-version upgrade clears it, so enabled
	// it would raise a standing alert on every PostgreSQL 17 or earlier
	// server with ssl on, and operators opt in where they want one.
	//
	// ON CONFLICT (name) DO NOTHING preserves an operator's edits on an
	// installation that already carries a rule of one of these names, in
	// the same way as the seed in migration #16. The migration creates no
	// objects, so it has nothing to describe with COMMENT ON.
	sm.migrations = append(sm.migrations, Migration{
		Version:     33,
		Description: "Seed the TLS post-quantum built-in alert rules",
		Up: func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `
				INSERT INTO alert_rules (name, description, category, metric_name, metric_unit, default_operator, default_threshold, default_severity, default_enabled, required_extension, is_built_in)
				VALUES
					('tls_hybrid_key_exchange_missing', 'PostgreSQL 18 server''s ssl_groups names no hybrid post-quantum group; add X25519MLKEM768 without a ? prefix (needs OpenSSL 3.5 or later)', 'connections', 'pg_settings.tls_hybrid_kex_missing', NULL, '==', 1, 'info', TRUE, NULL, TRUE),
					('tls_min_protocol_below_1_3', 'ssl_min_protocol_version is below TLSv1.3; hybrid post-quantum key exchange needs TLS 1.3', 'connections', 'pg_settings.tls_min_protocol_below_13', NULL, '==', 1, 'info', TRUE, NULL, TRUE),
					('tls_hybrid_key_exchange_needs_upgrade', 'PostgreSQL 17 and earlier cannot use hybrid post-quantum key exchange; upgrade to PostgreSQL 18', 'connections', 'pg_settings.tls_hybrid_kex_needs_upgrade', NULL, '==', 1, 'info', FALSE, NULL, TRUE)
				ON CONFLICT (name) DO NOTHING;
			`)
			if err != nil {
				return fmt.Errorf("failed to seed the TLS post-quantum alert rules: %w", err)
			}
			return nil
		},
	})

	// Migration #34: Seed the built-in alert rules for observed session
	// encryption (GitHub issue #985). Migration #33 reports what a
	// server's configuration allows; these report what its sessions
	// actually negotiated, from the pg_stat_connection_security probe:
	//
	//   - tls_sessions_below_1_3 counts sessions, replication included,
	//     on TLS 1.2 or older. Those certainly use classical key
	//     exchange, since hybrid post-quantum groups exist only in TLS
	//     1.3. PostgreSQL does not report the key-exchange group a
	//     session negotiated, so a TLS 1.3 session cannot be confirmed
	//     as hybrid and is not counted either way.
	//   - unencrypted_network_sessions counts client and replication
	//     sessions from a non-loopback TCP address that use neither SSL
	//     nor GSSAPI encryption.
	//
	// The alerter reports a count for every monitored server with a
	// fresh security snapshot, 0 when clean, so "> 0" raises one alert
	// per server and clears when the sessions go. metric_unit matches
	// pg_stat_activity.count; severity is info, as for the configuration
	// rules. ON CONFLICT (name) DO NOTHING preserves an operator's edits,
	// as in migration #33, and the migration creates no objects, so it
	// has nothing to describe with COMMENT ON.
	sm.migrations = append(sm.migrations, Migration{
		Version:     34,
		Description: "Seed the observed session encryption built-in alert rules",
		Up: func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `
				INSERT INTO alert_rules (name, description, category, metric_name, metric_unit, default_operator, default_threshold, default_severity, default_enabled, required_extension, is_built_in)
				VALUES
					('tls_sessions_below_1_3', 'Sessions, replication included, are using TLS 1.2 or older, so they cannot use hybrid post-quantum key exchange; PostgreSQL does not report the key-exchange group, so a TLS 1.3 session cannot be confirmed as hybrid either', 'connections', 'pg_stat_connection_security.tls_below_13_count', 'sessions', '>', 0, 'info', TRUE, NULL, TRUE),
					('unencrypted_network_sessions', 'Client or replication sessions from a non-loopback network address are using neither SSL nor GSSAPI encryption', 'connections', 'pg_stat_connection_security.unencrypted_network_count', 'sessions', '>', 0, 'info', TRUE, NULL, TRUE)
				ON CONFLICT (name) DO NOTHING;
			`)
			if err != nil {
				return fmt.Errorf("failed to seed the observed session encryption alert rules: %w", err)
			}
			return nil
		},
	})

	// Migration #35: the scheduler now stores StoredConnectionError, a
	// fixed message, in connections.connection_error instead of pgx's
	// error text, which named the dialed address and told a refused
	// connection from a timeout, a TLS failure or the target's own error.
	// Replace any text an earlier collector stored, which the server
	// would otherwise go on returning until the connection next fails or
	// recovers. updated_at is left alone, because the collector rebuilds
	// a connection's pool when that changes.
	//
	// The alerter copies connection_error into the description of each
	// connection alert, and those alerts outlive the error: the server
	// goes on returning a cleared or acknowledged alert's description
	// through the alerts API, the timeline and query_datastore. Every
	// connection alert, whatever its status, gets the same fixed text,
	// and its cached AI analysis, which the client generated from a
	// prompt that quoted the description, is discarded so the client
	// generates a new one from the fixed text.
	sm.migrations = append(sm.migrations, Migration{
		Version:     35,
		Description: "Replace stored connection error text, in connections and connection alerts, with a generic message",
		Up: func(tx pgx.Tx) error {
			if _, err := tx.Exec(context.Background(), `
				COMMENT ON COLUMN connections.connection_error IS
					'Set to a fixed message while the collector cannot connect, NULL when the connection is healthy; the cause is in the collector log'`); err != nil {
				return fmt.Errorf("failed to comment on connections.connection_error: %w", err)
			}
			if _, err := tx.Exec(context.Background(), `
				UPDATE connections
				SET connection_error = $1
				WHERE connection_error IS NOT NULL
				  AND connection_error <> $1`, StoredConnectionError); err != nil {
				return fmt.Errorf("failed to replace stored connection errors: %w", err)
			}
			if _, err := tx.Exec(context.Background(), `
				UPDATE alerts
				SET description = $1,
				    ai_analysis = NULL,
				    ai_analysis_metric_value = NULL
				WHERE alert_type = 'connection'
				  AND (description <> $1 OR ai_analysis IS NOT NULL)`, StoredConnectionError); err != nil {
				return fmt.Errorf("failed to replace connection alert descriptions: %w", err)
			}
			return nil
		},
	})

	// Migration #36: PostgreSQL 19 counts sequence sync errors
	// separately from table sync errors. See GitHub issue #1006.
	// sync_error_count goes on holding the table count on every version.
	//
	// As with migrations 7, 10, 12 and 13, the column lands on the
	// partitioned parent, ADD COLUMN reaches every existing and future
	// partition, and the change is catalog-only.
	sm.migrations = append(sm.migrations, Migration{
		Version:     36,
		Description: "Add sync_seq_error_count column to pg_stat_subscription metrics",
		Up: func(tx pgx.Tx) error {
			err := sm.execMetricsAlter(context.Background(), tx, `
				ALTER TABLE metrics.pg_stat_subscription
					ADD COLUMN IF NOT EXISTS sync_seq_error_count BIGINT;

				COMMENT ON COLUMN metrics.pg_stat_subscription.sync_seq_error_count IS
					'Number of sequence sync errors; NULL before PostgreSQL 19, which introduced the counter. Table sync errors are in sync_error_count.';
			`)
			if err != nil {
				return fmt.Errorf("failed to add sync_seq_error_count column to pg_stat_subscription metrics: %w", err)
			}
			return nil
		},
	})
}

// statementTextUpdates holds, for each column that stores statement text,
// the statement that reads the distinct values that might hold a secret
// and the one that rewrites them. $1 is the list of ILIKE patterns from
// sqlredact.CandidatePatterns; $2 and $3 are parallel arrays of old and
// new values. The table and column names are fixed here and never come
// from input.
var statementTextUpdates = []struct{ column, selectSQL, updateSQL string }{
	{
		"metrics.pg_stat_activity.query",
		`SELECT DISTINCT query FROM metrics.pg_stat_activity
		 WHERE query ILIKE ANY($1)`,
		`UPDATE metrics.pg_stat_activity t SET query = r.new
		 FROM unnest($2::text[], $3::text[]) AS r(old, new)
		 WHERE t.query = r.old AND t.query ILIKE ANY($1)`,
	},
	{
		"metrics.pg_stat_statements.query",
		`SELECT DISTINCT query FROM metrics.pg_stat_statements
		 WHERE query ILIKE ANY($1)`,
		`UPDATE metrics.pg_stat_statements t SET query = r.new
		 FROM unnest($2::text[], $3::text[]) AS r(old, new)
		 WHERE t.query = r.old AND t.query ILIKE ANY($1)`,
	},
	{
		"metrics.spock_exception_log.ddl_statement",
		`SELECT DISTINCT ddl_statement FROM metrics.spock_exception_log
		 WHERE ddl_statement ILIKE ANY($1)`,
		`UPDATE metrics.spock_exception_log t SET ddl_statement = r.new
		 FROM unnest($2::text[], $3::text[]) AS r(old, new)
		 WHERE t.ddl_statement = r.old AND t.ddl_statement ILIKE ANY($1)`,
	},
	{
		"metrics.spock_exception_log.error_message",
		`SELECT DISTINCT error_message FROM metrics.spock_exception_log
		 WHERE error_message ILIKE ANY($1)`,
		`UPDATE metrics.spock_exception_log t SET error_message = r.new
		 FROM unnest($2::text[], $3::text[]) AS r(old, new)
		 WHERE t.error_message = r.old AND t.error_message ILIKE ANY($1)`,
	},
}

// redactStoredStatementText rewrites every stored statement text that
// holds a secret to its redacted form. Text that cannot hold one, by the
// ILIKE pre-filter, is never read; redaction is idempotent, so text that
// is already redacted is left alone.
func redactStoredStatementText(ctx context.Context, tx pgx.Tx) error {
	patterns := sqlredact.CandidatePatterns()
	for _, stmt := range statementTextUpdates {
		values, err := queryStrings(ctx, tx, stmt.selectSQL, patterns)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", stmt.column, err)
		}
		var olds, news []string
		for _, value := range values {
			if redacted := sqlredact.RedactQuery(value); redacted != value {
				olds = append(olds, value)
				news = append(news, redacted)
			}
		}
		if len(olds) == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, stmt.updateSQL, patterns, olds, news); err != nil {
			return fmt.Errorf("failed to redact %s: %w", stmt.column, err)
		}
	}
	return nil
}

// pgSettingsValueUpdates holds, for each pg_settings column that stores a
// value of the setting, the statements that read its distinct values for
// one setting and rewrite one of them. The column names are fixed here
// and never come from input.
var pgSettingsValueUpdates = []struct{ selectSQL, updateSQL string }{
	{
		`SELECT DISTINCT setting FROM metrics.pg_settings
		 WHERE name = $1 AND setting IS NOT NULL`,
		`UPDATE metrics.pg_settings SET setting = $3
		 WHERE name = $1 AND setting = $2`,
	},
	{
		`SELECT DISTINCT reset_val FROM metrics.pg_settings
		 WHERE name = $1 AND reset_val IS NOT NULL`,
		`UPDATE metrics.pg_settings SET reset_val = $3
		 WHERE name = $1 AND reset_val = $2`,
	},
	{
		`SELECT DISTINCT boot_val FROM metrics.pg_settings
		 WHERE name = $1 AND boot_val IS NOT NULL`,
		`UPDATE metrics.pg_settings SET boot_val = $3
		 WHERE name = $1 AND boot_val = $2`,
	},
}

// redactStoredPgSettings rewrites every stored value of a credential-
// bearing setting to its redacted form. Redaction is idempotent, so
// values that are already redacted are left alone.
func redactStoredPgSettings(ctx context.Context, tx pgx.Tx) error {
	names, err := queryStrings(ctx, tx,
		`SELECT DISTINCT name FROM metrics.pg_settings`)
	if err != nil {
		return fmt.Errorf("failed to list stored settings: %w", err)
	}

	for _, name := range names {
		if !pgsettings.IsCredentialSetting(name) {
			continue
		}
		for _, stmt := range pgSettingsValueUpdates {
			values, err := queryStrings(ctx, tx, stmt.selectSQL, name)
			if err != nil {
				return fmt.Errorf("failed to read values of %s: %w", name, err)
			}
			for _, value := range values {
				redacted := pgsettings.RedactValue(name, value)
				if redacted == value {
					continue
				}
				if _, err := tx.Exec(ctx, stmt.updateSQL, name, value, redacted); err != nil {
					return fmt.Errorf("failed to redact a value of %s: %w", name, err)
				}
			}
		}
	}
	return nil
}

// queryStrings runs a query returning one text column and collects it.
func queryStrings(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// maskConnectionAlertDescriptions rewrites the description of every
// connection alert that holds text the server's rules mask with the
// masked text. It masks with redact.MaskStoredText, which does not cut
// a long description short, and leaves the text as the alerter's later
// passes leave it, so they find nothing further to rewrite; a
// description longer than redact.MaxRewriteLength bytes is replaced
// whole, so no one description can hold up the migration.
func maskConnectionAlertDescriptions(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `
		SELECT id, description FROM alerts
		WHERE alert_type = 'connection'
		ORDER BY id
	`)
	if err != nil {
		return fmt.Errorf("failed to read connection alerts: %w", err)
	}
	type change struct {
		id          int64
		description string
	}
	var changes []change
	for rows.Next() {
		var c change
		if err := rows.Scan(&c.id, &c.description); err != nil {
			rows.Close()
			return fmt.Errorf("failed to read connection alerts: %w", err)
		}
		if m, _ := redact.MaskStoredText(c.description); m != c.description {
			changes = append(changes, change{c.id, m})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed to read connection alerts: %w", err)
	}

	for _, c := range changes {
		if _, err := tx.Exec(ctx,
			`UPDATE alerts SET description = $2 WHERE id = $1`,
			c.id, c.description); err != nil {
			return fmt.Errorf("failed to mask connection alert %d: %w", c.id, err)
		}
	}
	return nil
}

// Migrate applies all pending migrations
func (sm *SchemaManager) Migrate(conn *pgxpool.Conn) error {
	return sm.migrate(conn, nil)
}

// migrate applies all pending migrations. When wrap is not nil each
// migration runs against wrap(tx) instead of tx; the ColdFront database
// tests use it to emulate the ALTER TABLE handling ColdFront gives its
// views, which a stand-in view cannot provide. Production passes nil.
func (sm *SchemaManager) migrate(conn *pgxpool.Conn, wrap func(pgx.Tx) pgx.Tx) error {
	ctx := context.Background()
	logger.Info("Starting schema migration...")

	// Sort migrations by version
	sort.Slice(sm.migrations, func(i, j int) bool {
		return sm.migrations[i].Version < sm.migrations[j].Version
	})

	// Get current schema version
	currentVersion, err := sm.getCurrentVersion(conn)
	if err != nil {
		return fmt.Errorf("failed to get current version: %w", err)
	}

	logger.Infof("Current schema version: %d", currentVersion)

	// Apply each pending migration
	appliedCount := 0
	for _, migration := range sm.migrations {
		if migration.Version <= currentVersion {
			continue
		}

		logger.Infof("Applying migration %d: %s", migration.Version, migration.Description)

		// Start a transaction for the migration
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("failed to begin transaction for migration %d: %w",
				migration.Version, err)
		}

		// Apply the migration
		upTx := tx
		if wrap != nil {
			upTx = wrap(tx)
		}
		if err := migration.Up(upTx); err != nil {
			if rbErr := rollback.Tx(ctx, tx); rbErr != nil {
				logger.Errorf("Failed to rollback transaction: %v", rbErr)
			}
			return fmt.Errorf("failed to apply migration %d: %w", migration.Version, err)
		}

		// Record the migration in schema_version
		_, err = tx.Exec(ctx, `
            INSERT INTO schema_version (version, description)
            VALUES ($1, $2)
            ON CONFLICT (version) DO NOTHING
        `, migration.Version, migration.Description)
		if err != nil {
			if rbErr := rollback.Tx(ctx, tx); rbErr != nil {
				logger.Errorf("Failed to rollback transaction: %v", rbErr)
			}
			return fmt.Errorf("failed to record migration %d: %w", migration.Version, err)
		}

		// Commit the transaction
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("failed to commit migration %d: %w", migration.Version, err)
		}

		logger.Infof("Successfully applied migration %d", migration.Version)
		appliedCount++
	}

	if appliedCount == 0 {
		logger.Startup("Schema is up to date")
	} else {
		logger.Infof("Applied %d migration(s)", appliedCount)
	}

	return nil
}

// getCurrentVersion returns the current schema version
func (sm *SchemaManager) getCurrentVersion(conn *pgxpool.Conn) (int, error) {
	ctx := context.Background()
	var version int
	err := conn.QueryRow(ctx, `
        SELECT COALESCE(MAX(version), 0)
        FROM schema_version
    `).Scan(&version)

	if err != nil {
		// Check if the error is because the table doesn't exist
		if isTableNotExistError(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("failed to query schema version: %w", err)
	}

	return version, nil
}

// isTableNotExistError checks if an error is due to a non-existent table
func isTableNotExistError(err error) bool {
	if err == nil {
		return false
	}
	// Check for pgx error with PostgreSQL error code 42P01 (undefined_table)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "42P01"
	}
	// Also handle the case where QueryRow returns pgx.ErrNoRows for non-existent tables
	return errors.Is(err, pgx.ErrNoRows)
}

// MigrationRecord represents a migration record in the database
type MigrationRecord struct {
	Version     int
	Description string
	AppliedAt   time.Time
}

// MigrationStatus represents the status of a migration
type MigrationStatus struct {
	Version     int
	Description string
	Applied     bool
	AppliedAt   *time.Time
}

// savepointExecer is the minimal contract runSavepointed needs from a
// transaction. Narrowing the type from pgx.Tx keeps the helper unit-
// testable with a tiny fake; every call site here passes a real
// pgx.Tx so production behavior is unchanged.
type savepointExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// runSavepointed executes body inside SAVEPOINT name. On success the
// savepoint is released; on failure the savepoint is rolled back and
// released so the surrounding transaction stays usable for any
// follow-up statements.
//
// The pattern guards optional setup blocks (such as the pgvector and
// chat_memories embedding paths in migration #1) from poisoning the
// migration's outer transaction. The pre-fix code logged the inner
// error and continued, but the failed statement had already aborted
// the outer pgx.Tx; the next statement returned SQLSTATE 25P02 and
// the user saw "current transaction is aborted, commands ignored
// until end of transaction block" instead of the real error.
//
// If the rollback or release statements themselves fail (rare; the
// connection is essentially broken at that point) the function joins
// the inner failure with the cleanup failure via errors.Join so
// callers can still see both causes.
func runSavepointed(
	ctx context.Context,
	tx savepointExecer,
	name string,
	body func() error,
) error {
	if _, err := tx.Exec(ctx, "SAVEPOINT "+name); err != nil {
		return fmt.Errorf("failed to set savepoint %s: %w", name, err)
	}

	if bodyErr := body(); bodyErr != nil {
		if rbErr := rollback.ToSavepoint(ctx, tx, name); rbErr != nil {
			return errors.Join(
				fmt.Errorf("savepoint %s body failed: %w", name, bodyErr),
				fmt.Errorf("rollback to %s failed: %w", name, rbErr),
			)
		}
		if _, relErr := tx.Exec(ctx,
			"RELEASE SAVEPOINT "+name); relErr != nil {
			return errors.Join(
				fmt.Errorf("savepoint %s body failed: %w", name, bodyErr),
				fmt.Errorf("release %s failed: %w", name, relErr),
			)
		}
		return bodyErr
	}

	if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT "+name); err != nil {
		return fmt.Errorf("failed to release savepoint %s: %w", name, err)
	}
	return nil
}

// runPgVectorSetup performs the pgvector-dependent half of migration #1
// inside a SAVEPOINT. Three things can go wrong here, all of which the
// migration must isolate so the outer transaction stays clean:
//
//   - pg_available_extensions said vector was available but
//     CREATE EXTENSION still fails (permission denied, packaged libs
//     missing, etc.).
//   - The anomaly_embeddings table itself errors out for some unrelated
//     reason (out of space, schema drift, etc.).
//   - The fk_anomaly_candidates_embedding constraint already exists on
//     a partially populated database. That was the regression that
//     prompted this whole change: ADD CONSTRAINT has no IF NOT EXISTS
//     in PostgreSQL, so a duplicate raises duplicate_object and the
//     surrounding pgx.Tx becomes unusable.
//
// The runInSavepoint wrapper isolates failures here from the rest of
// the migration; the caller logs and continues without anomaly
// embeddings, which the alerter tolerates (Tier 2 similarity matching
// just turns off).
func runPgVectorSetup(ctx context.Context, tx pgx.Tx) error {
	return runSavepointed(ctx, tx, "pgvector_setup", func() error {
		return createAnomalyEmbeddings(ctx, tx)
	})
}

// createAnomalyEmbeddings is the body of runPgVectorSetup: it installs
// pgvector and creates anomaly_embeddings, its HNSW index and the
// foreign key from anomaly_candidates. Every statement is idempotent.
// Migration #1 runs it under a SAVEPOINT; under ColdFront
// EnsureColdFrontEmbeddings runs it in a transaction of its own.
func createAnomalyEmbeddings(ctx context.Context, tx pgx.Tx) error {
	// CREATE EXTENSION IF NOT EXISTS, CREATE TABLE IF NOT EXISTS, the
	// comment, and the HNSW index are issued in a single Exec so
	// failures roll back atomically. candidate_id needs no index of its
	// own: UNIQUE(candidate_id) already creates one, and migration #20
	// drops the duplicate that older installs were given (GitHub issue
	// #615).
	if _, err := tx.Exec(ctx, `
		CREATE EXTENSION IF NOT EXISTS vector;

		CREATE TABLE IF NOT EXISTS public.anomaly_embeddings (
			id BIGSERIAL PRIMARY KEY,
			candidate_id BIGINT REFERENCES anomaly_candidates(id) ON DELETE CASCADE,
			embedding halfvec(4000),
			model_name TEXT NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(candidate_id)
		);

		COMMENT ON TABLE public.anomaly_embeddings IS
			'Embeddings for anomaly candidates used in Tier 2 similarity matching';

		CREATE INDEX IF NOT EXISTS idx_anomaly_embeddings_vector
			ON public.anomaly_embeddings USING hnsw (embedding halfvec_cosine_ops);
	`); err != nil {
		return fmt.Errorf("pgvector schema setup: %w", err)
	}

	// fk_anomaly_candidates_embedding was the original failure mode:
	// re-running migration #1 against a database where it already
	// exists raised duplicate_object and aborted the migration. The
	// idempotent helper checks pg_constraint first so the constraint is
	// added once and re-runs become a no-op.
	return addConstraintIfMissing(ctx, tx,
		"anomaly_candidates",
		"fk_anomaly_candidates_embedding",
		"FOREIGN KEY (embedding_id) REFERENCES anomaly_embeddings(id) ON DELETE SET NULL",
	)
}

// runChatMemoryEmbeddingSetup adds the embedding column and HNSW index
// to chat_memories under its own SAVEPOINT. ADD COLUMN IF NOT EXISTS
// is idempotent on its own, but the HNSW index creation can still fail
// independently (the pgvector version installed by CREATE EXTENSION
// might be old enough not to support HNSW); wrapping the whole block
// keeps that failure from aborting the parent transaction.
func runChatMemoryEmbeddingSetup(ctx context.Context, tx pgx.Tx) error {
	return runSavepointed(ctx, tx, "chat_memories_embedding_setup", func() error {
		return addChatMemoryEmbedding(ctx, tx, defaultChatMemoriesTable)
	})
}

// defaultChatMemoriesTable is the chat_memories table migration #1
// gives its embedding column in the default mode.
const defaultChatMemoriesTable = "public.chat_memories"

// addChatMemoryEmbedding is the body of runChatMemoryEmbeddingSetup;
// like createAnomalyEmbeddings it is idempotent and shared with
// EnsureColdFrontEmbeddings. table is the chat_memories table, quoted
// and schema-qualified: defaultChatMemoriesTable in the default mode,
// and under ColdFront the name the catalog gives the table the
// search_path resolves (format('%I.%I')), never user input.
func addChatMemoryEmbedding(ctx context.Context, tx pgx.Tx, table string) error {
	_, err := tx.Exec(ctx, `
		ALTER TABLE `+table+`
			ADD COLUMN IF NOT EXISTS embedding halfvec(4000);

		COMMENT ON COLUMN `+table+`.embedding IS
			'Vector embedding for similarity search, zero-padded to a fixed width';

		CREATE INDEX IF NOT EXISTS idx_chat_memories_embedding
			ON `+table+` USING hnsw (embedding halfvec_cosine_ops);
	`)
	if err != nil {
		return fmt.Errorf(
			"add chat_memories embedding column/index: %w", err)
	}
	return nil
}

// rowQuerier is the minimal QueryRow contract embeddingColumnTypeName
// needs. Narrowing from pgx.Tx keeps the helper unit-testable with a
// tiny fake; every production call site passes a real pgx.Tx.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// embeddingColumnTypeName returns the format_type() name of the named
// column (for example "vector(1536)" or "halfvec(4000)"). It returns an
// empty string when the table or column does not exist, which lets the
// caller treat a missing column as "nothing to upgrade" rather than an
// error. The lookup joins pg_attribute against pg_class/pg_namespace and
// resolves the type modifier so the dimension is included.
func embeddingColumnTypeName(
	ctx context.Context,
	q rowQuerier,
	table, column string,
) (string, error) {
	var typeName string
	err := q.QueryRow(ctx, `
		SELECT format_type(a.atttypid, a.atttypmod)
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public'
		  AND c.relname = $1
		  AND a.attname = $2
		  AND a.attnum > 0
		  AND NOT a.attisdropped
	`, table, column).Scan(&typeName)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf(
			"failed to read type of %s.%s: %w", table, column, err)
	}
	return typeName, nil
}

// upgradeEmbeddingColumnToHalfvec converts a vector(N) embedding column
// to halfvec(4000) in place, zero-padding existing rows and rebuilding
// the HNSW index, all inside a SAVEPOINT. The SAVEPOINT prevents a
// failure here from poisoning the outer migration transaction (which
// would otherwise surface as the opaque SQLSTATE 25P02 on the following
// statement); it does not swallow the error. A database without pgvector
// has no embedding column, so the type probe returns an empty string and
// the upgrade is a clean no-op. A database whose pgvector is too old to
// provide the halfvec type (halfvec requires pgvector 0.7.0 or newer) but
// which already holds a vector(N) column is different: the ALTER to
// halfvec(4000) fails and that error is propagated, aborting migration
// #6. This is deliberate, because silently leaving the column as
// vector(N) would only defer the breakage to runtime (the application
// casts every embedding to ::halfvec on insert and search), so failing
// the migration loudly is the safer outcome.
//
// The function is fully idempotent. It first reads the current column
// type; it skips every table whose column is already the exact target
// type halfvec(4000) (or whose table/column does not exist), so
// re-running migration #6 is a no-op. A column already sitting at a
// different halfvec width (for example a partially migrated or manually
// created halfvec(1536)) is not treated as done: the application pads
// and casts every embedding to halfvec(4000) on insert and search, so a
// mismatched width would only break at runtime. The function therefore
// fails loudly on any halfvec width other than 4000 rather than
// silently skipping it.
//
// The padding expression mirrors the cast the application performs, so
// stored vectors and freshly inserted vectors share an identical layout:
// short vectors are right-padded with zeros to 4000 dimensions and NULLs
// are preserved as NULL.
func upgradeEmbeddingColumnToHalfvec(
	ctx context.Context,
	tx pgx.Tx,
	table, column, indexName, createIndexSQL string,
) error {
	return runSavepointed(ctx, tx, "upgrade_"+table+"_"+column, func() error {
		typeName, err := embeddingColumnTypeName(ctx, tx, table, column)
		if err != nil {
			return err
		}

		// Nothing to do when the table/column is absent (fresh installs
		// already create halfvec) or the column is already the exact
		// target type.
		if typeName == "" {
			return nil
		}
		if typeName == "halfvec(4000)" {
			return nil
		}
		if strings.HasPrefix(typeName, "halfvec") {
			// Some other halfvec width: a partial or manual migration
			// left the column at the wrong dimension. The application
			// casts every embedding to halfvec(4000), so a mismatched
			// width would only break at runtime; fail loudly here.
			return fmt.Errorf(
				"unexpected halfvec width %q for %s.%s; expected halfvec(4000)",
				typeName, table, column)
		}
		if !strings.HasPrefix(typeName, "vector") {
			// An unexpected type: leave it untouched rather than risk a
			// destructive cast. This should never happen in practice.
			return fmt.Errorf(
				"unexpected type %q for %s.%s; refusing to convert",
				typeName, table, column)
		}

		// Drop the old vector_cosine_ops HNSW index before changing the
		// column type; the operator class no longer matches afterwards.
		if _, err := tx.Exec(ctx,
			fmt.Sprintf("DROP INDEX IF EXISTS public.%s", indexName)); err != nil {
			return fmt.Errorf("drop index %s: %w", indexName, err)
		}

		// Convert the column, zero-padding each non-NULL vector to 4000
		// dimensions and preserving NULLs. The cast goes through the
		// real[] representation so array_fill can append the padding.
		alter := fmt.Sprintf(`
			ALTER TABLE public.%s
				ALTER COLUMN %s TYPE halfvec(4000)
				USING CASE
					WHEN %s IS NULL THEN NULL
					ELSE (%s::real[] || array_fill(0::real,
						ARRAY[4000 - vector_dims(%s)]))::halfvec(4000)
				END
		`, table, column, column, column, column)
		if _, err := tx.Exec(ctx, alter); err != nil {
			return fmt.Errorf("alter column %s.%s: %w", table, column, err)
		}

		// Recreate the HNSW index with the halfvec operator class.
		if _, err := tx.Exec(ctx, createIndexSQL); err != nil {
			return fmt.Errorf("recreate index %s: %w", indexName, err)
		}

		return nil
	})
}
