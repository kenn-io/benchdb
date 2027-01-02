import { describe, expect, it } from "vitest";

import type { BenchmarkListItem, Trends, TrendSeries } from "../api/benchdb";
import { buildSection, findGroups, githubLink, labelOf, ratioSpan, releaseMarks, releaseNotes, resultAt, sectionEvents, sortByChange, splitTitle } from "./transform";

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
const SUITE = { benchmarks: ["suite-*"] };
const first = (count: number) => Array.from({ length: count }, (_, i) => i);

describe("releaseMarks", () => {
  const release = (version: string, i: number) => ({ version, commit_sha: sha(i), committed_at: commit(i).timestamp });
  const places = (releases: ReturnType<typeof release>[], shown: number[], measured: number[], loadedFrom = shown[0] ?? 0) =>
    releaseMarks(releases, shown.map(commit), { measured, loadedFrom: Date.parse(commit(loadedFrom).timestamp) }).map(({ at, releases: found }) => [at, ...found.map((one) => `${one.version}${one.measured ? "" : "?"}`)]);

  it("puts a release at its commit, or at the next one that the machine has measured", () => {
    // Commits 0, 2, 4, 6, and 8 have results, and this machine has none for 4.
    const shown = [0, 2, 4, 6, 8];
    expect(places([release("v3", 8), release("v2", 4), release("v1", 1)], shown, [0, 1, 3, 4])).toEqual([[1, "v1?"], [3, "v2?"], [4, "v3"]]);
  });

  it("puts releases together that share a place, the older one first", () => {
    expect(places([release("v1.2", 4), release("v1.1", 3), release("v1.0", 2)], [0, 1, 4], [0, 1, 2])).toEqual([[2, "v1.0?", "v1.1?", "v1.2"]]);
  });

  it("leaves out releases before the first and after the last commit", () => {
    expect(places([release("v3", 9), release("v1", 1)], [2, 5], [0, 1])).toEqual([]);
    expect(places([release("v3", 5)], [2, 5], [0])).toEqual([]);
    expect(places([release("v1", 1)], [], [])).toEqual([]);
  });

  it("leaves out releases from before the machine's oldest loaded commit", () => {
    // Another machine has commits 0, 1, and 3. This one has 6 and 8.
    const releases = [release("v4", 7), release("v3", 6), release("v2", 3), release("v1", 2)];
    expect(places(releases, [0, 1, 3, 6, 8], [3, 4], 6)).toEqual([[3, "v3"], [4, "v4?"]]);
    // It has loaded 3 too, where only a hidden benchmark ran. So 6 is the next one after it that is shown.
    expect(places(releases, [0, 1, 3, 6, 8], [3, 4], 3)).toEqual([[3, "v2?", "v3"], [4, "v4?"]]);
    // The same on a page with this machine alone, where no other one shows 3.
    expect(places(releases, [6, 8], [0, 1], 3)).toEqual([[0, "v2?", "v3"], [1, "v4?"]]);
  });

  it("keeps the releases that the machine measured, even if the stored times of their commits are too late", () => {
    // A server without GitHub credentials stores when a commit was measured, here hours 10 to 12, and not when it landed.
    const landed = (version: string, i: number, hour: number) => ({ ...release(version, i), committed_at: commit(hour).timestamp });
    const releases = [landed("v3", 12, 3), landed("v2", 11, 2), landed("v1", 10, 1)];
    expect(places(releases, [10, 11, 12], [0, 1, 2])).toEqual([[0, "v1"], [1, "v2"], [2, "v3"]]);
  });

  it("says once what all machines mark at a commit, and otherwise which machine marks what", () => {
    const mark = (measured: boolean) => ({ at: 0, releases: [{ version: "v1", sha: sha(1), measured }] });
    const [own, next] = [`v1 · ${sha(1).slice(0, 8)}`, `v1 · ${sha(1).slice(0, 8)}, not measured by the benchmarks shown. This is the next commit that they measured.`];
    expect(releaseNotes([{ machine: "a", mark: mark(true) }, { machine: "b", mark: mark(true) }])).toEqual([own]);
    expect(releaseNotes([{ machine: "a", mark: mark(true) }, { machine: "b", mark: mark(false) }])).toEqual([`a: ${own}`, `b: ${next}`]);
    expect(releaseNotes([{ machine: "a", mark: null }, { machine: "b", mark: mark(true) }])).toEqual([`b: ${own}`]);
    expect(releaseNotes([{ machine: "a", mark: null }])).toEqual([]);
  });
});

