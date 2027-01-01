import { describe, expect, it } from "vitest";

import type { HistorySample, ZScoreStats } from "../api/benchdb";
import {
  deviationText,
  chartTimeExtent,
  distinctUnits,
  effectiveChartMs,
  orderSamplesForChart,
  outlierIndices,
  pointTooltip,
  segmentSpans,
  stepIndices,
  toSeriesPoints,
  toTableRow,
  trendChartData,
  trendYRangeValues,
  windowAnchorDate,
  windowPoints,
  type SeriesPoint,
} from "./transform";

function zs(over: Partial<NonNullable<ZScoreStats>> = {}): ZScoreStats {
  return {
    begins_distribution_change: false,
    fixed_baseline: false,
    is_outlier: false,
    is_step: false,
    residual: 0.1,
    rolling_mean: 1.0,
    rolling_mean_excluding_this_commit: 1.0,
    rolling_stddev: 0.05,
    segment_id: 0,
    ...over,
  };
}

function sample(over: Partial<HistorySample> = {}): HistorySample {
  return {
    benchmark_result_id: "r1",
    commit_hash: "abc1234",
    commit_message: "tune the flux capacitor",
    commit_repository: "https://github.com/benchdb/demo",
    commit_timestamp: "2024-01-07T12:00:00Z",
    data: null,
    hardware_hash: "hw1",
    mean: 1.1,
    result_timestamp: "2024-01-07T13:00:00Z",
    single_value_summary: 1.1,
    single_value_summary_type: "min",
    unit: "s",
    zscorestats: zs(),
    run_tags: {},
    info: {},
    change_annotations: {},
    ...over,
  };
}

describe("toSeriesPoints repetitions", () => {
  const values = Array.from({ length: 5_000 }, (_, i) => (i * 7_919) % 5_000);

  it("draws a selection of many repetitions, with the lowest and the highest", () => {
    const { measurements } = toSeriesPoints([sample({ data: values })])[0]!;
    expect(measurements.length).toBe(200);
    expect(Math.min(...measurements)).toBe(0);
    expect(Math.max(...measurements)).toBe(4_999);
    expect(measurements.filter((value) => value < 2_500).length).toBe(100);
  });

  it("draws fewer for each result of a long series, and every one of a few", () => {
    const long = toSeriesPoints(Array.from({ length: 2_000 }, (_, i) => sample({ data: i === 0 ? values : [3, 1, 2] })));
    expect(long[0]!.measurements.length).toBe(20);
    expect(long[1]!.measurements).toEqual([3, 1, 2]);
  });
});

describe("toSeriesPoints zscore stats", () => {
  it("derives z from residual over stddev and carries the engine fields", () => {
    const [p] = toSeriesPoints([sample({ zscorestats: zs({ residual: 0.2, rolling_stddev: 0.05 }) })]);
    expect(p!.stats.z).toBeCloseTo(4.0);
    expect(p!.stats.rollingMean).toBe(1.0);
    expect(p!.stats.rollingStddev).toBe(0.05);
    expect(p!.stats.segmentId).toBe(0);
    expect(p!.chartMs).toBe(Date.parse("2024-01-07T12:00:00Z"));
  });

  it("nulls z when the engine gives no stats, a null stddev, or a zero stddev", () => {
    expect(toSeriesPoints([sample({ zscorestats: null })])[0]!.stats.z).toBeNull();
    expect(
      toSeriesPoints([sample({ zscorestats: zs({ rolling_stddev: null }) })])[0]!.stats.z,
    ).toBeNull();
    expect(
      toSeriesPoints([sample({ zscorestats: zs({ rolling_stddev: 0 }) })])[0]!.stats.z,
    ).toBeNull();
    expect(
      toSeriesPoints([sample({ zscorestats: zs({ residual: null }) })])[0]!.stats.z,
    ).toBeNull();
  });

  it("preserves raw measurement repetitions for chart overlays", () => {
    const withMeasurements = {
      ...sample({ single_value_summary: 4.4 }),
      data: [1.1, 4.4, 3.3],
    } as HistorySample & { data: number[] };
    const [p] = toSeriesPoints([withMeasurements]);
    expect((p as { measurements?: number[] }).measurements).toEqual([1.1, 4.4, 3.3]);
  });

  it("falls back to the result timestamp for chartMs when commit time is null", () => {
    const [p] = toSeriesPoints([sample({ commit_timestamp: null })]);
    expect(p!.chartMs).toBe(Date.parse("2024-01-07T13:00:00Z"));
  });
});

