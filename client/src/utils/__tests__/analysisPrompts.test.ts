/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { describe, it, expect } from 'vitest';
import {
    DIAGNOSIS_GUIDANCE,
    SQL_CODE_BLOCK_RULES,
    SQL_PLACEHOLDER_RULES,
} from '../analysisPrompts';

// ---------------------------------------------------------------------------
// SQL_CODE_BLOCK_RULES
// ---------------------------------------------------------------------------

describe('SQL_CODE_BLOCK_RULES', () => {
    it('is a non-empty string', () => {
        expect(typeof SQL_CODE_BLOCK_RULES).toBe('string');
        expect(SQL_CODE_BLOCK_RULES.length).toBeGreaterThan(0);
    });

    it('instructs the LLM to emit one query per sql code block', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain(
            'NEVER combine multiple queries in one block',
        );
    });

    it('lists the correct pg_stat_user_tables columns', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain('pg_stat_user_tables:');
        expect(SQL_CODE_BLOCK_RULES).toContain('n_dead_tup');
    });

    it('directs version-specific validation against the server context', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain(
            'valid for the specific PostgreSQL version in use',
        );
    });

    // -----------------------------------------------------------------------
    // bgwriter / checkpointer split (issue #286)
    // -----------------------------------------------------------------------

    it('mentions the new pg_stat_checkpointer view', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain('pg_stat_checkpointer');
    });

    it('lists the PostgreSQL 17+ pg_stat_checkpointer columns', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain('num_timed');
        expect(SQL_CODE_BLOCK_RULES).toContain('num_requested');
        expect(SQL_CODE_BLOCK_RULES).toContain('buffers_written');
    });

    it('flags pg_stat_checkpointer as PostgreSQL 17+ only', () => {
        expect(SQL_CODE_BLOCK_RULES).toMatch(
            /pg_stat_checkpointer.*PostgreSQL 17\+ ONLY/,
        );
    });

    it('explains the checkpoint columns moved in PostgreSQL 17+', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain(
            'were MOVED out of pg_stat_bgwriter into pg_stat_checkpointer',
        );
    });

    it('describes pg_stat_bgwriter for PostgreSQL 16 and earlier', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain(
            'pg_stat_bgwriter (PostgreSQL 16 and earlier, combined view)',
        );
    });

    it('describes pg_stat_bgwriter for PostgreSQL 17+', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain(
            'pg_stat_bgwriter (PostgreSQL 17+, background-writer stats only)',
        );
    });

    it('does not present the old combined columns as universally correct', () => {
        // The legacy checkpoint columns must never appear on a bare
        // pg_stat_bgwriter line that omits a version qualifier; the only
        // mentions are now version-scoped or in the "moved" explanation.
        const lines = SQL_CODE_BLOCK_RULES.split('\n');
        const legacyBareLine = lines.find(
            (line) =>
                /pg_stat_bgwriter: checkpoints_timed/.test(line),
        );
        expect(legacyBareLine).toBeUndefined();
    });

    it('keeps checkpoint columns out of the PG17+ bgwriter list', () => {
        const lines = SQL_CODE_BLOCK_RULES.split('\n');
        const pg17BgwriterLine = lines.find((line) =>
            line.includes(
                'pg_stat_bgwriter (PostgreSQL 17+, background-writer stats only)',
            ),
        );
        expect(pg17BgwriterLine).toBeDefined();
        expect(pg17BgwriterLine).not.toContain('checkpoints_timed');
        expect(pg17BgwriterLine).not.toContain('buffers_checkpoint');
    });

    // -----------------------------------------------------------------------
    // buffers_backend removal in PG17+ (issue #292)
    // -----------------------------------------------------------------------

    it('explains buffers_backend was removed from pg_stat_bgwriter in PG17+', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain(
            'buffers_backend and buffers_backend_fsync were REMOVED from pg_stat_bgwriter',
        );
    });

    it('directs backend-written-buffer stats to pg_stat_io on PG17+', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain('pg_stat_io');
    });

    it('forbids referencing buffers_backend on pg_stat_bgwriter for PG17+', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain(
            'MUST NOT reference buffers_backend or buffers_backend_fsync against pg_stat_bgwriter on PostgreSQL 17+',
        );
    });

    it('still lists buffers_backend as valid for PostgreSQL 16 and earlier', () => {
        const lines = SQL_CODE_BLOCK_RULES.split('\n');
        const pg16BgwriterLine = lines.find((line) =>
            line.includes(
                'pg_stat_bgwriter (PostgreSQL 16 and earlier, combined view)',
            ),
        );
        expect(pg16BgwriterLine).toBeDefined();
        expect(pg16BgwriterLine).toContain('buffers_backend');
        expect(pg16BgwriterLine).toContain('buffers_backend_fsync');
    });
});

// ---------------------------------------------------------------------------
// Schema grounding and bind parameters (issue #532)
// ---------------------------------------------------------------------------

