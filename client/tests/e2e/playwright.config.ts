/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { defineConfig, devices } from '@playwright/test';
import * as fs from 'node:fs';
import * as path from 'node:path';

/*
 * One run = one replication topology. E2E_TOPOLOGY (physical | logical |
 * spock; default physical) selects it, and this config's testMatch picks
 * exactly the specs that topology needs. There is ONE flat set of specs per
 * run (workers: 1, fullyParallel: false): they execute serially and continue
 * past failures by default, which gives clean full-name output without the
 * cascade-skip of project dependencies. The topology is a parameter, NOT a
 * Playwright project — the three projects below are browser engines, run
 * against the same selected topology.
 */

type Topology = 'physical' | 'logical' | 'spock';

function resolveTopology(): Topology {
    const raw = (process.env.E2E_TOPOLOGY ?? '').trim().toLowerCase();
    if (raw === '') {
        return 'physical';
    }
    if (raw === 'physical' || raw === 'logical' || raw === 'spock') {
        return raw;
    }
    throw new Error(
        `Invalid E2E_TOPOLOGY value "${process.env.E2E_TOPOLOGY}". Expected ` +
        'one of "physical", "logical" or "spock" (or unset for physical).',
    );
}

const SPECS_DIR = path.join(__dirname, 'specs');

/** Absolute paths of every *.spec.ts directly inside `dir`. */
function specFilesIn(dir: string): string[] {
    return fs
        .readdirSync(dir)
        .filter((entry) => entry.endsWith('.spec.ts'))
        .map((entry) => path.join(dir, entry));
}

/** Absolute path of a spec under specs/ from its path segments. */
function specPath(...parts: string[]): string {
    return path.join(SPECS_DIR, ...parts);
}

/*
 * Group 1 — topology-agnostic functional specs. Always run, unchanged,
 * regardless of the selected topology.
 */
const FUNCTIONAL_SPECS: string[] = [
    'auth',
    'rbac',
    'user-management',
    'group-management',
    'token-management',
    'theme-switching',
    'notification-channels',
    'probe-management',
    'alert-management',
    'rpm-kb-package',
].map((base) => specPath(`${base}.spec.ts`));

/*
 * Group 2 — shared cluster-touching specs. Always run; each resolves to the
 * SELECTED topology's cluster/connections at runtime via
 * helpers/topology-connection.helper.ts.
 */
const SHARED_CLUSTER_SPECS: string[] = [
    'server-group-permission-inheritance',
    'server-nested-group-permission-inheritance',
    'server-token-scope-rbac',
    'server-visibility-rbac',
    'server-monitoring',
].map((base) => specPath(`${base}.spec.ts`));
SHARED_CLUSTER_SPECS.push(specPath('monitoring', 'ask-ellie-tools.spec.ts'));

/*
 * Group 3 — the selected topology's own setup + monitoring + cleanup specs.
 * ask-ellie-tools is excluded from physical's monitoring glob because it is
 * already a shared spec (Group 2).
 */
function topologyOwnSpecs(topology: Topology): string[] {
    switch (topology) {
        case 'physical':
            return [
                specPath('replication-cluster.spec.ts'),
                ...specFilesIn(specPath('monitoring')).filter(
                    (f) => path.basename(f) !== 'ask-ellie-tools.spec.ts',
                ),
                specPath('zz-physical-cluster-cleanup.spec.ts'),
            ];
        case 'logical':
            return specFilesIn(specPath('zzz-logical'));
        case 'spock':
            return specFilesIn(specPath('zzz-spock'));
    }
}

const TOPOLOGY = resolveTopology();

function escapeRegExp(value: string): string {
    return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

/*
 * Build testMatch as exact-file RegExps: each selected absolute path anchored
 * at the end ($), so a file is included iff its full path is one we selected.
 * This disambiguates same-named specs that live in several directories (e.g.
 * alert-lifecycle.spec.ts under monitoring/, zzz-logical/ and zzz-spock/).
 */
const SELECTED_SPECS: string[] = [
    ...FUNCTIONAL_SPECS,
    ...SHARED_CLUSTER_SPECS,
    ...topologyOwnSpecs(TOPOLOGY),
];
const testMatch = SELECTED_SPECS.map(
    (abs) => new RegExp(escapeRegExp(abs) + '$'),
);

export default defineConfig({
    testDir: './specs',
    timeout: 30_000,
    expect: { timeout: 10_000 },
    fullyParallel: false,
    forbidOnly: !!process.env.CI,
    // Retry failed tests up to 2x. A test that passes on a retry is reported
    // as "flaky" and the run still exits green; a test that fails every retry
    // stays "failed" — so retries absorb genuine non-determinism (GUI
    // refresh-lag, occasional LLM tool-call declines) WITHOUT hiding a real
    // regression. The deterministic failures are fixed in the specs, not
    // retried away. Override with `--retries=0` when debugging a single spec.
    retries: Number(process.env.E2E_RETRIES ?? 2),
    workers: 1,
    testMatch,
    globalSetup: './fixtures/global.setup.ts',
    globalTeardown: './fixtures/global.teardown.ts',
    reporter: process.env.CI
        ? [['html', { open: 'never' }], ['junit', { outputFile: 'test-results/junit.xml' }], ['allure-playwright', { suiteTitle: false }]]
        : [['html'], ['list'], ['allure-playwright', { suiteTitle: false }]],
    use: {
        baseURL: process.env.E2E_BASE_URL || 'http://localhost:3000',
        trace: 'on-first-retry',
        screenshot: 'only-on-failure',
        video: 'retain-on-failure',
    },
    projects: [
        {
            name: 'chromium',
            use: { ...devices['Desktop Chrome'] },
        },
        {
            name: 'firefox',
            use: { ...devices['Desktop Firefox'] },
        },
        {
            name: 'webkit',
            use: { ...devices['Desktop Safari'] },
        },
    ],
});