describe("windowPoints", () => {
  const points = toSeriesPoints([
    sample({
      benchmark_result_id: "recent-run",
      commit_timestamp: "2026-06-01T12:00:00Z",
      result_timestamp: "2026-08-28T12:00:00Z",
    }),
    sample({
      benchmark_result_id: "older-run",
      commit_timestamp: "2026-04-15T12:00:00Z",
      result_timestamp: "2026-08-28T12:00:00Z",
    }),
    sample({
      benchmark_result_id: "ancient-run",
      commit_timestamp: "2025-01-07T12:00:00Z",
      result_timestamp: "2026-08-28T12:00:00Z",
    }),
  ]);
  const anchor = new Date("2026-06-01T12:00:00Z");

  it("anchors trend windows at the newest plotted point", () => {
    expect(windowAnchorDate(points, new Date("2026-06-11T00:00:00Z")).toISOString()).toBe(
      "2026-06-01T12:00:00.000Z",
    );
    expect(windowAnchorDate([], new Date("2026-06-11T00:00:00Z")).toISOString()).toBe(
      "2026-06-11T00:00:00.000Z",
    );
  });

  it("finds the time extent of a large history without spreading function arguments", () => {
    const largeHistory = Array.from(
      { length: 200_000 },
      (_, chartMs) => ({ chartMs }) as SeriesPoint,
    );

    expect(chartTimeExtent(largeHistory)).toEqual({ min: 0, max: 199_999 });
    expect(windowAnchorDate(largeHistory, new Date(0)).getTime()).toBe(199_999);
  });

  it("keeps everything for all and filters by plotted time", () => {
    expect(windowPoints(points, { mode: "relative", days: 0 }, anchor)).toHaveLength(3);
    expect(
      windowPoints(points, { mode: "relative", days: 30 }, anchor).map((p) => p.resultId),
    ).toEqual(["recent-run"]);
    expect(
      windowPoints(points, { mode: "relative", days: 365 }, anchor).map((p) => p.resultId),
    ).toEqual(["recent-run", "older-run"]);
  });

  it("filters calendar periods and explicit custom ranges", () => {
    expect(
      windowPoints(
        points,
        { mode: "calendar", unit: "month", anchor: "2026-04-15" },
        anchor,
      ).map((point) => point.resultId),
    ).toEqual(["older-run"]);
    expect(
      windowPoints(
        points,
        { mode: "custom", from: "2025-01-01", to: "2026-04-30" },
        anchor,
      ).map((point) => point.resultId),
    ).toEqual(["older-run", "ancient-run"]);
  });
});

describe("trendChartData", () => {
  const points = toSeriesPoints([
    sample({ commit_timestamp: "2024-01-07T12:00:00Z", single_value_summary: 1.0 }),
    sample({
      commit_timestamp: "2024-01-08T12:00:00Z",
      single_value_summary: 2.0,
      zscorestats: zs({ rolling_mean: 1.5, rolling_stddev: 0.5 }),
    }),
    sample({ commit_timestamp: "2024-01-09T12:00:00Z", single_value_summary: 3.0, zscorestats: null }),
  ]);

  it("uses Unix seconds so horizontal spacing represents elapsed time", () => {
    const [xs] = trendChartData(points, 2);
    expect(xs).toEqual([
      Date.parse("2024-01-07T12:00:00Z") / 1000,
      Date.parse("2024-01-08T12:00:00Z") / 1000,
      Date.parse("2024-01-09T12:00:00Z") / 1000,
    ]);
  });

  it("builds mean and sigma-scaled band rows with null gaps", () => {
    const [, svs, mean, hi, lo] = trendChartData(points, 2);
    expect(svs).toEqual([1.0, 2.0, 3.0]);
    expect(mean).toEqual([1.0, 1.5, null]);
    expect(hi).toEqual([1.1, 2.5, null]);
    expect(lo).toEqual([0.9, 0.5, null]);
  });

  it("includes rolling means in the y range even when stddev is unavailable", () => {
    const values = trendYRangeValues(
      toSeriesPoints([
        sample({
          single_value_summary: 10.0,
          zscorestats: zs({ rolling_mean: 100.0, rolling_stddev: null }),
        }),
      ]),
      2,
    );
    expect(values).toEqual([10.0, 100.0]);
  });

  it("includes raw repetitions in the y range", () => {
    const values = trendYRangeValues(
      toSeriesPoints([
        {
          ...sample({
            single_value_summary: 10.0,
            zscorestats: zs({ rolling_mean: 11.0, rolling_stddev: 1.0 }),
          }),
          data: [5.0, 10.0, 20.0],
        } as HistorySample & { data: number[] },
      ]),
      2,
    );
    expect(values).toEqual([10.0, 5.0, 10.0, 20.0, 11.0, 13.0, 9.0]);
  });
});