describe("buildSection", () => {
  it("counts a commit as measured only if the machine shows a result for it", () => {
    // On bench-01 only a benchmark that no longer runs measured commit 2. The other machine shows that commit.
    const all = first(60);
    const both = [
      trends("bench-01", all, [series("suite-old", { 2: 1 }), series("suite-q1", range(10, 60, 1))]),
      trends("bench-02", all, [series("suite-q1", range(0, 60, 1))]),
    ];
    expect(buildSection(SUITE, both).machines.map((machine) => machine.measured)).toEqual([all.slice(10), all]);
    expect(buildSection(SUITE, both, "", true).machines[0]!.measured).toEqual([2, ...all.slice(10)]);
    expect(buildSection(SUITE, both).machines[0]!.loadedFrom).toBe(Date.parse(commit(0).timestamp));
  });

  it("puts machines with different commits on one list and keeps their values apart", () => {
    const section = buildSection(SUITE, [
      trends("bench-01", [0, 2], [series("suite-q1", { 0: 2, 1: 1 })]),
      trends("bench-02", [1, 2], [series("suite-q1", { 0: 8, 1: 8 })]),
    ]);
    expect(section.commits.map((one) => one.sha)).toEqual([sha(0), sha(1), sha(2)]);
    expect(section.machines[0]!.rows[0]!.pieces[0]!.points.map(({ at, value }) => [at, value])).toEqual([[0, 2], [2, 1]]);
    expect(section.machines[1]!.rows[0]!.pieces[0]!.points.map(({ at, value }) => [at, value])).toEqual([[1, 8], [2, 8]]);
    expect(section.machines[1]!.newestAt).toBe(2);
  });

  it("takes the total out of the rows and sorts numbers in names by value", () => {
    const names = ["suite-q10", "suite-total", "suite-q2"];
    const machine = buildSection(SUITE, [trends("bench-01", first(2), names.map((name) => series(name, { 0: 1, 1: 1 })))]).machines[0]!;
    expect(machine.total?.name).toBe("suite-total");
    expect(machine.rows.map((row) => row.label)).toEqual(["q2", "q10"]);
  });

  it("takes the total that the definition names", () => {
    const names = ["suite-q1", "suite-total", "suite-sum"];
    const machine = buildSection({ ...SUITE, total: "suite-sum" }, [trends("bench-01", first(2), names.map((name) => series(name, { 0: 1, 1: 1 })))]).machines[0]!;
    expect(machine.total?.name).toBe("suite-sum");
    expect(machine.rows.map((row) => row.label)).toEqual(["q1", "total"]);
  });

  it("measures the change from the baseline to the newest results", () => {
    const values = { ...range(0, 6, 4), ...range(6, 12, 2), ...range(12, 18, 3) };
    const data = [trends("bench-01", first(18), [series("suite-q1", values)])];
    const row = (base?: string) => buildSection(SUITE, data, base).machines[0]!.rows[0]!;
    expect(row().now).toBe(3);
    expect(row().changePercent).toBe(-25);
    expect(row().changeStatus).toBe("improved");
    expect(row(sha(6)).changePercent).toBe(50);
    expect(row(sha(6)).changeStatus).toBe("regressed");
  });

  it("measures no change from a baseline that is not among the commits", () => {
    const data = [trends("bench-01", first(8), [series("suite-q1", { ...range(0, 4, 4), ...range(4, 8, 2) })])];
    const section = buildSection(SUITE, data, sha(50));
    expect(section.baseAt).toBeNull();
    expect(section.machines[0]!.rows[0]).toMatchObject({ now: 2, changePercent: null, changeStatus: "" });
    expect(buildSection(SUITE, data, sha(4)).baseAt).toBe(4);
  });

  it("measures no change before the newest level leaves the baseline's behind", () => {
    const row = (base: number) =>
      buildSection(SUITE, [trends("bench-01", first(9), [series("suite-q1", { ...range(0, 4, 100), ...range(4, 9, 50) })])], sha(base)).machines[0]!.rows[0]!;
    expect(row(4)).toMatchObject({ now: 50, changePercent: 0 });
    expect(row(5)).toMatchObject({ now: 50, changePercent: null });
    expect(row(8)).toMatchObject({ now: 50, changePercent: null });
  });

  it("keeps benchmarks apart that share a short name, a name, or everything but the unit", () => {
    const rows = buildSection({ benchmarks: ["read-*", "write-*"] }, [trends("bench-01", first(4), [
      series("read-q1", range(0, 4, 1)),
      series("write-q1", range(0, 4, 2)),
      series("read-q2", range(0, 4, 3), { history_fingerprint: "few", tags: { name: "read-q2", rows: 10, mode: "fast" } }),
      series("read-q2", range(0, 4, 4), { history_fingerprint: "many", tags: { name: "read-q2", rows: 1000, mode: "fast" } }),
      series("read-q3", range(0, 2, 5), { history_fingerprint: "seconds" }),
      series("read-q3", range(2, 4, 6), { history_fingerprint: "nanoseconds", unit: "ns" }),
    ])]).machines[0]!.rows;
    expect(rows.map((row) => [row.label, row.now, row.unit])).toEqual([
      ["q2 rows=10", 3, "s"], ["q2 rows=1000", 4, "s"], ["q3 in ns", 6, "ns"], ["q3 in s", 5, "s"], ["read-q1", 1, "s"], ["write-q1", 2, "s"],
    ]);
    expect(new Set(rows.map((row) => row.key)).size).toBe(6);
  });

  it("calls a higher throughput an improvement, and a change below 3% nothing", () => {
    const rate = { unit: "B/s", less_is_better: false };
    const machine = buildSection(SUITE, [trends("bench-01", first(8), [
      series("suite-up", { ...range(0, 4, 100), ...range(4, 8, 120) }, rate),
      series("suite-same", { ...range(0, 4, 100), ...range(4, 8, 102) }, rate),
    ])]).machines[0]!;
    expect(machine.rows.map((row) => [row.label, row.changeStatus])).toEqual([["same", ""], ["up", "improved"]]);
    expect(sortByChange(machine.rows).map((row) => row.label)).toEqual(["up", "same"]);
  });

  it("measures no change across a new context", () => {
    const old = series("suite-q1", range(0, 6, 4), { history_fingerprint: "old" });
    const current = series("suite-q1", range(6, 12, 1), { history_fingerprint: "new", context: { compiler: "b", kernel: "7" } });
    const machine = buildSection(SUITE, [trends("bench-01", first(12), [old, current])]).machines[0]!;
    expect(machine.rows).toHaveLength(1);
    expect(machine.rows[0]!.pieces.map((piece) => piece.fingerprint)).toEqual(["old", "new"]);
    expect(machine.rows[0]!.changePercent).toBe(0);
    expect(sectionEvents(machine)).toEqual([
      { at: 6, previousAt: 5, candidates: null, total: null, changes: [], newSeries: 1, changedContext: ["compiler", "kernel"] },
    ]);
  });

  it("leaves out benchmarks that no longer run, with their commits, unless asked", () => {
    const data = [trends("bench-01", first(40), [series("suite-q1", range(10, 40, 1)), series("suite-old", range(0, 15, 1))])];
    const section = buildSection(SUITE, data);
    expect(section.machines[0]!.rows.map((row) => row.label)).toEqual(["q1"]);
    expect(section.machines[0]!.ended).toBe(1);
    expect(section.commits[0]!.sha).toBe(sha(10));
    const all = buildSection(SUITE, data, "", true);
    expect(all.machines[0]!.rows.map((row) => row.label)).toEqual(["old", "q1"]);
    expect(all.commits).toHaveLength(40);
  });
});

