/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
)

// migrateV6ToV7 converts group grants of a privilege row named "*",
// which RegisterMCPPrivilege accepted before the name was reserved, into
// the wildcard grant that row already conferred through
// GetUserMCPPrivileges. initSchema runs it after the audit gates, since
// it records an audit event for each group it converts, and the grants,
// events and version stamp commit together.
func (s *AuthStore) migrateV6ToV7() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin legacy wildcard migration: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			//nolint:errcheck // The migration error is already being returned.
			tx.Rollback()
		}
	}()

	if err := s.convertLegacyWildcardGrants(tx); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM schema_version"); err != nil {
		return fmt.Errorf("failed to clear schema version: %w", err)
	}
	if _, err := tx.Exec("INSERT INTO schema_version (version) VALUES (?)", 7); err != nil {
		return fmt.Errorf("failed to set schema version: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit legacy wildcard migration: %w", err)
	}
	committed = true

	return nil
}

// convertLegacyWildcardGrants gives each group holding the legacy "*"
// row the wildcard grant in its place, removing the group's individual
// grants as a wildcard grant does. The row itself is left for
// pruneLegacyWildcardRow.
func (s *AuthStore) convertLegacyWildcardGrants(tx *sql.Tx) error {
	var legacyID int64
	err := tx.QueryRow(
		"SELECT id FROM mcp_privilege_identifiers WHERE identifier = ?",
		mcpWildcardIdentifier).Scan(&legacyID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to look up legacy wildcard privilege: %w", err)
	}

	groupIDs, err := legacyWildcardGroups(tx, legacyID)
	if err != nil {
		return err
	}
	for _, groupID := range groupIDs {
		if err := s.convertLegacyWildcardGrant(tx, groupID, legacyID); err != nil {
			return err
		}
	}

	return nil
}

// maxLoggedAnnotation bounds how much of a token's annotation, which
// its creator chose, goes into a log line.
const maxLoggedAnnotation = 128

// pruneLegacyWildcardRow deletes the legacy row named "*" once nothing
// names it, and runs on every open after the migrations. What a token
// scope naming it should become is a separate decision, so while one
// does the row is kept and each such token is logged, on every start,
// for an admin to re-scope.
func (s *AuthStore) pruneLegacyWildcardRow() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("failed to begin legacy wildcard cleanup: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			//nolint:errcheck // The cleanup error is already being returned.
			tx.Rollback()
		}
	}()

	var legacyID int64
	err = tx.QueryRow(
		"SELECT id FROM mcp_privilege_identifiers WHERE identifier = ?",
		mcpWildcardIdentifier).Scan(&legacyID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to look up legacy wildcard privilege: %w", err)
	}

	var groupRefs int
	if err := tx.QueryRow(
		"SELECT COUNT(*) FROM group_mcp_privileges WHERE privilege_identifier_id = ?",
		legacyID).Scan(&groupRefs); err != nil {
		return fmt.Errorf("failed to count group grants of legacy wildcard privilege: %w", err)
	}
	tokens, err := legacyWildcardScopedTokens(tx, legacyID)
	if err != nil {
		return err
	}
	if groupRefs > 0 || len(tokens) > 0 {
		log.Printf("[AUTH] WARNING: kept legacy MCP privilege row named \"*\" (id %d): %d group grant(s) and %d token scope(s) still name it, and it admits nothing through them",
			legacyID, groupRefs, len(tokens))
		for _, token := range tokens {
			annotation := token.annotation
			if len(annotation) > maxLoggedAnnotation {
				annotation = annotation[:maxLoggedAnnotation]
			}
			log.Printf("[AUTH] WARNING: token %d (owner %q, annotation %q) has legacy MCP privilege %d in its scope; re-scope it",
				token.id, token.owner, annotation, legacyID)
		}
		return nil
	}

	if _, err := tx.Exec(
		"DELETE FROM mcp_privilege_identifiers WHERE id = ?", legacyID); err != nil {
		return fmt.Errorf("failed to delete legacy wildcard privilege: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit legacy wildcard cleanup: %w", err)
	}
	committed = true

	return nil
}

