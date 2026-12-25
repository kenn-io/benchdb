import { describe, expect, it } from "vitest";

import type { BenchmarkListItem, Trends, TrendSeries } from "../api/benchdb";
import { buildSuite, findSuites, githubLink, labelOf, sortByChange, splitTitle, suiteEvents } from "./transform";

const sha = (i: number) => `c${String(i).padStart(3, "0")}`;
const commit = (i: number) => ({
  sha: sha(i), timestamp: new Date(Date.UTC(2026, 0, 1, i)).toISOString(), title: `Change ${i} (#${i})`,
});

/** One series with a value for each listed commit. */
function series(name: string, values: Record<number, number>, overrides: Partial<TrendSeries> = {}): TrendSeries {
  return {
    history_fingerprint: `fp-${name}`, name, tags: { name }, context: { compiler: "a" }, unit: "s", less_is_better: true,
    points: Object.entries(values).map(([at, value]) => ({ commit: Number(at), value, result_id: `${name}@${at}` })),
    steps: [],
    ...overrides,
  };
}

function trends(hardware: string, commits: number[], all: TrendSeries[]): Trends {
  return { repository: "https://github.com/org/repo", hardware, older_commits: false, commits: commits.map(commit), series: all };
}

const range = (from: number, to: number, value: number) =>
  Object.fromEntries(Array.from({ length: to - from }, (_, i) => [from + i, value]));
const first = (count: number) => Array.from({ length: count }, (_, i) => i);

describe("buildSuite", () => {
  it("puts machines with different commits on one list and keeps their values apart", () => {
    const suite = buildSuite("suite-*", [
      trends("bench-01", [0, 2], [series("suite-q1", { 0: 2, 1: 1 })]),
      trends("bench-02", [1, 2], [series("suite-q1", { 0: 8, 1: 8 })]),
    ]);
    expect(suite.commits.map((one) => one.sha)).toEqual([sha(0), sha(1), sha(2)]);
    expect(suite.machines[0]!.rows[0]!.pieces[0]!.points.map(({ at, value }) => [at, value])).toEqual([[0, 2], [2, 1]]);
    expect(suite.machines[1]!.rows[0]!.pieces[0]!.points.map(({ at, value }) => [at, value])).toEqual([[1, 8], [2, 8]]);
    expect(suite.machines[1]!.newestAt).toBe(2);
  });

  it("takes the total out of the rows and sorts numbers in names by value", () => {
    const names = ["suite-q10", "suite-total", "suite-q2"];
    const machine = buildSuite("suite-*", [trends("bench-01", first(2), names.map((name) => series(name, { 0: 1, 1: 1 })))]).machines[0]!;
    expect(machine.total?.name).toBe("suite-total");
    expect(machine.rows.map((row) => row.label)).toEqual(["q2", "q10"]);
  });

  it("measures the change from the baseline to the newest results", () => {
    const values = { ...range(0, 6, 4), ...range(6, 12, 2), ...range(12, 18, 3) };
    const data = [trends("bench-01", first(18), [series("suite-q1", values)])];
    const row = (base?: string) => buildSuite("suite-*", data, base).machines[0]!.rows[0]!;
    expect(row().now).toBe(3);
    expect(row().changePercent).toBe(-25);
    expect(row().changeStatus).toBe("improved");
    expect(row(sha(6)).changePercent).toBe(50);
    expect(row(sha(6)).changeStatus).toBe("regressed");
  });

  it("calls a higher throughput an improvement, and a change below 3% nothing", () => {
    const rate = { unit: "B/s", less_is_better: false };
    const machine = buildSuite("suite-*", [trends("bench-01", first(8), [
      series("suite-up", { ...range(0, 4, 100), ...range(4, 8, 120) }, rate),
      series("suite-same", { ...range(0, 4, 100), ...range(4, 8, 102) }, rate),
    ])]).machines[0]!;
    expect(machine.rows.map((row) => [row.label, row.changeStatus])).toEqual([["same", ""], ["up", "improved"]]);
    expect(sortByChange(machine.rows).map((row) => row.label)).toEqual(["up", "same"]);
  });

  it("measures no change across a new context", () => {
    const old = series("suite-q1", range(0, 6, 4), { history_fingerprint: "old" });
    const current = series("suite-q1", range(6, 12, 1), { history_fingerprint: "new", context: { compiler: "b", kernel: "7" } });
    const machine = buildSuite("suite-*", [trends("bench-01", first(12), [old, current])]).machines[0]!;
    expect(machine.rows).toHaveLength(1);
    expect(machine.rows[0]!.pieces.map((piece) => piece.fingerprint)).toEqual(["old", "new"]);
    expect(machine.rows[0]!.changePercent).toBe(0);
    expect(suiteEvents(machine)).toEqual([
      { at: 6, previousAt: 5, total: null, changes: [], newSeries: 1, changedContext: ["compiler", "kernel"] },
    ]);
  });

  it("leaves out benchmarks that no longer run, with their commits, unless asked", () => {
    const data = [trends("bench-01", first(40), [series("suite-q1", range(10, 40, 1)), series("suite-old", range(0, 15, 1))])];
    const suite = buildSuite("suite-*", data);
    expect(suite.machines[0]!.rows.map((row) => row.label)).toEqual(["q1"]);
    expect(suite.machines[0]!.ended).toBe(1);
    expect(suite.commits[0]!.sha).toBe(sha(10));
    const all = buildSuite("suite-*", data, "", true);
    expect(all.machines[0]!.rows.map((row) => row.label)).toEqual(["old", "q1"]);
    expect(all.commits).toHaveLength(40);
  });
});