describe("flag and segment geometry", () => {
  const points = toSeriesPoints([
    sample({ zscorestats: zs({ segment_id: 0 }) }),
    sample({ zscorestats: zs({ segment_id: 0, is_outlier: true }) }),
    sample({
      zscorestats: zs({ segment_id: 1, is_step: true, begins_distribution_change: true }),
    }),
    sample({ zscorestats: null }),
    sample({ zscorestats: zs({ segment_id: 1, is_step: true }) }),
  ]);

  it("collects outlier and step-marker indices (is_step or begins_distribution_change)", () => {
    expect(outlierIndices(points)).toEqual([1]);
    expect(stepIndices(points)).toEqual([2, 4]);
  });

  it("builds contiguous segment spans, breaking on stat-less points", () => {
    expect(segmentSpans(points)).toEqual([
      { startIndex: 0, endIndex: 1, segmentId: 0 },
      { startIndex: 2, endIndex: 2, segmentId: 1 },
      { startIndex: 4, endIndex: 4, segmentId: 1 },
    ]);
  });
});

describe("deviationText", () => {
  it("says whether a point is better or worse than its rolling mean", () => {
    // Lower is better: above the mean is worse, below it is better.
    expect(deviationText(4.123, true)).toBe("4.12σ worse");
    expect(deviationText(-1.5, true)).toBe("1.50σ better");
    // Higher is better: the same deviations read the other way.
    expect(deviationText(4.123, false)).toBe("4.12σ better");
    expect(deviationText(-1.5, false)).toBe("1.50σ worse");
  });

  it("falls back to above or below when the direction is unknown", () => {
    expect(deviationText(2, null)).toBe("2.00σ above");
    expect(deviationText(-2, null)).toBe("2.00σ below");
  });

  it("gives no direction at the mean and nothing without a z", () => {
    expect(deviationText(0.001, true)).toBe("0.00σ");
    expect(deviationText(null, true)).toBeNull();
  });
});

describe("toTableRow", () => {
  it("fills the deviation and flags from the engine stats", () => {
    const points = toSeriesPoints([
      sample({ zscorestats: zs({ residual: 0.25, rolling_stddev: 0.05 }) }),
      sample({ zscorestats: zs({ is_step: true, is_outlier: true }) }),
      sample({ zscorestats: null }),
    ]);
    const rows = points.map((point, index) => toTableRow(point, index, true));
    expect(rows[0]).toMatchObject({ commitHash: "abc1234", svs: 1.1, flags: "", deviation: "5.00σ worse" });
    expect(rows[1]!.flags).toBe("step · outlier");
    expect(rows[2]!.deviation).toBeNull();
  });

  it("flags begins-only distribution changes as step, matching the chart markers", () => {
    const [point] = toSeriesPoints([
      sample({ zscorestats: zs({ begins_distribution_change: true }) }),
    ]);
    expect(toTableRow(point!, 0, null).flags).toBe("step");
  });
});