describe('SQL_CODE_BLOCK_RULES schema grounding', () => {
    it('requires get_schema_info before naming user objects', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain(
            'you MUST first call get_schema_info for the target connection_id',
        );
    });

    it('names the observed hallucinated columns as counter-examples', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain('total_ram');
        expect(SQL_CODE_BLOCK_RULES).toContain('max_connections');
    });

    it('forbids numbered bind-parameter placeholders', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain(
            'NEVER use $1, $2 or any other numbered bind-parameter placeholder',
        );
    });

    it('offers a non-SQL fence for genuine templates', () => {
        expect(SQL_CODE_BLOCK_RULES).toContain('label it as a template');
    });
});

// ---------------------------------------------------------------------------
// SQL_PLACEHOLDER_RULES
// ---------------------------------------------------------------------------

describe('SQL_PLACEHOLDER_RULES', () => {
    it('is a non-empty string', () => {
        expect(typeof SQL_PLACEHOLDER_RULES).toBe('string');
        expect(SQL_PLACEHOLDER_RULES.length).toBeGreaterThan(0);
    });

    it('forbids placeholder identifiers', () => {
        expect(SQL_PLACEHOLDER_RULES).toContain(
            'NEVER use placeholder names',
        );
    });

    it('protects PRIMARY KEY and UNIQUE constraint indexes', () => {
        expect(SQL_PLACEHOLDER_RULES).toContain(
            'NEVER suggest dropping indexes that implement PRIMARY KEY or UNIQUE constraints',
        );
    });
});

// ---------------------------------------------------------------------------
// DIAGNOSIS_GUIDANCE (issue #959)
// ---------------------------------------------------------------------------

describe('DIAGNOSIS_GUIDANCE', () => {
    it('checks query statistics before blaming connection load', () => {
        expect(DIAGNOSIS_GUIDANCE).toContain(
            'check the query statistics BEFORE attributing the problem to connection load',
        );
        expect(DIAGNOSIS_GUIDANCE).toContain('query_datastore (source "pg_stat_statements"');
        expect(DIAGNOSIS_GUIDANCE).toContain('source "pg_stat_all_tables"');
        expect(DIAGNOSIS_GUIDANCE).toContain('missing index');
    });

    // Without the connection and database a statement or table cannot be
    // placed in a multi-server estate, and alert analysis could blame
    // another server's statement.
    it('identifies and scopes rows by connection and database', () => {
        expect(DIAGNOSIS_GUIDANCE).toContain(
            'columns connection_id, database_name, queryid, query,',
        );
        expect(DIAGNOSIS_GUIDANCE).toContain(
            'columns connection_id, database_name, schemaname, relname,',
        );
        expect(DIAGNOSIS_GUIDANCE).toContain(
            "in alert analysis always the alert's connection",
        );
        expect(DIAGNOSIS_GUIDANCE).toContain(
            "on that row's connection_id and database_name",
        );
        expect(DIAGNOSIS_GUIDANCE).toContain(
            'also filter database_name to it in both lookups',
        );
        expect(DIAGNOSIS_GUIDANCE).toContain('join it to pg_database on dbid');
        expect(DIAGNOSIS_GUIDANCE).toContain(
            'through a database where pg_extension lists pg_stat_statements',
        );
    });

    it("skips the Workbench's own statements and catalog tables", () => {
        expect(DIAGNOSIS_GUIDANCE).toContain('ai_dba_wb_probe or ai_dba_wb_internal');
        expect(DIAGNOSIS_GUIDANCE).toContain(
            'schemaname not in pg_catalog, information_schema and pg_toast',
        );
    });

    it('flags stale and missing statements in the datastore', () => {
        expect(DIAGNOSIS_GUIDANCE).toContain('ignore rows whose collected_at is well before the newest');
        expect(DIAGNOSIS_GUIDANCE).toContain('only the 1,000 statements with the highest total_exec_time');
    });

    it('explains without rerunning the statement or sending placeholders', () => {
        expect(DIAGNOSIS_GUIDANCE).toContain('with analyze set to false');
        expect(DIAGNOSIS_GUIDANCE).toContain('placeholders such as $1');
    });

    it('treats a pool at its own limit as connection exhaustion', () => {
        expect(DIAGNOSIS_GUIDANCE).toContain('pooler at its own configured limit');
    });

    it('checks for an existing index before recommending one', () => {
        expect(DIAGNOSIS_GUIDANCE).toContain('no existing index covers the columns');
        expect(DIAGNOSIS_GUIDANCE).toContain('the recommendation is unconfirmed');
        expect(DIAGNOSIS_GUIDANCE).toContain('read the index definitions');
        expect(DIAGNOSIS_GUIDANCE).toContain('index coverage is unconfirmed');
    });

    it('limits recommendations to software present in the estate or pgEdge', () => {
        expect(DIAGNOSIS_GUIDANCE).toContain(
            'Never name a third-party product',
        );
    });

    it('requires units to match and the arithmetic to be shown for ratios', () => {
        expect(DIAGNOSIS_GUIDANCE).toContain('convert both to the same unit');
        expect(DIAGNOSIS_GUIDANCE).toContain(
            '13,900 ms / 0.608 ms, about 22,900 times faster',
        );
        // The worked example must itself be right.
        expect(Math.round(13900 / 0.608 / 100) * 100).toBe(22900);
    });
});
