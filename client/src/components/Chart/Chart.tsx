/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import Typography from '@mui/material/Typography';
import * as echarts from 'echarts/core';
import type { EChartsType } from 'echarts/core';
import type { EChartsOption } from 'echarts';
import { LineChart, BarChart, PieChart } from 'echarts/charts';
import {
    TitleComponent,
    TooltipComponent,
    LegendComponent,
    GridComponent,
    DataZoomComponent,
} from 'echarts/components';
import { CanvasRenderer } from 'echarts/renderers';
import ReactEChartsCore from 'echarts-for-react/lib/core';

import useTheme from '@mui/material/styles/useTheme';
import type { ChartProps, ChartData } from './types';
import { ChartAnalysisDialog } from '../ChartAnalysisDialog';
import { CHART_CONTAINER_SX, CHART_PAPER_SX, CHART_TITLE_SX } from './styles';
import { logger } from '../../utils/logger';
import { useEChartsTheme } from './ChartThemeBridge';
import { exportChartAsPng } from './utils/exportPng';
import { getMarkerSymbol } from './utils/markers';
import { normalizeChartData } from './utils/dataTransform';
import { buildLineOptions, lineSeriesUnits } from './options/line';
import { buildBarOptions } from './options/bar';
import { buildPieOptions } from './options/pie';
import { ChartToolbar } from './ChartToolbar';
import { hasCachedAnalysis } from '../../hooks/useChartAnalysis';


echarts.use([
    LineChart,
    BarChart,
    PieChart,
    TitleComponent,
    TooltipComponent,
    LegendComponent,
    GridComponent,
    DataZoomComponent,
    CanvasRenderer,
]);

function deepMerge(target: Record<string, unknown>, source: Record<string, unknown>): Record<string, unknown> {
    const result = { ...target };
    for (const key of Object.keys(source)) {
        if (
            source[key] &&
            typeof source[key] === 'object' &&
            !Array.isArray(source[key])
        ) {
            result[key] = deepMerge(
                (result[key] as Record<string, unknown>) || {},
                source[key] as Record<string, unknown>
            );
        } else {
            result[key] = source[key];
        }
    }
    return result;
}

/**
 * The chart instance, or null once it has been disposed. A remount (see
 * the value-unit key in Chart) disposes the old instance before the new
 * one is ready, so the ref can briefly hold a disposed instance.
 */
function liveChart(chart: EChartsType | null): EChartsType | null {
    return chart && !chart.isDisposed() ? chart : null;
}

