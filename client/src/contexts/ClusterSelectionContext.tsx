/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */
import type React from 'react';
import { createContext, useState, useCallback, useEffect, useRef, useMemo } from 'react';
import { useAuth } from './useAuth';
import { useClusterData } from './useClusterData';
import type { ClusterServer, ClusterEntry } from './ClusterDataContext';
import { apiPost, apiGet, apiDelete } from '../utils/apiClient';
import { logger } from '../utils/logger';
import { findRefreshedCluster } from '../utils/clusterHelpers';

export type SelectionType = 'server' | 'cluster' | 'estate' | null;

export interface CurrentConnection {
    connection_id: number;
    [key: string]: unknown;
}

export interface ClusterSelectionContextValue {
    selectedServer: ClusterServer | null;
    selectedCluster: ClusterEntry | null;
    selectionType: SelectionType;
    currentConnection: CurrentConnection | null;
    selectServer: (server: ClusterServer) => Promise<void>;
    selectCluster: (cluster: ClusterEntry) => void;
    selectEstate: () => void;
    clearSelection: () => Promise<void>;
}

interface ClusterSelectionProviderProps {
    children: React.ReactNode;
}

const ClusterSelectionContext = createContext<ClusterSelectionContextValue | null>(null);

export const ClusterSelectionProvider = ({ children }: ClusterSelectionProviderProps): React.ReactElement => {
    const { user } = useAuth();
    const { clusterData } = useClusterData();
    const [selectedServer, setSelectedServer] = useState<ClusterServer | null>(null);
    const [selectedCluster, setSelectedCluster] = useState<ClusterEntry | null>(null);
    const [selectionType, setSelectionType] = useState<SelectionType>(null);
    const [currentConnection, setCurrentConnection] = useState<CurrentConnection | null>(null);

    /**
     * Select a server and set it as the current connection
     */
    const selectServer = useCallback(async (server: ClusterServer): Promise<void> => {
        if (!user || !server) {return;}

        setSelectedServer(server);
        setSelectedCluster(null);
        setSelectionType('server');

        try {
            const data = await apiPost<CurrentConnection>(
                '/api/v1/connections/current',
                { connection_id: server.id },
            );
            setCurrentConnection(data);
        } catch (err) {
            logger.error('Error setting current connection:', err);
        }
    }, [user]);

    /**
     * Select a cluster (all servers in the cluster)
     */
    const selectCluster = useCallback((cluster: ClusterEntry): void => {
        setSelectedCluster(cluster);
        setSelectedServer(null);
        setCurrentConnection(null);
        setSelectionType('cluster');
    }, []);

    /**
     * Select the entire estate (all servers across all groups)
     */
    const selectEstate = useCallback((): void => {
        setSelectedServer(null);
        setSelectedCluster(null);
        setCurrentConnection(null);
        setSelectionType('estate');
    }, []);

    /**
     * Clear the current selection
     */
    const clearSelection = useCallback(async (): Promise<void> => {
        if (!user) {return;}

        setSelectedServer(null);
        setSelectedCluster(null);
        setSelectionType(null);

        try {
            await apiDelete('/api/v1/connections/current');
            setCurrentConnection(null);
        } catch (err) {
            logger.error('Error clearing current connection:', err);
        }
    }, [user]);

    // Refs for reading current selection without adding as
    // effect dependencies.
    const selectedClusterRef = useRef(selectedCluster);
    const selectedServerRef = useRef(selectedServer);
    const selectionTypeRef = useRef(selectionType);
    selectedClusterRef.current = selectedCluster;
    selectedServerRef.current = selectedServer;
    selectionTypeRef.current = selectionType;
    // The restore reads the hierarchy after its request returns, so a
    // refresh that lands meanwhile is not lost.
    const clusterDataRef = useRef(clusterData);
    clusterDataRef.current = clusterData;

    // Whether this login's selection has been restored from the
    // server's current connection; see fetchCurrentConnection.
    const restoreStartedRef = useRef(false);

    /**
     * Restore the selection from the server's current connection on
     * initial load. It runs once per login, not on every cluster data
     * refresh, and never replaces a selection the user has made since:
     * choosing a cluster or the estate leaves the current connection
     * set, so restoring it on a refresh would select that server again
     * (issue #957).
     */
    const fetchCurrentConnection = useCallback(async (): Promise<void> => {
        if (!user) {return;}

        try {
            const data = await apiGet<CurrentConnection>('/api/v1/connections/current');
            if (selectionTypeRef.current !== null) {return;}
            setCurrentConnection(data);
            // Find and set the selected server from cluster data
            for (const group of clusterDataRef.current) {
                for (const cluster of group.clusters || []) {
                    const server = cluster.servers?.find(s => s.id === data.connection_id);
                    if (server) {
                        setSelectedServer(server);
                        setSelectionType('server');
                        return;
                    }
                }
            }
        } catch {
            // Ignore errors - current connection might not be set
        }
    }, [user]);

    // Clear selection when user logs out
    useEffect(() => {
        if (!user) {
            setSelectedServer(null);
            setSelectedCluster(null);
            setSelectionType(null);
            setCurrentConnection(null);
            restoreStartedRef.current = false;
        }
    }, [user]);

    // Restore the current connection once cluster data has loaded
    useEffect(() => {
        if (user && clusterData.length > 0 && !restoreStartedRef.current) {
            restoreStartedRef.current = true;
            void fetchCurrentConnection();
        }
    }, [user, clusterData, fetchCurrentConnection]);

    // Re-sync selected cluster and server with fresh clusterData
    // references when cluster data refreshes (e.g. after rename).
    useEffect(() => {
        if (clusterData.length === 0) {return;}

        const curCluster = selectedClusterRef.current;
        const curServer = selectedServerRef.current;
        const curType = selectionTypeRef.current;

        if (curCluster && curType === 'cluster') {
            // An auto-detected cluster's topology ID, and after a
            // switchover its database row, can change between refreshes.
            // Issue #809.
            const fresh = findRefreshedCluster(curCluster, clusterData);
            if (fresh && fresh !== curCluster) {
                setSelectedCluster(fresh);
                return;
            }
        }

        if (curServer && curType === 'server') {
            for (const group of clusterData) {
                for (const cluster of group.clusters || []) {
                    const findServer = (
                        servers: ClusterServer[],
                    ): ClusterServer | undefined => {
                        for (const s of servers) {
                            if (s.id === curServer.id) {return s;}
                            if (s.children) {
                                const found = findServer(s.children);
                                if (found) {return found;}
                            }
                        }
                        return undefined;
                    };
                    const fresh = findServer(cluster.servers || []);
                    if (fresh && fresh !== curServer) {
                        setSelectedServer(fresh);
                        return;
                    }
                }
            }
        }
    }, [clusterData]);

    const value: ClusterSelectionContextValue = useMemo(() => ({
        // Selection state
        selectedServer,
        selectedCluster,
        selectionType,
        currentConnection,
        // Selection functions
        selectServer,
        selectCluster,
        selectEstate,
        clearSelection,
    }), [
        selectedServer,
        selectedCluster,
        selectionType,
        currentConnection,
        selectServer,
        selectCluster,
        selectEstate,
        clearSelection,
    ]);

    return (
        <ClusterSelectionContext.Provider value={value}>
            {children}
        </ClusterSelectionContext.Provider>
    );
};

export default ClusterSelectionContext;
