/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench - ClusterSelectionContext Tests
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import type React from 'react';
import { renderHook, waitFor, act } from '@testing-library/react';
import { vi, describe, it, expect, beforeEach, afterEach } from 'vitest';
import { ClusterSelectionProvider } from '../ClusterSelectionContext';
import { useClusterSelection } from '../useClusterSelection';
import type { ClusterGroup, ClusterServer, ClusterEntry } from '../ClusterDataContext';

vi.mock('../../utils/apiClient', () => ({
    apiGet: vi.fn(),
    apiPost: vi.fn(),
    apiDelete: vi.fn(),
}));

vi.mock('../../utils/logger', () => ({
    logger: {
        error: vi.fn(),
        warn: vi.fn(),
        info: vi.fn(),
        debug: vi.fn(),
    },
}));

// Control user + clusterData from the test.
let mockUser: { username: string } | null = { username: 'testuser' };
let mockClusterData: ClusterGroup[] = [];
vi.mock('../useAuth', () => ({
    useAuth: () => ({ user: mockUser }),
}));
vi.mock('../useClusterData', () => ({
    useClusterData: () => ({ clusterData: mockClusterData }),
}));

import { apiGet, apiPost, apiDelete } from '../../utils/apiClient';
const mockApiGet = apiGet as unknown as ReturnType<typeof vi.fn>;
const mockApiPost = apiPost as unknown as ReturnType<typeof vi.fn>;
const mockApiDelete = apiDelete as unknown as ReturnType<typeof vi.fn>;

const server1: ClusterServer = { id: 1, name: 'pg-1', status: 'online' };
const server2: ClusterServer = { id: 2, name: 'pg-2', status: 'online' };
const cluster1: ClusterEntry = {
    id: 'cluster-1',
    name: 'us-east',
    servers: [server1, server2],
};
const baseData: ClusterGroup[] = [
    { id: 'group-1', name: 'prod', clusters: [cluster1] },
];