describe("suiteEvents", () => {
  it("gathers the changes of a commit, the largest first, and the widest range of causes", () => {
    const step = (previous: number, change: number) => ({
      steps: [{ commit: 5, previous_commit: previous, before: 1, after: 1 + change / 100, change_percent: change,
        status: change < 0 ? "improved" as const : "regressed" as const }],
    });
    const machine = buildSuite("suite-*", [trends("bench-01", first(10), [
      series("suite-q1", range(0, 10, 1), step(4, -5)),
      series("suite-q2", range(0, 10, 1), step(2, 30)),
      series("suite-total", range(0, 10, 1), step(4, 4)),
    ])]).machines[0]!;
    expect(suiteEvents(machine)).toEqual([{
      at: 5, previousAt: 2, newSeries: 0, changedContext: [],
      total: { label: "total", changePercent: 4, status: "regressed" },
      changes: [{ label: "q2", changePercent: 30, status: "regressed" }, { label: "q1", changePercent: -5, status: "improved" }],
    }]);
  });
});

describe("findSuites", () => {
  const benchmark = (name: string, overrides: Partial<BenchmarkListItem> = {}) => ({
    name, repository: "https://github.com/org/repo", machine_names: ["bench-01"], status: "stable",
    latest_commit_timestamp: "2026-01-01T00:00:00Z", ...overrides,
  }) as BenchmarkListItem;

  it("groups by the name up to the last separator and leaves small groups out", () => {
    const names = ["q1", "q2", "q3", "q4", "q5"];
    expect(findSuites([
      ...names.map((name) => benchmark(`db-sf1-${name}`)),
      ...names.map((name) => benchmark(`db-sf10-${name}`, { machine_names: ["bench-02"], latest_commit_timestamp: "2026-02-01T00:00:00Z" })),
      benchmark("db-sf1-q1", { status: "regressed", machine_names: ["bench-02"] }),
      ...names.slice(1).map((name) => benchmark(`small/${name}`)),
      ...names.map((name) => benchmark(name)),
    ])).toEqual([
      { repository: "https://github.com/org/repo", pattern: "db-sf10-*", benchmarks: 5, machines: ["bench-02"], regressed: 0, improved: 0, latestCommit: "2026-02-01T00:00:00Z" },
      { repository: "https://github.com/org/repo", pattern: "db-sf1-*", benchmarks: 5, machines: ["bench-01", "bench-02"], regressed: 1, improved: 0, latestCommit: "2026-01-01T00:00:00Z" },
    ]);
  });
});

describe("names and links", () => {
  it("labels a row with what the star stands for", () => {
    expect(labelOf("suite-q1-time", "suite-*-time")).toBe("q1");
    expect(labelOf("suite-q1", "suite-q1")).toBe("suite-q1");
    expect(labelOf("suite-", "suite-*")).toBe("suite-");
  });

  it("links only to GitHub", () => {
    expect(githubLink("https://github.com/org/repo.git", "commit", "abc")).toBe("https://github.com/org/repo/commit/abc");
    expect(githubLink("https://git.example.com/org/repo", "commit", "abc")).toBeNull();
    expect(githubLink("https://github.com.example.com/org/repo", "commit", "abc")).toBeNull();
  });

  it("finds the pull request at the end of a title", () => {
    expect(splitTitle("Read (#3) twice (#12)")).toEqual({ text: "Read (#3) twice", pullRequest: "12" });
    expect(splitTitle("No number")).toEqual({ text: "No number", pullRequest: null });
  });
});
