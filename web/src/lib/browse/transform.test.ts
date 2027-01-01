import { describe, expect, it } from "vitest";

import type { BenchmarkListItem } from "../api/benchdb";
import {
  formatChange,
  formatDate,
  formatDateTime,
  formatSVS,
  groupByRepository,
  mergeRows,
  sortRows,
  tagsText,
  latestPreviewPoint,
  toBrowseRows,
  trackSummary,
  windowStartIso,
  type BrowseRow,
} from "./transform";

function item(over: Partial<BenchmarkListItem> = {}): BenchmarkListItem {
  return {
    benchmark_id: "b1",
    name: "tpch-q1",
    tags: { name: "tpch-q1", scale: "sf10" },
    repository: "https://github.com/benchdb/demo",
    unit: "s",
    less_is_better: true,
    status: "stable",
    change_percent: null,
    change_machine: null,
    latest_result_id: "r9",
    latest_single_value_summary: 1.23456,
    latest_single_value_summary_type: "min",
    machine_names: ["m5", "m7"],
    latest_commit_sha: "a1b2c3d4e5f6",
    latest_commit_timestamp: "2024-01-07T12:00:00Z",
    latest_result_timestamp: "2024-01-07T13:00:00Z",
    point_count: 8,
    preview_tracks: [],
    ...over,
  };
}

describe("toBrowseRows", () => {
  it("maps identity, formats SVS with unit, shortens the sha", () => {
    const [row] = toBrowseRows([item()], "en-US");
    expect(row).toMatchObject({
      benchmarkId: "b1",
      name: "tpch-q1",
      paramsText: "scale=sf10",
      machineNames: ["m5", "m7"],
      svsText: "1.235 s",
      pointCount: 8,
      status: "stable",
      commitSha: "a1b2c3d",
      commitDateText: "Jan 7, 2024",
    });
    expect(row!.commitTimestampMs).toBe(Date.parse("2024-01-07T12:00:00Z"));
  });

  it("retains each preview point's unit", () => {
    const [row] = toBrowseRows([item({
      preview_tracks: [{
        machine_name: "m5",
        points: [{ commit_timestamp: "2024-01-07T12:00:00Z", result_id: "r2", value: 12, unit: "B" }],
      }],
    })]);

    expect(row!.previewTracks[0]!.points[0]!.unit).toBe("B");
  });

  it("renders a null SVS / null unit as a dash and bare number", () => {
    expect(toBrowseRows([item({ latest_single_value_summary: null })])[0]!.svsText).toBe("—");
    expect(toBrowseRows([item({ unit: null })])[0]!.svsText).toBe("1.235");
  });
});

describe("formatting", () => {
  it("formatSVS groups integer measurements without rounding", () => {
    expect(formatSVS(52651400)).toBe("52,651,400");
    expect(formatSVS(607800000)).toBe("607,800,000");
  });
  it("formatSVS keeps compact decimal precision without trailing zeros", () => {
    expect(formatSVS(1.23456)).toBe("1.235");
    expect(formatSVS(0.0001234567)).toBe("0.0001235");
    expect(formatSVS(1500)).toBe("1,500");
  });
  it("formatDate renders a local short date", () => {
    expect(formatDate("2024-01-07T12:00:00Z", "en-US")).toMatch(/Jan 7, 2024|Jan 8, 2024/);
  });
  it("formatDateTime renders a local time, with the year unless it is this one", () => {
    const local = new Date(2024, 10, 20, 21, 30);
    expect(formatDateTime(local.getTime(), "en-US")).toMatch(/^Nov 20, 2024, 9:30\sPM$/);
    local.setFullYear(new Date().getFullYear());
    expect(formatDateTime(local.getTime(), "en-US")).toMatch(/^Nov 20, 9:30\sPM$/);
  });
  it("tagsText sorts keys and omits requested ones", () => {
    expect(tagsText({ b: 2, a: "x", name: "n" }, ["name"])).toBe("a=x · b=2");
    expect(tagsText({})).toBe("");
  });
});

describe("windowStartIso", () => {
  const now = new Date("2026-06-09T00:00:00Z");
  it("maps presets to absolute UTC starts", () => {
    expect(windowStartIso("all", now)).toBeNull();
    expect(windowStartIso("30d", now)).toBe("2026-05-10T00:00:00.000Z");
    expect(windowStartIso("3mo", now)).toBe("2026-03-11T00:00:00.000Z");
    expect(windowStartIso("1y", now)).toBe("2025-06-09T00:00:00.000Z");
  });
});

