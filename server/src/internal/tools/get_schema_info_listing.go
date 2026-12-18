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
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/tsv"
)

// Page sizes for get_schema_info. Column detail runs to about 1,000
// characters per table, and a listing row to about 50, so either page
// stays near 10,000 characters; a chat client resends every result on
// each later call, so a larger page multiplies its cost.
const (
	// schemaDetailThreshold is the most tables for which the auto
	// mode returns columns rather than a listing.
	schemaDetailThreshold  = 10
	schemaListDefaultLimit = 100
	schemaListMaxLimit     = 100
	schemaColumnsMaxLimit  = 10
)

// Values of the get_schema_info detail argument.
const (
	schemaDetailAuto    = "auto"
	schemaDetailTables  = "tables"
	schemaDetailColumns = "columns"
)

var schemaDetailValues = []string{schemaDetailAuto, schemaDetailTables, schemaDetailColumns}

// schemaInfoArgs holds the parsed filters and paging of one
// get_schema_info call.
type schemaInfoArgs struct {
	schemaName  string
	tableName   string
	tableFilter string
	vectorOnly  bool
	detail      string
	// limit is zero when the caller gave none.
	limit  int
	offset int
	// paged is true when the caller gave limit or offset.
	paged bool
}

// filtered reports whether any filter narrows the tables matched.
func (a schemaInfoArgs) filtered() bool {
	return a.schemaName != "" || a.tableFilter != "" || a.vectorOnly
}

// parseSchemaInfoArgs validates the get_schema_info arguments, returning
// an error message for the caller when one is invalid.
func parseSchemaInfoArgs(args map[string]any) (schemaInfoArgs, string) {
	a := schemaInfoArgs{detail: schemaDetailAuto}
	a.schemaName = stringValue(args["schema_name"])
	a.tableName = stringValue(args["table_name"])
	a.tableFilter = stringValue(args["table_filter"])
	if v, ok := args["vector_tables_only"].(bool); ok {
		a.vectorOnly = v
	}

	if a.tableName != "" && a.schemaName == "" {
		return a, "table_name requires schema_name to be specified"
	}

	if v, ok := args["detail"]; ok && v != nil {
		d, isString := v.(string)
		if !isString || !slices.Contains(schemaDetailValues, d) {
			return a, fmt.Sprintf("Invalid 'detail' parameter: must be one of %s",
				strings.Join(schemaDetailValues, ", "))
		}
		a.detail = d
	}
	if compact, ok := args["compact"].(bool); ok && compact {
		if a.detail == schemaDetailColumns {
			return a, "compact=true conflicts with detail=\"columns\"; pass one of them"
		}
		a.detail = schemaDetailTables
	}

	if v, ok := args["limit"]; ok && v != nil {
		n, ok := integerValue(v)
		if !ok || n < 1 || n > schemaListMaxLimit {
			return a, fmt.Sprintf("Invalid 'limit' parameter: must be an integer between 1 and %d", schemaListMaxLimit)
		}
		a.limit = int(n)
		a.paged = true
	}
	if v, ok := args["offset"]; ok && v != nil {
		n, ok := integerValue(v)
		if !ok || n < 0 || n > math.MaxInt32 {
			return a, fmt.Sprintf("Invalid 'offset' parameter: must be an integer of 0 or more (at most %d)", math.MaxInt32)
		}
		a.offset = int(n)
		a.paged = true
	}
	return a, ""
}

// hasVectorColumn reports whether a table has a pgvector column.
func hasVectorColumn(table *database.TableInfo) bool {
	for i := range table.Columns {
		if table.Columns[i].IsVectorColumn {
			return true
		}
	}
	return false
}