describe("histories that ran side by side", () => {
  // The older history also has the newest result, so it is the current one.
  const older = series("suite-q1", range(0, 12, 1), { history_fingerprint: "older" });
  const newer = series("suite-q1", range(4, 8, 9), { history_fingerprint: "newer", context: { compiler: "b" } });
  const machine = buildSection(SUITE, [trends("bench-01", first(12), [older, newer])]).machines[0]!;

  it("reads the current history first, and another one only where it has no result", () => {
    expect(resultAt(machine.rows[0]!, 5)?.point.value).toBe(1);
    const gap = series("suite-q1", { ...range(0, 5, 1), ...range(6, 12, 1) }, { history_fingerprint: "older" });
    const row = buildSection(SUITE, [trends("bench-01", first(12), [gap, newer])]).machines[0]!.rows[0]!;
    expect(resultAt(row, 5)?.point.value).toBe(9);
    expect(resultAt(row, 5)?.previous?.at).toBe(4);
    expect(resultAt(row, 40)).toBeNull();
  });

  it("puts the new history at the commit where it starts", () => {
    expect(sectionEvents(machine)).toEqual([
      { at: 4, previousAt: 3, candidates: null, total: null, changes: [], newSeries: 1, changedContext: ["compiler"] },
    ]);
  });
});

