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
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgedge/ai-workbench/server/internal/database"
	"github.com/pgedge/ai-workbench/server/internal/mcp"
	"github.com/pgedge/ai-workbench/server/internal/sqllex"
	"github.com/pgedge/ai-workbench/server/internal/tsv"
)

// parseLimitOffset extracts limit and offset parameters from the tool
// arguments, clamping limit to the range [1, 1000] with a default of
// 100 and offset to a minimum of 0 with a default of 0.
func parseLimitOffset(args map[string]any) (limit int, offset int) {
	limit = 100
	if limitVal, ok := args["limit"]; ok {
		switch v := limitVal.(type) {
		case float64:
			limit = int(v)
		case int:
			limit = v
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 1000 {
		limit = 1000
	}

	offset = 0
	if offsetVal, ok := args["offset"]; ok {
		switch v := offsetVal.(type) {
		case float64:
			offset = int(v)
		case int:
			offset = v
		}
	}
	if offset < 0 {
		offset = 0
	}

	return limit, offset
}

// isShowStatement reports whether sqlQuery is a SHOW, which returns
// rows but is a syntax error with a LIMIT or OFFSET clause.
func isShowStatement(sqlQuery string) bool {
	return sqllex.FirstKeyword(sqlQuery) == "SHOW"
}

// isExplainStatement reports whether sqlQuery is an EXPLAIN. A LIMIT
// appended to one would limit the statement it explains, changing the
// plan, rather than the plan's rows.
func isExplainStatement(sqlQuery string) bool {
	return sqllex.FirstKeyword(sqlQuery) == "EXPLAIN"
}

// isPagedInGo reports whether sqlQuery is paged with readCapWithOffset
// and skipRows rather than an injected LIMIT and OFFSET.
func isPagedInGo(sqlQuery string) bool {
	return isShowStatement(sqlQuery) || isExplainStatement(sqlQuery)
}

// readCapWithOffset is the row cap for a statement paged in Go: the
// offset rows to skip plus the limit, saturating rather than
// overflowing.
func readCapWithOffset(limit, offset int) int {
	if offset > math.MaxInt-limit {
		return math.MaxInt
	}
	return limit + offset
}

// skipRows drops the first offset rows of rows.
func skipRows(rows [][]any, offset int) [][]any {
	if offset >= len(rows) {
		return nil
	}
	return rows[offset:]
}

// injectLimitOffset appends LIMIT and OFFSET clauses to sqlQuery when
// the query is a SELECT-like statement that isPagedInGo does not claim
// and does not already contain them. Other statements are returned
// unchanged, because LIMIT/OFFSET is not valid SQL for them or, for
// EXPLAIN, would change the statement explained. The injected LIMIT
// is limit+1 so the caller can detect whether additional rows exist.
func injectLimitOffset(sqlQuery string, limit, offset int) (modified string, hadLimit, hadOffset bool) {
	if !isSelectQuery(sqlQuery) || isPagedInGo(sqlQuery) {
		return sqlQuery, false, false
	}

	hadLimit = hasLimitClause(sqlQuery)
	hadOffset = hasOffsetClause(sqlQuery)

	// Each clause starts on a new line so that a trailing -- comment in
	// the caller's query cannot comment it out.
	modified = sqlQuery
	injectLimit := limit > 0 && !hadLimit
	injectOffset := offset > 0 && !hadOffset
	if injectLimit || injectOffset {
		// A clause appended after the statement's terminating semicolon
		// is a syntax error, so drop trailing semicolons and whitespace
		// first. A semicolon that ends a trailing -- comment is dropped
		// with it, which leaves the comment's meaning unchanged.
		modified = strings.TrimRight(modified, "; \t\r\n")
	}
	if injectLimit {
		modified = fmt.Sprintf("%s\nLIMIT %d", modified, limit+1)
	}
	if injectOffset {
		modified = fmt.Sprintf("%s\nOFFSET %d", modified, offset)
	}

	return modified, hadLimit, hadOffset
}

// queryResult holds the output of executeReadOnlyQuery.
type queryResult struct {
	ColumnNames  []string
	Rows         [][]any
	WasTruncated bool
	ResultsTSV   string
}

// Stages of executeQueryWith at which a statement can fail.
const (
	queryStageExecute = "execute"
	queryStageRow     = "row"
	queryStageIterate = "iterate"
)

// queryErrorFormatter turns an error raised at one stage of running a
// statement into the message the tool returns.
type queryErrorFormatter func(stage string, err error) string

// defaultQueryErrorFormatter gives the messages executeReadOnlyQuery has always
// returned.
func defaultQueryErrorFormatter(errorPrefix string) queryErrorFormatter {
	return func(stage string, err error) string {
		switch stage {
		case queryStageRow:
			return fmt.Sprintf("Error reading row: %v", err)
		case queryStageIterate:
			return fmt.Sprintf("Error iterating rows: %v", err)
		default:
			return safeToolQueryError(errorPrefix, err)
		}
	}
}

// executeQueryWith is executeReadOnlyQuery with the error messages
// chosen by formatErr. Errors starting the transaction keep their
// usual messages.
func executeQueryWith(
	ctx context.Context,
	pool *pgxpool.Pool,
	sqlQuery string,
	limit int,
	formatErr queryErrorFormatter,
	queryArgs ...any,
) (*queryResult, *mcp.ToolResponse) {
	mt, errResp, cleanup := BeginReadOnlyTx(ctx, pool)
	if errResp != nil {
		return nil, errResp
	}
	defer cleanup()

	// The statement runs under its own context so that it can be stopped
	// once the row cap is reached; see stopAfterCap.
	queryCtx, cancelQuery := context.WithCancel(ctx)
	defer cancelQuery()

	rows, err := mt.Tx.Query(queryCtx, sqlQuery, queryArgs...)
	if err != nil {
		resp, _ := mcp.NewToolError(formatErr(queryStageExecute, err)) //nolint:errcheck // NewToolError always succeeds
		return nil, &resp
	}
	defer rows.Close()

	// Collect column names
	fieldDescriptions := rows.FieldDescriptions()
	var columnNames []string
	for _, fd := range fieldDescriptions {
		columnNames = append(columnNames, string(fd.Name))
	}

	// Collect row data, stopping once a row beyond limit shows that more
	// exist.
	var results [][]any
	wasTruncated := false
	for rows.Next() {
		if limit > 0 && len(results) >= limit {
			wasTruncated = true
			break
		}
		values, err := rows.Values()
		if err != nil {
			resp, _ := mcp.NewToolError(formatErr(queryStageRow, err)) //nolint:errcheck // NewToolError always succeeds
			return nil, &resp
		}
		results = append(results, values)
	}
	if wasTruncated {
		stopAfterCap(rows, cancelQuery)
	} else {
		rows.Close()
	}

	// stoppedAtCap is true when the cap's cancellation, rather than the
	// caller's context, ended the statement: the rows already read are
	// the result, and the connection has been closed under the
	// transaction, so cleanup's rollback releases it to the pool to be
	// discarded.
	stoppedAtCap := wasTruncated && queryCtx.Err() != nil && ctx.Err() == nil
	if err := rows.Err(); err != nil && !stoppedAtCap {
		resp, _ := mcp.NewToolError(formatErr(queryStageIterate, err)) //nolint:errcheck // NewToolError always succeeds
		return nil, &resp
	}

	return &queryResult{
		ColumnNames:  columnNames,
		Rows:         results,
		WasTruncated: wasTruncated,
		ResultsTSV:   tsv.FormatResults(columnNames, results),
	}, nil
}

// capDrainGrace is how long closing a capped result may spend reading
// the rows beyond the cap before the statement is canceled. A statement
// bounded by the LIMIT injectLimitOffset adds has at most the one extra
// row the cap has already read, so it finishes well inside the grace
// and keeps its pooled connection; one without, such as a caller's
// LIMIT 50000000, is stopped rather than run to completion.
var capDrainGrace = 200 * time.Millisecond

// stopAfterCap closes rows once the row cap has been reached. pgx's
// rows.Close reads every remaining row, so the statement's context is
// canceled if closing has not finished within capDrainGrace. pgx
// answers the cancellation by setting an immediate deadline on the
// socket, which ends the read and closes the connection, and the
// server abandons the statement when it can no longer send rows.
func stopAfterCap(rows pgx.Rows, cancelQuery context.CancelFunc) {
	timer := time.AfterFunc(capDrainGrace, cancelQuery)
	rows.Close()
	timer.Stop()
}

// executeReadOnlyQuery runs sqlQuery inside a read-only transaction on
// pool, returns at most limit rows (0 means no cap), and formats the
// result as TSV. The cap is enforced while reading rather than relying
// on the LIMIT injectLimitOffset adds, which is absent when the caller
// wrote their own (or when hasLimitClause matches the word LIMIT
// anywhere else in the text); reading stops at the first row beyond the
// cap, which marks the result truncated, and stopAfterCap then stops
// the statement rather than reading the rest of its rows. queryArgs are
// bound to the statement's placeholders.
func executeReadOnlyQuery(
	ctx context.Context,
	pool *pgxpool.Pool,
	sqlQuery string,
	limit int,
	errorPrefix string,
	queryArgs ...any,
) (*queryResult, *mcp.ToolResponse) {
	return executeQueryWith(ctx, pool, sqlQuery, limit,
		defaultQueryErrorFormatter(errorPrefix), queryArgs...)
}

// safeToolQueryError sanitizes a query execution error for MCP tool
// responses. For recognized PostgreSQL errors it returns the server
// message, except for errors raised whilst connecting, which describe
// whatever host the pool dialed and so are logged and replaced with
// generic text; for known transient conditions it returns a descriptive
// message. All other errors are logged and replaced with a generic
// message to avoid leaking internal details.
func safeToolQueryError(prefix string, err error) string {
	if database.IsConnectFailure(err) {
		log.Printf("Tool query connection error: %v", err)
		return fmt.Sprintf("%sconnection error; the database may be unreachable", prefix)
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if pgErr.Detail != "" {
			return fmt.Sprintf("%s%s (%s)", prefix, pgErr.Message, pgErr.Detail)
		}
		return fmt.Sprintf("%s%s", prefix, pgErr.Message)
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("%squery timed out", prefix)
	}

	if errors.Is(err, context.Canceled) {
		return fmt.Sprintf("%squery was canceled", prefix)
	}

	msg := err.Error()
	lower := strings.ToLower(msg)
	connectionPatterns := []string{
		"connection refused",
		"connection reset",
		"connection timed out",
		"no such host",
		"i/o timeout",
		"broken pipe",
		"closed network connection",
		"failed to connect",
	}
	for _, p := range connectionPatterns {
		if strings.Contains(lower, p) {
			return fmt.Sprintf("%sconnection error; the database may be unreachable", prefix)
		}
	}

	if (strings.Contains(lower, "expected") && strings.Contains(lower, "arguments")) ||
		strings.Contains(lower, "arguments, got") {
		return fmt.Sprintf(
			"%squery contains parameter placeholders ($1, $2, ...) "+
				"that require values; these cannot be executed directly", prefix)
	}

	log.Printf("MCP tool query error (non-PgError): %v", err)
	return fmt.Sprintf("%san internal error occurred", prefix)
}