describe("pointTooltip", () => {
  it("keeps the keystone title format and adds engine lines", () => {
    const [p] = toSeriesPoints([
      sample({ zscorestats: zs({ residual: 0.2, rolling_stddev: 0.05, is_step: true }) }),
    ]);
    const tip = pointTooltip(p!, "en-US", true);
    expect(tip.title).toBe("abc1234 · 1.1 s");
    expect(tip.lines).toContain("vs. rolling mean: 4.00σ worse");
    expect(tip.lines).toContain("mean 1 s · standard deviation 50 ms");
    expect(tip.lines).toContain("step");
    expect(tip.lines.some((l) => l.includes("Jan 7, 2024"))).toBe(true);
    expect(tip.lines).toContain("tune the flux capacitor");
  });

  it("explains a selected baseline on a chart without a caption", () => {
    const [p] = toSeriesPoints([sample({ zscorestats: zs({ fixed_baseline: true, rolling_mean: 3, rolling_stddev: null }) })]);
    expect(pointTooltip(p!, "en-US").lines).toContain("selected baseline 3 s, averaged from a range that includes later results");
    expect(pointTooltip(p!, "en-US", null, true).lines).toContain("selected baseline 3 s");
  });

  it("leaves a selected baseline's value to the mean line when that line is shown", () => {
    const [p] = toSeriesPoints([sample({ zscorestats: zs({ fixed_baseline: true, rolling_mean: 3, rolling_stddev: 1 }) })]);
    const lines = pointTooltip(p!, "en-US", null, true).lines;
    expect(lines).toContain("selected baseline");
    expect(lines).toContain("mean 3 s · standard deviation 1 s");
  });

  it("omits unavailable lines instead of rendering nulls", () => {
    const [p] = toSeriesPoints([sample({ zscorestats: null, unit: null, commit_message: "" })]);
    const tip = pointTooltip(p!, "en-US");
    expect(tip.title).toBe("abc1234 · 1.1");
    expect(tip.lines.some((l) => l.startsWith("vs. rolling mean:"))).toBe(false);
    expect(tip.lines.some((l) => l.startsWith("mean "))).toBe(false);
  });

  it("shows bounded sorted run and info metadata at a distribution boundary", () => {
    const [p] = toSeriesPoints([
      sample({
        run_tags: { distribution: "generation-b", channel: "nightly" },
        info: { build: "release" },
        change_annotations: { begins_distribution_change: true },
        zscorestats: zs({ begins_distribution_change: true, segment_id: 1 }),
      }),
    ]);
    expect(p!.runTags).toEqual({ distribution: "generation-b", channel: "nightly" });
    expect(p!.info).toEqual({ build: "release" });
    expect(p!.changeAnnotations).toEqual({ begins_distribution_change: true });
    expect(pointTooltip(p!).metadata).toEqual([
      "info: build=release",
      "run: channel=nightly",
      "run: distribution=generation-b",
    ]);
  });

  it("shows an explicit boundary when mixed units suppress z-score statistics", () => {
    const [p] = toSeriesPoints([
      sample({
        run_tags: { distribution: "generation-b" },
        change_annotations: { begins_distribution_change: true },
        zscorestats: null,
      }),
    ]);
    expect(p!.stats.beginsChange).toBe(true);
    expect(stepIndices([p!])).toEqual([0]);
    expect(pointTooltip(p!).metadata).toEqual(["run: distribution=generation-b"]);
  });

  it("limits boundary metadata and reports overflow", () => {
    const [p] = toSeriesPoints([
      sample({
        run_tags: { a: 1, b: 2, c: 3, d: 4 },
        info: { e: 5, f: 6, g: 7 },
        change_annotations: { begins_distribution_change: true },
        zscorestats: zs({ begins_distribution_change: true }),
      }),
    ]);
    expect(pointTooltip(p!).metadata).toHaveLength(7);
    expect(pointTooltip(p!).metadata.at(-1)).toBe("… +1 more");
  });
});

describe("effectiveChartMs", () => {
  it("uses commit time when present, else result time", () => {
    expect(effectiveChartMs(sample({ commit_timestamp: "2024-01-01T00:00:00Z" }))).toBe(
      Date.parse("2024-01-01T00:00:00Z"),
    );
    expect(
      effectiveChartMs(sample({ commit_timestamp: null, result_timestamp: "2024-02-02T00:00:00Z" })),
    ).toBe(Date.parse("2024-02-02T00:00:00Z"));
  });
});

describe("orderSamplesForChart", () => {
  it("sorts samples ascending by effective chart time", () => {
    const ordered = orderSamplesForChart([
      sample({ commit_hash: "late", commit_timestamp: "2024-01-03T00:00:00Z" }),
      sample({ commit_hash: "early", commit_timestamp: "2024-01-01T00:00:00Z" }),
    ]);
    expect(ordered.map((s) => s.commit_hash)).toEqual(["early", "late"]);
  });

  it("places a null-commit sample by its result time, keeping chart x monotonic", () => {
    const ordered = orderSamplesForChart([
      sample({ commit_hash: "c2", commit_timestamp: "2024-01-02T00:00:00Z" }),
      sample({ commit_hash: "nullc", commit_timestamp: null, result_timestamp: "2024-01-01T00:00:00Z" }),
      sample({ commit_hash: "c3", commit_timestamp: "2024-01-03T00:00:00Z" }),
    ]);
    expect(ordered.map((s) => s.commit_hash)).toEqual(["nullc", "c2", "c3"]);
    const chartMs = toSeriesPoints(ordered).map((p) => p.chartMs);
    expect(chartMs).toEqual([...chartMs].sort((a, b) => a - b));
  });
});

describe("distinctUnits", () => {
  it("returns the sorted set of units", () => {
    expect(distinctUnits([sample({ unit: "s" }), sample({ unit: "ms" }), sample({ unit: "s" })])).toEqual(["ms", "s"]);
  });

  it("treats a missing unit as a distinct identity", () => {
    expect(distinctUnits([sample({ unit: null }), sample({ unit: "s" })])).toEqual([null, "s"]);
  });
});
