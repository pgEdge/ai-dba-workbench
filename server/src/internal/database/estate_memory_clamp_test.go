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
	"database/sql"
	"testing"
)

func TestClampAvailableMemory(t *testing.T) {
	t.Parallel()

	total := func(v int64) sql.NullInt64 { return sql.NullInt64{Int64: v, Valid: true} }
	cases := []struct {
		name  string
		avail int64
		total sql.NullInt64
		want  int64
	}{
		{"within range", 40, total(100), 40},
		{"equal to total", 100, total(100), 100},
		{"above total", 120, total(100), 100},
		{"negative", -5, total(100), 0},
		{"negative total", 10, total(-1), 0},
		{"no total, positive", 120, sql.NullInt64{}, 120},
		{"no total, negative", -5, sql.NullInt64{}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := clampAvailableMemory(c.avail, c.total); got != c.want {
				t.Errorf("clampAvailableMemory(%d, %+v) = %d, want %d",
					c.avail, c.total, got, c.want)
			}
		})
	}
}
