/*-------------------------------------------------------------------------
 *
 * pgEdge AI DBA Workbench
 *
 * Copyright (c) 2025 - 2026, pgEdge, Inc.
 * This software is released under The PostgreSQL License
 *
 *-------------------------------------------------------------------------
 */

import type { EChartsOption } from 'echarts';

import type { ChartData, ChartValueUnit } from '../types';
import {
    buildTooltip,
    buildLegend,
    buildGrid,
    buildXAxis,
    buildYAxis,
    buildDataZoom,
    buildSeriesData,
    buildFilledMarkArea,
} from './common';

/** The unit each series of a line chart is measured in, in order. */
function lineSeriesUnits(
    data: ChartData,
    valueUnit?: ChartValueUnit,
): ChartValueUnit[] {
    return data.series.map((s) => s.valueUnit ?? valueUnit ?? 'count');
}

/**
 * The units a line chart draws a value axis for, in axis order: one per
 * distinct series unit, or the chart's own unit when it has no series.
 */
export function lineAxisUnits(
    data: ChartData,
    valueUnit?: ChartValueUnit,
): ChartValueUnit[] {
    const units = lineSeriesUnits(data, valueUnit);
    return units.length > 0
        ? Array.from(new Set(units))
        : [valueUnit ?? 'count'];
}

/** Pixels between value axes on the same side of a line chart. */
const MULTI_AXIS_OFFSET = 60;

export function buildLineOptions(
    data: ChartData,
    options: {
        stacked?: boolean;
        smooth?: boolean;
        areaFill?: boolean;
        showMarkers?: boolean;
        markerSymbol?: string;
        enableZoom?: boolean;
        showLegend?: boolean;
        showTooltip?: boolean;
        valueUnit?: ChartValueUnit;
        /** Names of series hidden from the legend. */
        hiddenSeries?: readonly string[];
    }
): EChartsOption {
    /*
     * Stretches the server carried forward from an earlier observation
     * are shaded once for the whole chart rather than once per series,
     * so overlapping bands cannot compound; the band therefore hangs
     * off the first series.
     */
    const markArea = buildFilledMarkArea(data.categories, data.series);

    /*
     * Each series is measured in its own unit when it names one, else
     * in the chart's. Series sharing a unit share a value axis, so a
     * chart plotting bytes per second beside records per second gets
     * an axis for each rather than labelling records as bytes.
     */
    const seriesUnits = lineSeriesUnits(data, options.valueUnit);
    const axisUnits = lineAxisUnits(data, options.valueUnit);
    const axisIndexOf = (idx: number) => axisUnits.indexOf(seriesUnits[idx]);
    const multiAxis = axisUnits.length > 1;

    // A line fills from the zero baseline when it is stacked or carries
    // an area fill, so the value axis is zero-anchored in either case; a
    // plain line keeps its tight degenerate window.
    const zeroAnchored = Boolean(options.stacked || options.areaFill);
    // Each axis ranges over the series still shown, so it rescales as
    // series are hidden from the legend, as ECharts' own range does.
    const hidden = new Set(options.hiddenSeries);
    const valueAxes = axisUnits.map((unit, axisIdx) => {
        const axis = buildYAxis(
            data.series
                .filter((s, idx) =>
                    axisIndexOf(idx) === axisIdx && !hidden.has(s.name))
                .map((s) => s.data),
            options.stacked,
            zeroAnchored,
            unit,
        );
        // Axes alternate sides, each further pair pushed outwards.
        return multiAxis
            ? {
                ...axis,
                position: axisIdx % 2 === 0 ? 'left' : 'right',
                offset: Math.floor(axisIdx / 2) * MULTI_AXIS_OFFSET,
                // Grid lines from every axis would not line up.
                splitLine: { show: axisIdx === 0 },
            }
            : axis;
    });

    const series = data.series.map((s, idx) => ({
        type: 'line' as const,
        name: s.name,
        data: buildSeriesData(s.data, s.filled),
        smooth: options.smooth ?? false,
        // ECharts stacks by this key whatever the axis, so series on
        // different unit axes stack separately.
        stack: options.stacked
            ? (multiAxis ? `total-${seriesUnits[idx]}` : 'total')
            : undefined,
        areaStyle: options.areaFill ? {} : undefined,
        symbol: options.showMarkers
            ? (options.markerSymbol ?? 'circle')
            : 'none',
        symbolSize: options.showMarkers ? 8 : 0,
        markArea: idx === 0 ? markArea : undefined,
        yAxisIndex: multiAxis ? axisIndexOf(idx) : undefined,
    }));

    return {
        tooltip: buildTooltip(
            options.showTooltip ?? true,
            options.valueUnit,
            seriesUnits,
        ),
        legend: buildLegend(options.showLegend ?? true),
        grid: buildGrid(),
        xAxis: buildXAxis(data.categories),
        yAxis: multiAxis ? valueAxes : valueAxes[0],
        dataZoom: buildDataZoom(options.enableZoom ?? false),
        series,
    };
}