describe("sectionEvents", () => {
  it("gathers the changes that have the same possible causes, the largest first", () => {
    const step = (previous: number, change: number) => ({
      steps: [{ commit: 5, previous_commit: previous, candidates: previous === 4 ? 1 : 7, before: 1, after: 1 + change / 100, change_percent: change,
        status: change < 0 ? "improved" as const : "regressed" as const }],
    });
    const machine = buildSection(SUITE, [trends("bench-01", first(10), [
      series("suite-q1", range(0, 10, 1), step(4, -5)),
      series("suite-q2", range(0, 10, 1), step(2, 30)),
      series("suite-q3", range(0, 10, 1), step(4, 9)),
      series("suite-total", range(0, 10, 1), step(4, 4)),
    ])]).machines[0]!;
    expect(sectionEvents(machine)).toMatchObject([
      {
        at: 5, previousAt: 4, candidates: 1, newSeries: 0, changedContext: [],
        total: { label: "total", changePercent: 4, status: "regressed" },
        changes: [{ label: "q3", changePercent: 9, status: "regressed" }, { label: "q1", changePercent: -5, status: "improved" }],
      },
      { at: 5, previousAt: 2, candidates: 7, total: null, changes: [{ label: "q2", changePercent: 30, status: "regressed" }] },
    ]);
  });
});

describe("findGroups", () => {
  const benchmark = (name: string, overrides: Partial<BenchmarkListItem> = {}) => ({
    name, repository: "https://github.com/org/repo", machine_names: ["bench-01"], status: "stable",
    latest_commit_timestamp: "2026-01-01T00:00:00Z", ...overrides,
  }) as BenchmarkListItem;

  it("groups by the name up to the last separator and leaves small groups out", () => {
    const names = ["q1", "q2", "q3", "q4", "q5"];
    expect(findGroups([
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

describe("ratioSpan", () => {
  it("is the widest range of all rows, in equal ratios", () => {
    const { rows } = buildSection(SUITE, [trends("bench-01", first(2), [series("suite-q1", { 0: 1, 1: 2 }), series("suite-q2", { 0: 100, 1: 110 })])]).machines[0]!;
    expect(ratioSpan(rows)).toBeCloseTo(Math.log(2));
    expect(ratioSpan([])).toBe(0);
    const extreme = buildSection(SUITE, [trends("bench-01", first(2), [series("suite-q1", { 0: 1e-300, 1: 1e10 })])]).machines[0]!;
    expect(ratioSpan(extreme.rows)).toBeCloseTo(310 * Math.log(10));
  });
});

describe("names and links", () => {
  it("shortens a name to what sets it apart in its section", () => {
    expect(labelOf("db-sf10-q01", ["db-sf10-q*"])).toBe("q01");
    expect(labelOf("db-sf10-q01", ["other-*", "db-*"])).toBe("sf10-q01");
    expect(labelOf("db-q1.time", ["db-q*.time"])).toBe("q1.time");
    expect(labelOf("db-q1", ["db-q1"])).toBe("db-q1");
    expect(labelOf("db-q1", ["*-q1"])).toBe("db-q1");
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