describe('ClusterSelectionContext', () => {
    const wrapper = ({ children }: { children: React.ReactNode }) => (
        <ClusterSelectionProvider>{children}</ClusterSelectionProvider>
    );

    beforeEach(() => {
        vi.clearAllMocks();
        mockUser = { username: 'testuser' };
        mockClusterData = [];
        mockApiGet.mockRejectedValue(new Error('no current connection'));
        mockApiPost.mockResolvedValue({ connection_id: 0 });
        mockApiDelete.mockResolvedValue({});
    });

    afterEach(() => {
        vi.restoreAllMocks();
    });

    describe('default state', () => {
        it('starts with no selection', () => {
            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            expect(result.current.selectedServer).toBeNull();
            expect(result.current.selectedCluster).toBeNull();
            expect(result.current.selectionType).toBeNull();
            expect(result.current.currentConnection).toBeNull();
        });

        it('provides all expected properties', () => {
            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            expect(result.current).toHaveProperty('selectedServer');
            expect(result.current).toHaveProperty('selectedCluster');
            expect(result.current).toHaveProperty('selectionType');
            expect(result.current).toHaveProperty('currentConnection');
            expect(result.current).toHaveProperty('selectServer');
            expect(result.current).toHaveProperty('selectCluster');
            expect(result.current).toHaveProperty('selectEstate');
            expect(result.current).toHaveProperty('clearSelection');
        });
    });

    describe('selectServer', () => {
        it('sets selectedServer and posts to /connections/current', async () => {
            mockApiPost.mockResolvedValueOnce({ connection_id: 1 });

            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            await act(async () => {
                await result.current.selectServer(server1);
            });

            expect(result.current.selectedServer).toEqual(server1);
            expect(result.current.selectedCluster).toBeNull();
            expect(result.current.selectionType).toBe('server');
            expect(mockApiPost).toHaveBeenCalledWith(
                '/api/v1/connections/current',
                { connection_id: 1 },
            );
            expect(result.current.currentConnection).toEqual({ connection_id: 1 });
        });

        it('logs but does not throw when POST fails', async () => {
            mockApiPost.mockRejectedValueOnce(new Error('boom'));

            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            await act(async () => {
                await result.current.selectServer(server1);
            });

            expect(result.current.selectedServer).toEqual(server1);
        });

        it('is a no-op when user is null', async () => {
            mockUser = null;

            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            await act(async () => {
                await result.current.selectServer(server1);
            });

            expect(mockApiPost).not.toHaveBeenCalled();
            expect(result.current.selectedServer).toBeNull();
        });
    });

    describe('selectCluster', () => {
        it('sets selectedCluster and clears others', () => {
            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            act(() => {
                result.current.selectCluster(cluster1);
            });

            expect(result.current.selectedCluster).toEqual(cluster1);
            expect(result.current.selectedServer).toBeNull();
            expect(result.current.currentConnection).toBeNull();
            expect(result.current.selectionType).toBe('cluster');
        });
    });

    describe('selectEstate', () => {
        it('clears selection and sets type to estate', () => {
            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            act(() => {
                result.current.selectEstate();
            });

            expect(result.current.selectedCluster).toBeNull();
            expect(result.current.selectedServer).toBeNull();
            expect(result.current.selectionType).toBe('estate');
        });
    });

    describe('clearSelection', () => {
        it('clears state and calls DELETE', async () => {
            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            act(() => {
                result.current.selectCluster(cluster1);
            });

            await act(async () => {
                await result.current.clearSelection();
            });

            expect(result.current.selectedCluster).toBeNull();
            expect(result.current.selectedServer).toBeNull();
            expect(result.current.selectionType).toBeNull();
            expect(mockApiDelete).toHaveBeenCalledWith('/api/v1/connections/current');
        });

        it('logs on DELETE failure but still clears local state', async () => {
            mockApiDelete.mockRejectedValueOnce(new Error('boom'));

            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            await act(async () => {
                await result.current.clearSelection();
            });

            expect(result.current.selectionType).toBeNull();
        });

        it('is a no-op when user is null', async () => {
            mockUser = null;
            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            await act(async () => {
                await result.current.clearSelection();
            });

            expect(mockApiDelete).not.toHaveBeenCalled();
        });
    });

    describe('fetchCurrentConnection (cluster data effect)', () => {
        it('syncs selectedServer based on current connection', async () => {
            mockApiGet.mockResolvedValueOnce({ connection_id: 1 });
            mockClusterData = baseData;

            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            await waitFor(() => {
                expect(result.current.selectedServer?.id).toBe(1);
            });

            expect(result.current.selectionType).toBe('server');
            expect(result.current.currentConnection).toEqual({ connection_id: 1 });
        });

        it('silently ignores errors from /connections/current', async () => {
            mockApiGet.mockRejectedValueOnce(new Error('no current'));
            mockClusterData = baseData;

            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            // Wait for the effect to call the API, then verify state remains null.
            await waitFor(() => { expect(mockApiGet).toHaveBeenCalled(); });
            expect(result.current.selectedServer).toBeNull();
        });

        // A refresh that changes only alert counts replaces clusterData
        // (issue #957), and must not select the server again.
        it('keeps the estate selected when cluster data refreshes', async () => {
            mockApiGet.mockResolvedValue({ connection_id: 1 });
            mockClusterData = baseData;

            const { result, rerender } = renderHook(() => useClusterSelection(), { wrapper });

            await waitFor(() => {
                expect(result.current.selectedServer?.id).toBe(1);
            });

            act(() => {
                result.current.selectEstate();
            });

            mockClusterData = [{
                id: 'group-1',
                name: 'prod',
                clusters: [{
                    ...cluster1,
                    servers: [{ ...server1, active_alert_count: 2 }, server2],
                }],
            }];
            rerender();

            expect(mockApiGet).toHaveBeenCalledTimes(1);
            expect(result.current.selectionType).toBe('estate');
            expect(result.current.selectedServer).toBeNull();
        });

        it('does not override a selection made while the restore is pending', async () => {
            let resolveCurrent: (value: unknown) => void = () => {};
            mockApiGet.mockReturnValueOnce(new Promise(resolve => { resolveCurrent = resolve; }));
            mockClusterData = baseData;

            const { result } = renderHook(() => useClusterSelection(), { wrapper });

            await waitFor(() => { expect(mockApiGet).toHaveBeenCalled(); });
            act(() => {
                result.current.selectCluster(cluster1);
            });
            await act(async () => {
                resolveCurrent({ connection_id: 1 });
                await Promise.resolve();
            });

            expect(result.current.selectionType).toBe('cluster');
            expect(result.current.selectedServer).toBeNull();
            expect(result.current.currentConnection).toBeNull();
        });

        it('restores the server from cluster data refreshed while the restore is pending', async () => {
            let resolveCurrent: (value: unknown) => void = () => {};
            mockApiGet.mockReturnValueOnce(new Promise(resolve => { resolveCurrent = resolve; }));
            mockClusterData = baseData;

            const { result, rerender } = renderHook(() => useClusterSelection(), { wrapper });

            await waitFor(() => { expect(mockApiGet).toHaveBeenCalled(); });
            const refreshedServer = { ...server1, status: 'offline' };
            mockClusterData = [{
                id: 'group-1',
                name: 'prod',
                clusters: [{ ...cluster1, servers: [refreshedServer, server2] }],
            }];
            rerender();
            await act(async () => {
                resolveCurrent({ connection_id: 1 });
                await Promise.resolve();
            });

            expect(result.current.selectedServer).toBe(refreshedServer);
        });

        it('restores the selection again after logging back in', async () => {
            mockApiGet.mockResolvedValue({ connection_id: 1 });
            mockClusterData = baseData;

            const { result, rerender } = renderHook(() => useClusterSelection(), { wrapper });
            await waitFor(() => {
                expect(result.current.selectedServer?.id).toBe(1);
            });

            mockUser = null;
            rerender();
            await waitFor(() => { expect(result.current.selectionType).toBeNull(); });

            mockUser = { username: 'testuser' };
            mockClusterData = [...baseData];
            rerender();

            await waitFor(() => {
                expect(result.current.selectedServer?.id).toBe(1);
            });
            expect(mockApiGet).toHaveBeenCalledTimes(2);
        });
    });

    describe('user logout resets selection', () => {
        it('clears selection when user becomes null', async () => {
            const { result, rerender } = renderHook(() => useClusterSelection(), {
                wrapper,
            });

            act(() => {
                result.current.selectCluster(cluster1);
            });

            mockUser = null;
            rerender();

            await waitFor(() => {
                expect(result.current.selectedCluster).toBeNull();
            });

            expect(result.current.selectionType).toBeNull();
        });
    });

    describe('re-syncing on cluster data updates', () => {
        it('updates selectedCluster reference when cluster data refreshes', async () => {
            mockClusterData = baseData;

            const { result, rerender } = renderHook(() => useClusterSelection(), {
                wrapper,
            });

            act(() => {
                result.current.selectCluster(cluster1);
            });

            // Simulate a fresh reference for the same cluster id.
            const refreshedCluster: ClusterEntry = {
                ...cluster1,
                name: 'us-east-refreshed',
            };
            mockClusterData = [
                {
                    id: 'group-1',
                    name: 'prod',
                    clusters: [refreshedCluster],
                },
            ];
            rerender();

            await waitFor(() => {
                expect(result.current.selectedCluster).toBe(refreshedCluster);
            });
        });

        it('follows an auto-detected cluster whose topology ID changes', async () => {
            const autoCluster: ClusterEntry = {
                ...cluster1,
                id: 'server-100',
                db_cluster_id: 42,
            };
            mockClusterData = [
                { id: 'group-1', name: 'prod', clusters: [autoCluster] },
            ];

            const { result, rerender } = renderHook(() => useClusterSelection(), {
                wrapper,
            });

            act(() => {
                result.current.selectCluster(autoCluster);
            });

            // The primary changed, so the topology ID moved but the
            // database row is the same (issue #809).
            const moved: ClusterEntry = {
                ...autoCluster,
                id: 'server-101',
            };
            const otherCluster: ClusterEntry = {
                ...cluster1,
                id: 'server-200',
                db_cluster_id: 7,
            };
            mockClusterData = [
                {
                    id: 'group-1',
                    name: 'prod',
                    clusters: [otherCluster, moved],
                },
            ];
            rerender();

            await waitFor(() => {
                expect(result.current.selectedCluster).toBe(moved);
            });
        });

        it('follows a cluster whose topology ID and row both change', async () => {
            const autoCluster: ClusterEntry = {
                ...cluster1,
                id: 'server-1',
                db_cluster_id: 42,
            };
            mockClusterData = [
                { id: 'group-1', name: 'prod', clusters: [autoCluster] },
            ];

            const { result, rerender } = renderHook(() => useClusterSelection(), {
                wrapper,
            });

            act(() => {
                result.current.selectCluster(autoCluster);
            });

            // A switchover keys the cluster by its new primary, so both
            // the topology ID and the database row move, whilst the
            // servers stay the same (issue #809).
            const switched: ClusterEntry = {
                id: 'server-2',
                name: 'us-east',
                servers: [server2, server1],
                db_cluster_id: 43,
            };
            const unrelated: ClusterEntry = {
                id: 'server-300',
                name: 'other',
                servers: [{ id: 300, name: 'pg-300', status: 'online' }],
                db_cluster_id: 50,
            };
            mockClusterData = [
                {
                    id: 'group-1',
                    name: 'prod',
                    clusters: [unrelated, switched],
                },
            ];
            rerender();

            await waitFor(() => {
                expect(result.current.selectedCluster).toBe(switched);
            });
        });

        it('keeps a cluster selection that has no match in fresh data', async () => {
            mockClusterData = baseData;

            const { result, rerender } = renderHook(() => useClusterSelection(), {
                wrapper,
            });

            act(() => {
                result.current.selectCluster(cluster1);
            });

            mockClusterData = [
                { id: 'group-1', name: 'prod', clusters: [] },
            ];
            rerender();

            await waitFor(() => {
                expect(result.current.selectedCluster).toBe(cluster1);
            });
        });

        it('updates selectedServer reference when cluster data refreshes', async () => {
            mockClusterData = baseData;
            mockApiPost.mockResolvedValue({ connection_id: 1 });

            const { result, rerender } = renderHook(() => useClusterSelection(), {
                wrapper,
            });

            await act(async () => {
                await result.current.selectServer(server1);
            });

            const refreshedServer: ClusterServer = { ...server1, status: 'warning' };
            const refreshedCluster: ClusterEntry = {
                ...cluster1,
                servers: [refreshedServer, server2],
            };
            mockClusterData = [
                { id: 'group-1', name: 'prod', clusters: [refreshedCluster] },
            ];
            rerender();

            await waitFor(() => {
                expect(result.current.selectedServer).toBe(refreshedServer);
            });
        });

        it('finds servers nested inside children', async () => {
            const childServer: ClusterServer = {
                id: 50,
                name: 'replica',
                status: 'online',
            };
            const parentServer: ClusterServer = {
                id: 49,
                name: 'primary',
                status: 'online',
                children: [childServer],
            };
            const nestedCluster: ClusterEntry = {
                id: 'cluster-nested',
                name: 'nested',
                servers: [parentServer],
            };
            mockClusterData = [
                { id: 'group-n', name: 'nested-group', clusters: [nestedCluster] },
            ];
            mockApiPost.mockResolvedValue({ connection_id: 50 });

            const { result, rerender } = renderHook(() => useClusterSelection(), {
                wrapper,
            });

            await act(async () => {
                await result.current.selectServer(childServer);
            });

            const refreshedChild: ClusterServer = {
                ...childServer,
                status: 'warning',
            };
            const refreshedParent: ClusterServer = {
                ...parentServer,
                children: [refreshedChild],
            };
            mockClusterData = [
                {
                    id: 'group-n',
                    name: 'nested-group',
                    clusters: [{ ...nestedCluster, servers: [refreshedParent] }],
                },
            ];
            rerender();

            await waitFor(() => {
                expect(result.current.selectedServer).toBe(refreshedChild);
            });
        });
    });

    describe('hook outside provider', () => {
        it('throws when used outside provider', () => {
            expect(() => {
                renderHook(() => useClusterSelection());
            }).toThrow(
                'useClusterSelection must be used within a ClusterSelectionProvider',
            );
        });
    });
});