// matchSchemaTables returns the tables that pass every filter, sorted by
// schema and table so that offsets name the same tables on every call.
func matchSchemaTables(metadata map[string]database.TableInfo, a schemaInfoArgs) []database.TableInfo {
	filter := strings.ToLower(a.tableFilter)
	var matched []database.TableInfo
	for key := range metadata {
		table := metadata[key]
		if a.schemaName != "" && table.SchemaName != a.schemaName {
			continue
		}
		if a.tableName != "" && table.TableName != a.tableName {
			continue
		}
		if filter != "" && !strings.Contains(strings.ToLower(table.TableName), filter) {
			continue
		}
		if a.vectorOnly && !hasVectorColumn(&table) {
			continue
		}
		matched = append(matched, table)
	}
	slices.SortFunc(matched, func(x, y database.TableInfo) int {
		return cmp.Or(cmp.Compare(x.SchemaName, y.SchemaName),
			cmp.Compare(x.TableName, y.TableName))
	})
	return matched
}

// showColumns reports whether a call returns column detail rather than
// a table listing: always for a named table or detail="columns", and
// in the auto mode when few enough tables match.
func showColumns(a schemaInfoArgs, matched int) bool {
	switch {
	case a.tableName != "", a.detail == schemaDetailColumns:
		return true
	case a.detail == schemaDetailTables:
		return false
	default:
		return matched <= schemaDetailThreshold
	}
}

// schemaPageLimit returns the number of tables one page holds: the
// caller's limit, capped at schemaColumnsMaxLimit for column detail.
func schemaPageLimit(a schemaInfoArgs, columns bool) int {
	limit := a.limit
	if columns {
		if limit == 0 || limit > schemaColumnsMaxLimit {
			limit = schemaColumnsMaxLimit
		}
		return limit
	}
	if limit == 0 {
		limit = schemaListDefaultLimit
	}
	return limit
}

// schemaCountLine describes which of the total matching tables a page
// shows, naming the offset of the next page when more tables exist.
func schemaCountLine(total, shown, offset int, columns bool) string {
	what := "tables"
	if columns {
		what = "tables with their columns"
	}
	switch {
	case offset == 0 && shown == total:
		return fmt.Sprintf("Showing all %d matching %s", total, what)
	case offset+shown < total:
		return fmt.Sprintf("Showing %s %d-%d of %d matching (more available - use offset=%d for next page)",
			what, offset+1, offset+shown, total, offset+shown)
	default:
		return fmt.Sprintf("Showing %s %d-%d of %d matching (last page)",
			what, offset+1, offset+shown, total)
	}
}

// schemaListingHint tells the model how to reach column detail when a
// listing stands in for it because too many tables matched.
const schemaListingHint = "Columns are omitted because more than 10 tables " +
	"match. For a table's columns pass schema_name and table_name; to " +
	"find tables by name pass table_filter (part of the name)."

// writeSchemaListing writes one TSV row per table: its schema, name,
// type, column count and description.
func writeSchemaListing(sb *strings.Builder, tables []database.TableInfo) {
	sb.WriteString("schema\ttable\ttype\tcolumns\ttable_desc\n")
	for i := range tables {
		t := &tables[i]
		sb.WriteString(tsv.BuildRow(
			t.SchemaName,
			t.TableName,
			t.TableType,
			fmt.Sprintf("%d", len(t.Columns)),
			t.Description,
		))
		sb.WriteString("\n")
	}
}

// writeSchemaColumns writes one TSV row per column of each table.
func writeSchemaColumns(sb *strings.Builder, tables []database.TableInfo) {
	sb.WriteString("schema\ttable\ttype\ttable_desc\tcolumn\tdata_type\tnullable\tcol_desc\tis_pk\tis_unique\tfk_ref\tis_indexed\tidentity\tdefault\tis_vector\tvector_dims\n")
	for i := range tables {
		table := &tables[i]
		for j := range table.Columns {
			col := &table.Columns[j]
			sb.WriteString(tsv.BuildRow(
				table.SchemaName,
				table.TableName,
				table.TableType,
				table.Description,
				col.ColumnName,
				col.DataType,
				col.IsNullable,
				col.Description,
				fmt.Sprintf("%t", col.IsPrimaryKey),
				fmt.Sprintf("%t", col.IsUnique),
				col.ForeignKeyRef,
				fmt.Sprintf("%t", col.IsIndexed),
				col.IsIdentity,
				col.DefaultValue,
				fmt.Sprintf("%t", col.IsVectorColumn),
				fmt.Sprintf("%d", col.VectorDimensions),
			))
			sb.WriteString("\n")
		}
	}
}

