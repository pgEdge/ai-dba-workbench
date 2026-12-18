/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
package resources

// Test helpers shared with the resources_test package, whose tests also
// drive the read_resource tool from package tools, which imports this
// package.
var (
	NewConnectionInfoTestPool = newConnectionInfoTestPool
	ReadTestAuthStore         = readTestAuthStore
	ReadTestConfig            = readTestConfig
)

// ConnectionNoLongerAccessibleMessage is connectionNoLongerAccessibleMessage.
const ConnectionNoLongerAccessibleMessage = connectionNoLongerAccessibleMessage