describe("sortRows", () => {
  const rows = toBrowseRows([
    item({ benchmark_id: "f1", name: "b", latest_single_value_summary: 2, point_count: 1 }),
    item({ benchmark_id: "f2", name: "a", latest_single_value_summary: null, point_count: 3 }),
    item({ benchmark_id: "f3", name: "c", latest_single_value_summary: 1, point_count: 2 }),
  ]);
  it("puts regressions, then improvements, first and orders each status by name", () => {
    const mixed = toBrowseRows([
      item({ benchmark_id: "s-b", name: "b-wall-time", status: "stable" }),
      item({ benchmark_id: "i", name: "z-time", status: "improved" }),
      item({ benchmark_id: "x", name: "a-time", status: "insufficient" }),
      item({ benchmark_id: "r", name: "y-time", status: "regressed" }),
      item({ benchmark_id: "s-a", name: "b-cpu-time", status: "stable" }),
    ]);
    expect(sortRows(mixed, null).map((r) => r.benchmarkId)).toEqual(["r", "i", "s-a", "s-b", "x"]);
  });
  it("sorts by name asc and desc", () => {
    expect(sortRows(rows, { key: "name", dir: "asc" }).map((r) => r.name)).toEqual(["a", "b", "c"]);
    expect(sortRows(rows, { key: "name", dir: "desc" }).map((r) => r.name)).toEqual(["c", "b", "a"]);
  });
  it("sorts values of one kind together, and times by their length", () => {
    const row = (benchmarkId: string, latestSVS: number | null, unit: string | null) => ({ ...rows[0]!, benchmarkId, latestSVS, unit });
    const mixed = [row("2 s", 2, "s"), row("none", 1, null), row("5 B", 5, "B"), row("40 ns", 40, "ns"), row("failed", null, "s"), row("500 µs", 500_000, "ns"), row("3 B", 3, "B")];
    const order = (dir: "asc" | "desc") => sortRows(mixed, { key: "svs", dir }).map((r) => r.benchmarkId);
    expect(order("asc")).toEqual(["40 ns", "500 µs", "2 s", "3 B", "5 B", "none", "failed"]);
    expect(order("desc")).toEqual(["2 s", "500 µs", "40 ns", "5 B", "3 B", "none", "failed"]);
  });
  it("sorts numbers and keeps a null SVS last in both directions", () => {
    expect(sortRows(rows, { key: "svs", dir: "asc" }).map((r) => r.benchmarkId)).toEqual(["f3", "f1", "f2"]);
    expect(sortRows(rows, { key: "svs", dir: "desc" }).map((r) => r.benchmarkId)).toEqual(["f1", "f3", "f2"]);
  });
  it("does not mutate its input", () => {
    const before = rows.map((r) => r.benchmarkId);
    sortRows(rows, { key: "points", dir: "desc" });
    expect(rows.map((r) => r.benchmarkId)).toEqual(before);
  });
});

describe("groupByRepository", () => {
  it("groups rows by repository label and keeps each group's order", () => {
    const rows = toBrowseRows([
      item({ benchmark_id: "w2", name: "b", repository: "https://github.com/acme/widgets" }),
      item({ benchmark_id: "g1", name: "a", repository: "https://github.com/acme/gizmo" }),
      item({ benchmark_id: "w1", name: "a", repository: "https://github.com/acme/widgets" }),
    ]);
    expect(groupByRepository(rows).map((g) => [g.label, g.rows.map((r) => r.benchmarkId)])).toEqual([
      ["acme/gizmo", ["g1"]],
      ["acme/widgets", ["w2", "w1"]],
    ]);
    expect(groupByRepository([])).toEqual([]);
  });

  it("leads with the project that holds the most urgent status", () => {
    const rows = toBrowseRows([
      item({ benchmark_id: "g1", repository: "https://github.com/acme/gizmo", status: "improved" }),
      item({ benchmark_id: "w1", repository: "https://github.com/acme/widgets", status: "stable" }),
      item({ benchmark_id: "w2", repository: "https://github.com/acme/widgets", status: "regressed" }),
      item({ benchmark_id: "a1", repository: "https://github.com/acme/apps", status: "stable" }),
    ]);
    expect(groupByRepository(rows).map((g) => g.label)).toEqual(["acme/widgets", "acme/gizmo", "acme/apps"]);
  });
});

describe("mergeRows", () => {
  it("replaces a benchmark that a later page returns again and appends the rest", () => {
    const loaded = toBrowseRows([item({ benchmark_id: "a" }), item({ benchmark_id: "b", status: "regressed" })]);
    const page = toBrowseRows([item({ benchmark_id: "b", status: "stable" }), item({ benchmark_id: "c" })]);
    expect(mergeRows(loaded, page).map((row) => [row.benchmarkId, row.status])).toEqual([
      ["a", "stable"],
      ["b", "stable"],
      ["c", "stable"],
    ]);
  });
});

describe("latestPreviewPoint", () => {
  it("breaks a shared commit time by result ID, as the API picks a latest result", () => {
    const points = [
      { chartMs: 1, resultId: "r1", value: 1, unit: "s" },
      { chartMs: 5, resultId: "r9", value: 9, unit: "s" },
      { chartMs: 5, resultId: "r2", value: 2, unit: "s" },
    ];
    expect(latestPreviewPoint(points)?.resultId).toBe("r9");
    expect(latestPreviewPoint([...points].reverse())?.resultId).toBe("r9");
    expect(latestPreviewPoint([])).toBeUndefined();
  });
});

describe("trackSummary", () => {
  it("summarizes a history too long to spread into Math.min", () => {
    const points = Array.from({ length: 300_000 }, (_, index) => ({ chartMs: index, resultId: "r1", value: 10 + (index % 7), unit: "s" }));
    expect(trackSummary({ machineName: "m5", points })).toBe("m5: latest 10 s, 300000 results from 10 s to 16 s");
  });

  it("has nothing to say about a machine without points", () => {
    expect(trackSummary({ machineName: "m5", points: [] })).toBeNull();
  });
});

describe("formatChange", () => {
  it("signs a change and keeps one decimal below 100%", () => {
    expect(formatChange(12.04)).toBe("+12.0%");
    expect(formatChange(-3.25)).toBe("\u22123.3%");
    expect(formatChange(150.4)).toBe("+150%");
    expect(formatChange(-250)).toBe("\u2212250%");
  });

  it("drops the sign when the change rounds to zero", () => {
    expect(formatChange(0)).toBe("0.0%");
    expect(formatChange(0.04)).toBe("0.0%");
    expect(formatChange(-0.04)).toBe("0.0%");
  });
});