export function Chart(props: ChartProps) {
    const {
        data,
        width,
        height,
        title,
        showLegend,
        showTooltip,
        showToolbar = true,
        showMarkers,
        markerShape,
        enableZoom,
        enableExport = true,
        exportFilename = 'chart',
        liveUpdate,
        updateInterval = 5000,
        onDataRefresh,
        colorPalette,
        echartsOptions,
        onChartReady,
        onChartClick,
        analysisContext,
    } = props;

    const chartRef = useRef<EChartsType | null>(null);
    const [liveData, setLiveData] = useState<ChartData | null>(null);
    const [analysisOpen, setAnalysisOpen] = useState(false);

    const theme = useTheme();
    const isDark = theme.palette.mode === 'dark';

    const echartsTheme = useEChartsTheme();
    echarts.registerTheme('pgedge', echartsTheme);

    const activeData = liveData ?? data;
    const normalizedData = useMemo(
        () => normalizeChartData(activeData),
        [activeData]
    );

    /*
     * ECharts merges each new option into the last, keeping axes, axis
     * ranges and series slots the new option leaves out. A chart whose
     * value units change (its own, or a line series' unit or position)
     * would therefore keep stale byte ranges or axes, or format a
     * tooltip in another series' unit. Keying the chart on those units
     * remounts it only when they change; ordinary data updates merge.
     */
    const chartValueUnit = props.type === 'line' || props.type === 'bar'
        ? props.valueUnit
        : undefined;
    const valueUnitKey = useMemo(
        () => [
            props.type,
            chartValueUnit ?? '',
            ...(props.type === 'line'
                ? lineSeriesUnits(normalizedData, chartValueUnit)
                : []),
        ].join(':'),
        [props.type, normalizedData, chartValueUnit],
    );

    const baseOptions = useMemo(() => {
        switch (props.type) {
            case 'line': {
                const markerSymbol =
                    showMarkers && markerShape
                        ? getMarkerSymbol(markerShape)
                        : undefined;
                return buildLineOptions(normalizedData, {
                    stacked: props.stacked,
                    smooth: props.smooth,
                    areaFill: props.areaFill,
                    valueUnit: props.valueUnit,
                    showMarkers,
                    markerSymbol,
                    enableZoom,
                    showLegend,
                    showTooltip,
                });
            }
            case 'bar':
                return buildBarOptions(normalizedData, {
                    stacked: props.stacked,
                    horizontal: props.horizontal,
                    valueUnit: props.valueUnit,
                    enableZoom,
                    showLegend,
                    showTooltip,
                });
            case 'pie':
            case 'donut':
                return buildPieOptions(normalizedData, {
                    isDonut: props.type === 'donut',
                    showPercentage: props.showPercentage,
                    showLegend,
                    showTooltip,
                });
            default:
                return {};
        }
    }, [normalizedData, props, showMarkers, markerShape, enableZoom, showLegend, showTooltip]);

    /* Inject theme-derived axis label, legend, and tooltip styles into
       the built options. ECharts applies the registered theme first, but
       any option object provided to the chart instance *replaces* the
       corresponding theme object entirely. When buildXAxis/buildYAxis
       set axisLabel with a formatter but no color, the theme color is
       lost. By merging the theme defaults here (before the caller's
       echartsOptions override), every axis label, legend, and tooltip
       inherits the correct palette colors automatically. */
    const themedOptions = useMemo(() => {
        const options = { ...baseOptions };

        const axisLabelDefaults = {
            color: echartsTheme.xAxis?.axisLabel?.color,
            fontSize: echartsTheme.xAxis?.axisLabel?.fontSize,
        };

        const withAxisDefaults = <T extends { axisLabel?: unknown }>(axis: T): T => {
            if (!axis.axisLabel || typeof axis.axisLabel !== 'object') {
                return axis;
            }
            return {
                ...axis,
                axisLabel: { ...axisLabelDefaults, ...(axis.axisLabel as Record<string, unknown>) },
            } as T;
        };

        if (options.xAxis && typeof options.xAxis === 'object') {
            options.xAxis = Array.isArray(options.xAxis)
                ? options.xAxis.map((axis) => withAxisDefaults(axis))
                : withAxisDefaults(options.xAxis);
        }

        if (options.yAxis && typeof options.yAxis === 'object') {
            options.yAxis = Array.isArray(options.yAxis)
                ? options.yAxis.map((axis) => withAxisDefaults(axis))
                : withAxisDefaults(options.yAxis);
        }

        if (options.legend && typeof options.legend === 'object') {
            const legend = { ...(options.legend as Record<string, unknown>) };
            const themeTextStyle = echartsTheme.legend?.textStyle ?? {};
            if (legend.textStyle && typeof legend.textStyle === 'object') {
                legend.textStyle = { ...themeTextStyle, ...(legend.textStyle as Record<string, unknown>) };
            } else if (!legend.textStyle) {
                legend.textStyle = { ...themeTextStyle };
            }
            options.legend = legend;
        }

        if (options.tooltip && typeof options.tooltip === 'object') {
            const tooltip = { ...(options.tooltip as Record<string, unknown>) };
            const themeTooltip = echartsTheme.tooltip ?? {};
            if (!tooltip.backgroundColor) {
                tooltip.backgroundColor = themeTooltip.backgroundColor;
            }
            if (!tooltip.borderColor) {
                tooltip.borderColor = themeTooltip.borderColor;
            }
            if (tooltip.textStyle && typeof tooltip.textStyle === 'object') {
                tooltip.textStyle = {
                    ...(themeTooltip.textStyle ?? {}),
                    ...(tooltip.textStyle as Record<string, unknown>),
                };
            } else if (!tooltip.textStyle) {
                tooltip.textStyle = { ...(themeTooltip.textStyle ?? {}) };
            }
            options.tooltip = tooltip;
        }

        /* Allow the initial render to animate (ECharts default) but
           make all subsequent data updates instant. */
        options.animationDurationUpdate = 0;

        return options;
    }, [baseOptions, echartsTheme]);

    const mergedOptions = useMemo(() => {
        let options = themedOptions;
        if (colorPalette) {
            options = { ...options, color: colorPalette };
        }
        if (echartsOptions) {
            options = deepMerge(
                options as Record<string, unknown>,
                echartsOptions as Record<string, unknown>,
            ) as EChartsOption;
        }
        return options;
    }, [themedOptions, colorPalette, echartsOptions]);

    /* Shared callback that fetches fresh chart data and updates
       local state. Used by both the periodic timer and the manual
       refresh toolbar button. */
    const refreshData = useCallback(() => {
        if (!onDataRefresh) {
            return;
        }
        onDataRefresh()
            .then((refreshed) => {
                setLiveData(refreshed);
            })
            .catch((err: unknown) => {
                logger.error('Chart refresh failed:', err);
            });
    }, [onDataRefresh]);

    useEffect(() => {
        if (!liveUpdate || !onDataRefresh) {
            return;
        }

        const id = setInterval(refreshData, updateInterval);

        return () => { clearInterval(id); };
    }, [liveUpdate, onDataRefresh, updateInterval, refreshData]);

    /*
     * Tooltips are appended to <body> at fixed page coordinates (#48),
     * so scrolling the dashboard moves the chart out from under the
     * pointer without ECharts seeing a mouseout, and the tooltip would
     * stay on screen. Hide it on any scroll; capturing on the document
     * catches scrolls of inner containers, which do not bubble (#882).
     */
    useEffect(() => {
        const hideTooltip = () => {
            liveChart(chartRef.current)?.dispatchAction({ type: 'hideTip' });
        };
        document.addEventListener('scroll', hideTooltip, {
            capture: true,
            passive: true,
        });
        return () => {
            document.removeEventListener('scroll', hideTooltip, {
                capture: true,
            });
        };
    }, []);

    const handleChartReady = useCallback(
        (instance: EChartsType) => {
            chartRef.current = instance;
            onChartReady?.(instance);
        },
        [onChartReady]
    );

    const handleExport = useCallback(() => {
        const chart = liveChart(chartRef.current);
        if (chart) {
            exportChartAsPng(chart, exportFilename);
        }
    }, [exportFilename]);

    const handleAnalyze = useCallback(() => { setAnalysisOpen(true); }, []);
    const handleAnalysisClose = useCallback(() => { setAnalysisOpen(false); }, []);

    const chartEvents = useMemo((): Record<string, (...args: unknown[]) => void> => {
        if (!onChartClick) {
            return {};
        }
        return { click: onChartClick };
    }, [onChartClick]);

    const isCached = analysisContext ? hasCachedAnalysis(
        analysisContext.metricDescription,
        analysisContext.connectionId,
        analysisContext.databaseName,
        analysisContext.timeRange,
    ) : false;

    return (
        <Paper sx={CHART_PAPER_SX} elevation={1}>
            <Box sx={CHART_CONTAINER_SX}>
                {title && (
                    <Typography sx={CHART_TITLE_SX}>{title}</Typography>
                )}
                {showToolbar && (
                    <ChartToolbar
                        cached={isCached}
                        showAnalyze={!!analysisContext}
                        showExport={enableExport}
                        showRefresh={liveUpdate}
                        onAnalyze={handleAnalyze}
                        onExport={handleExport}
                        onRefresh={refreshData}
                    />
                )}
                <ReactEChartsCore
                    key={valueUnitKey}
                    echarts={echarts}
                    option={mergedOptions}
                    theme="pgedge"
                    notMerge={false}
                    lazyUpdate={true}
                    style={{
                        width: width ?? '100%',
                        height: height ?? 400,
                    }}
                    onChartReady={handleChartReady}
                    onEvents={chartEvents}
                />
            </Box>
            {analysisContext && (
                <ChartAnalysisDialog
                    open={analysisOpen}
                    onClose={handleAnalysisClose}
                    isDark={isDark}
                    analysisContext={analysisContext}
                    chartData={activeData}
                />
            )}
        </Paper>
    );
}
