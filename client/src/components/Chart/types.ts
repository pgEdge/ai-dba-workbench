/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

/**
 * One chart series. A null entry marks a bucket with no value and is
 * drawn as a gap in line charts (and as an empty slot in bar charts)
 * rather than as zero.
 */
export interface ChartDataSeries {
    name: string;
    /** A `null` entry is a gap: ECharts breaks the line or omits the bar. */
    data: (number | null)[];
    /**
     * Parallel to `data`: true where the value is the last observation
     * carried forward by the server rather than a sample collected in
     * that bucket. Carried-forward stretches are drawn distinctly from
     * observed ones (hollow markers, a shaded band and a tooltip note)
     * so a synthesised plateau cannot be mistaken for a measured one.
     * Omit it for data that has no such notion.
     */
    filled?: boolean[];
    /**
     * What this series measures, overriding the chart's `valueUnit`. A
     * line chart whose series carry different units draws one value
     * axis per unit (the first on the left, the second on the right)
     * and formats each series' tooltip value in its own unit. Bar
     * charts ignore it.
     */
    valueUnit?: ChartValueUnit;
}

export interface ChartData {
    categories?: string[];
    series: ChartDataSeries[];
}

/**
 * What the values of a line or bar chart measure, which decides how the
 * value axis ticks and the tooltip are labelled. 'count' (the default)
 * abbreviates in powers of 1000 (K, M, B). 'bytes' and 'bytesPerSecond'
 * use the same 1024-based units as `formatBytes` (KB, MB, GB, TB), so a
 * chart agrees with the KPI tile beside it; the rate also carries '/s'.
 */
export type ChartValueUnit = 'count' | 'bytes' | 'bytesPerSecond';

export interface ChartAnalysisContext {
    metricDescription: string;
    connectionId?: number;
    connectionName?: string;
    databaseName?: string;
    timeRange?: string;
}

export interface BaseChartProps {
    data: ChartData;
    width?: string | number;
    height?: string | number;
    title?: string;
    showLegend?: boolean;
    showTooltip?: boolean;
    showToolbar?: boolean;
    showMarkers?: boolean;
    markerShape?: 'circle' | 'square' | 'triangle' | 'diamond';
    enableZoom?: boolean;
    enableExport?: boolean;
    exportFilename?: string;
    liveUpdate?: boolean;
    updateInterval?: number;
    onDataRefresh?: () => Promise<ChartData>;
    colorPalette?: string[];
    echartsOptions?: object;
    onChartReady?: (chart: unknown) => void;
    onChartClick?: (params: unknown) => void;
    analysisContext?: ChartAnalysisContext;
}

export interface LineChartProps extends BaseChartProps {
    type: 'line';
    stacked?: boolean;
    smooth?: boolean;
    areaFill?: boolean;
    valueUnit?: ChartValueUnit;
}

export interface BarChartProps extends BaseChartProps {
    type: 'bar';
    stacked?: boolean;
    horizontal?: boolean;
    valueUnit?: ChartValueUnit;
}

export interface PieChartProps extends BaseChartProps {
    type: 'pie' | 'donut';
    showPercentage?: boolean;
}

export type ChartProps = LineChartProps | BarChartProps | PieChartProps;