// legacyWildcardGroups lists the groups granted the legacy row, in id
// order, reading them all before any is changed.
func legacyWildcardGroups(tx *sql.Tx, legacyID int64) ([]int64, error) {
	rows, err := tx.Query(
		`SELECT group_id FROM group_mcp_privileges
         WHERE privilege_identifier_id = ? ORDER BY group_id`, legacyID)
	if err != nil {
		return nil, fmt.Errorf("failed to list groups granted legacy wildcard privilege: %w", err)
	}
	defer rows.Close()

	var groupIDs []int64
	for rows.Next() {
		var groupID int64
		if err := rows.Scan(&groupID); err != nil {
			return nil, fmt.Errorf("failed to scan group granted legacy wildcard privilege: %w", err)
		}
		groupIDs = append(groupIDs, groupID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to list groups granted legacy wildcard privilege: %w", err)
	}

	return groupIDs, nil
}

// legacyScopedToken identifies a token whose MCP scope names the legacy
// row, by what an admin needs to find and re-scope it.
type legacyScopedToken struct {
	id         int64
	owner      string
	annotation string
}

// legacyWildcardScopedTokens lists the tokens whose MCP scope names the
// legacy row, in id order.
func legacyWildcardScopedTokens(tx *sql.Tx, legacyID int64) ([]legacyScopedToken, error) {
	rows, err := tx.Query(
		`SELECT DISTINCT tms.token_id, COALESCE(u.username, ''), COALESCE(t.annotation, '')
         FROM token_mcp_scope tms
         LEFT JOIN tokens t ON t.id = tms.token_id
         LEFT JOIN users u ON u.id = t.owner_id
         WHERE tms.privilege_identifier_id = ?
         ORDER BY tms.token_id`, legacyID)
	if err != nil {
		return nil, fmt.Errorf("failed to list token scopes naming legacy wildcard privilege: %w", err)
	}
	defer rows.Close()

	var tokens []legacyScopedToken
	for rows.Next() {
		var token legacyScopedToken
		if err := rows.Scan(&token.id, &token.owner, &token.annotation); err != nil {
			return nil, fmt.Errorf("failed to scan token scope naming legacy wildcard privilege: %w", err)
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to list token scopes naming legacy wildcard privilege: %w", err)
	}

	return tokens, nil
}

// convertLegacyWildcardGrant replaces one group's grant of the legacy
// row with the wildcard grant and records it as a system grant of "*".
func (s *AuthStore) convertLegacyWildcardGrant(tx *sql.Tx, groupID,
	legacyID int64) error {

	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO group_mcp_privileges (group_id, privilege_identifier_id)
         VALUES (?, ?)`, groupID, MCPPrivilegeIDWildcard); err != nil {
		return fmt.Errorf("failed to grant wildcard to group %d: %w", groupID, err)
	}
	result, err := tx.Exec(
		"DELETE FROM group_mcp_privileges WHERE group_id = ? AND privilege_identifier_id != ?",
		groupID, MCPPrivilegeIDWildcard)
	if err != nil {
		return fmt.Errorf("failed to remove individual MCP privileges of group %d: %w", groupID, err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to count removed MCP privileges of group %d: %w", groupID, err)
	}

	if err := s.recordAudit(tx, newEvent(systemActor, auditActionPrivilegeMCPGrant,
		auditTargetGroup, &groupID, groupAuditName(tx, groupID), map[string]any{
			"privilege_id":        MCPPrivilegeIDWildcard,
			"privilege_name":      mcpWildcardIdentifier,
			"legacy_privilege_id": legacyID,
			"removed_grants":      removed,
			"reason":              "schema v7: legacy privilege row named * replaced by the wildcard",
		})); err != nil {
		return fmt.Errorf("failed to audit wildcard conversion of group %d: %w", groupID, err)
	}

	return nil
}