// writeSchemaSummary writes the per-schema overview returned when a
// call without filters matches more than schemaDetailThreshold tables.
func writeSchemaSummary(sb *strings.Builder, tables []database.TableInfo) {
	type schemaStats struct {
		name         string
		tableNames   []string
		vectorTables []string
	}
	// tables is sorted by schema, so each schema's tables are adjacent.
	var schemas []*schemaStats
	for i := range tables {
		t := &tables[i]
		if len(schemas) == 0 || schemas[len(schemas)-1].name != t.SchemaName {
			schemas = append(schemas, &schemaStats{name: t.SchemaName})
		}
		s := schemas[len(schemas)-1]
		s.tableNames = append(s.tableNames, t.TableName)
		if hasVectorColumn(t) {
			s.vectorTables = append(s.vectorTables, t.TableName)
		}
	}

	sb.WriteString("Database Schema Summary:\n")
	sb.WriteString("========================\n\n")
	fmt.Fprintf(sb, "Found %d tables across %d schemas.\n\n", len(tables), len(schemas))

	const previewCount = 5
	for _, s := range schemas {
		fmt.Fprintf(sb, "Schema '%s': %d tables\n", s.name, len(s.tableNames))
		preview := s.tableNames[:min(previewCount, len(s.tableNames))]
		fmt.Fprintf(sb, "  Tables: %s", strings.Join(preview, ", "))
		if len(s.tableNames) > previewCount {
			fmt.Fprintf(sb, ", ... (+%d more)", len(s.tableNames)-previewCount)
		}
		sb.WriteString("\n")
		if len(s.vectorTables) > 0 {
			fmt.Fprintf(sb, "  Vector-enabled: %s\n", strings.Join(s.vectorTables, ", "))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("<next_steps>\n")
	sb.WriteString("1. Find tables by part of their name (any schema):\n")
	sb.WriteString("   → get_schema_info(table_filter=\"<part of the name>\")\n\n")
	sb.WriteString("2. List one schema's tables:\n")
	for _, s := range schemas {
		fmt.Fprintf(sb, "   → get_schema_info(schema_name=%q)\n", s.name)
	}
	sb.WriteString("\n3. Get one table's columns:\n")
	sb.WriteString("   → get_schema_info(schema_name=\"<schema>\", table_name=\"<table>\")\n\n")
	sb.WriteString("4. Get only vector-enabled tables:\n")
	sb.WriteString("   → get_schema_info(vector_tables_only=true)\n")
	sb.WriteString("</next_steps>\n")
}

// emptyFilterResult explains a table_filter that matched no table, and
// how to list the tables the other filters allow.
func emptyFilterResult(a schemaInfoArgs) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\nNo table name contains %q", a.tableFilter)
	without := "get_schema_info(detail=\"tables\")"
	if a.schemaName != "" {
		fmt.Fprintf(&b, " in schema '%s'", a.schemaName)
		without = fmt.Sprintf("get_schema_info(schema_name=%q, detail=\"tables\")", a.schemaName)
	}
	if a.vectorOnly {
		b.WriteString(" among tables with vector columns")
	}
	b.WriteString(". The match is a case-insensitive substring of the " +
		"table name only, not of schema or column names.\n\n")
	b.WriteString("<next_steps>\n")
	b.WriteString("1. Try a shorter or different part of the name.\n")
	fmt.Fprintf(&b, "2. List the tables without the name filter:\n   → %s\n", without)
	b.WriteString("</next_steps>\n")
	return b.String()
}
