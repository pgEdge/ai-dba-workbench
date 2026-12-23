/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import type { ConnectionResponse } from './api.helper';
import {
    CLUSTER_NAME as PHYSICAL_CLUSTER_NAME,
    PRIMARY_SERVER,
} from './cluster-setup.helper';
import {
    LOGICAL_CLUSTER_NAME,
    LOGICAL_NODE1,
    LOGICAL_NODE2,
} from './logical-cluster-setup.helper';
import {
    SPOCK_CLUSTER_NAME,
    SPOCK_NODE1,
    SPOCK_NODE2,
    SPOCK_NODE3,
} from './spock-cluster-setup.helper';

/**
 * The whole suite runs against exactly ONE replication topology per
 * `npx playwright test` invocation, selected by the `E2E_TOPOLOGY`
 * environment variable (physical | logical | spock; default physical).
 * The config builds a single Playwright project whose testMatch is keyed
 * off that same variable (see playwright.config.ts), so every spec in a
 * run shares one topology.
 *
 * The four server-*-rbac specs (server-group-permission-inheritance,
 * server-nested-group-permission-inheritance, server-token-scope-rbac,
 * server-visibility-rbac) and the Ask Ellie MCP-tool suite are shared
 * members of that run regardless of which topology is selected: the same
 * spec file runs under physical, logical or spock, each time expected to
 * grant and assert against THAT run's own cluster and nodes. They can no
 * longer hardcode a cluster name or a "primary-node" connection — that was
 * only workable while these specs lived exclusively alongside the physical
 * cluster.
 *
 * Nor can they fall back to a *loose* name pattern (e.g. the previous
 * `/primary/i`) to find "the" interesting connection. A loose match could
 * silently resolve to a leftover connection from an earlier run of a
 * different topology against the same backend, granting/asserting
 * privileges against a connection that has nothing to do with the topology
 * actually under test. Each spec instead asks, from `E2E_TOPOLOGY`, "which
 * topology am I running under?" and resolves the exact cluster/connection
 * names that topology's own setup spec registers.
 */

export type Topology = 'physical' | 'logical' | 'spock';

export interface TopologyServers {
    /** Which topology this fixture describes. */
    readonly topology: Topology;
    /** Name of the cluster this topology's setup spec registers. */
    readonly clusterName: string;
    /**
     * The one connection these RBAC specs grant privileges on / share
     * with a non-privileged user. Physical has a genuine primary; logical
     * has no "primary" but a Publisher node serves the same role in these
     * tests; Spock is multi-master with no canonical node, so the first
     * mesh member is used as an arbitrary but stable representative.
     */
    readonly sharedServerName: string;
    /** Every other node registered under the same cluster. */
    readonly otherServerNames: readonly string[];
}

// Physical's standby names are not exported anywhere reusable: they are
// local constants inside replication-cluster.spec.ts, which cannot be
// imported here — loading a spec file registers its `test.describe`
// blocks as a side effect, so importing it from a shared helper would
// re-run its tests under every file that imports this helper too. Keep
// these two literals in sync by hand with the `SERVERS` array in
// replication-cluster.spec.ts.
const PHYSICAL_OTHER_SERVERS: readonly string[] = [
    'standby-node-1',
    'standby-node-2',
];

const TOPOLOGY_SERVERS: Record<Topology, TopologyServers> = {
    physical: {
        topology: 'physical',
        clusterName: PHYSICAL_CLUSTER_NAME,
        sharedServerName: PRIMARY_SERVER.name,
        otherServerNames: PHYSICAL_OTHER_SERVERS,
    },
    logical: {
        topology: 'logical',
        clusterName: LOGICAL_CLUSTER_NAME,
        sharedServerName: LOGICAL_NODE1.name,
        otherServerNames: [LOGICAL_NODE2.name],
    },
    spock: {
        topology: 'spock',
        clusterName: SPOCK_CLUSTER_NAME,
        sharedServerName: SPOCK_NODE1.name,
        otherServerNames: [SPOCK_NODE2.name, SPOCK_NODE3.name],
    },
};

/**
 * Resolve the selected topology from the `E2E_TOPOLOGY` environment
 * variable. Defaults to `physical` when unset or empty so a bare
 * `npx playwright test` keeps working. Any other value is a configuration
 * error and fails loudly rather than silently falling back.
 */
export function resolveTopology(): Topology {
    const raw = (process.env.E2E_TOPOLOGY ?? '').trim().toLowerCase();
    if (raw === '') {
        return 'physical';
    }
    if (raw === 'physical' || raw === 'logical' || raw === 'spock') {
        return raw;
    }
    throw new Error(
        `Invalid E2E_TOPOLOGY value "${process.env.E2E_TOPOLOGY}". ` +
        'Expected one of "physical", "logical" or "spock" (or unset for ' +
        'the "physical" default). The suite runs against exactly one ' +
        'topology per invocation; see playwright.config.ts.',
    );
}

/** Resolve the fixture for the topology selected by `E2E_TOPOLOGY`. */
export function getTopologyServers(): TopologyServers {
    return TOPOLOGY_SERVERS[resolveTopology()];
}

/**
 * Find the connection this topology's setup spec registers as the
 * "shared"/representative server, by EXACT name match. See the module
 * doc comment for why an exact match (not a loose pattern) is required.
 */
export function findSharedConnection(
    connections: readonly ConnectionResponse[],
    servers: TopologyServers,
): ConnectionResponse {
    const found = connections.find(
        (c) => c.name === servers.sharedServerName,
    );
    if (!found) {
        throw new Error(
            `No connection named "${servers.sharedServerName}" found for ` +
            `the ${servers.topology} topology. This spec expects ` +
            `"${servers.clusterName}" and its nodes to already be ` +
            `registered by that topology's setup spec. Available: ` +
            `${connections.map((c) => c.name).join(', ') || '(none)'}`,
        );
    }
    return found;
}
