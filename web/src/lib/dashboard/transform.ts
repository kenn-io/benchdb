import type { BenchmarkListItem, TrendCommit, Trends, TrendSeries } from "../api/benchdb";

export type ChangeStatus = "improved" | "regressed" | "";

/** A change smaller than this many percent is shown without a verdict. It is the
 * smallest step the server reports. */
export const MIN_CHANGE_PERCENT = 3;
/** A level is the median of this many results, the fewest that make a step. */
const LEVEL_RESULTS = 4;
/** Without a named total, the benchmark with this label sums up its section. */
const TOTAL_LABEL = "total";
/** A benchmark without a result in this many of the newest measured commits no longer runs. */
const RECENT_COMMITS = 20;
/** Fewer benchmarks with a common name start are not a section. */
const MIN_GROUP_BENCHMARKS = 5;

export interface SectionPoint {
  /** Index into the section's commits. */
  at: number;
  value: number;
  resultId: string;
}

export interface SectionStep {
  at: number;
  /** The last result at the old level. */
  previousAt: number;
  changePercent: number;
  status: ChangeStatus;
}

/** SectionPiece is one history series. A new context or machine setup starts a new
 * piece, and values of two pieces are not comparable. */
export interface SectionPiece {
  fingerprint: string;
  context: Record<string, unknown>;
  points: SectionPoint[];
  steps: SectionStep[];
}

export interface SectionRow {
  /** The part of the name that the pattern leaves open. */
  label: string;
  name: string;
  unit: string | null;
  lessIsBetter: boolean | null;
  /** Oldest first. */
  pieces: SectionPiece[];
  now: number | null;
  /** From the baseline to now, within the newest piece. */
  changePercent: number | null;
  changeStatus: ChangeStatus;
}

export interface SectionMachine {
  name: string;
  total: SectionRow | null;
  rows: SectionRow[];
  /** Older commits were left out. */
  olderCommits: boolean;
  /** Benchmarks that no longer run and are left out. */
  ended: number;
  /** The newest commit with a result, or null without any. */
  newestAt: number | null;
  measuredCommits: number;
}

export interface SectionEventChange {
  label: string;
  changePercent: number;
  status: ChangeStatus;
}

/** SectionEvent is a commit at which something moved, or at which new series start. */
export interface SectionEvent {
  at: number;
  /** Any commit after this one, up to at, can be the cause. */
  previousAt: number;
  total: SectionEventChange | null;
  /** Largest change first, without the total. */
  changes: SectionEventChange[];
  /** How many benchmarks start a new series here, and what differs in their context. */
  newSeries: number;
  changedContext: string[];
}

export interface SectionData {
  commits: TrendCommit[];
  machines: SectionMachine[];
}

function matches(name: string, pattern: string): boolean {
  const parts = pattern.split("*").map((part) => part.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  return new RegExp(`^${parts.join(".*")}$`, "s").test(name);
}

/** labelOf shortens name to what sets it apart in its section: the part after
 * the last separator before the pattern's first *. Names that no pattern with a
 * common start covers stay whole. */
export function labelOf(name: string, patterns: readonly string[]): string {
  for (const pattern of patterns) {
    const start = /^.*[-/_.:]/s.exec(pattern.split("*")[0]!)?.[0];
    if (pattern.includes("*") && start !== undefined && matches(name, pattern)) return name.slice(start.length);
  }
  return name;
}

function median(values: readonly number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = sorted.length >> 1;
  return sorted.length % 2 === 1 ? sorted[middle]! : (sorted[middle - 1]! + sorted[middle]!) / 2;
}

export function changeStatus(changePercent: number, lessIsBetter: boolean | null): ChangeStatus {
  if (lessIsBetter === null || Math.abs(changePercent) < MIN_CHANGE_PERCENT) return "";
  return changePercent < 0 === lessIsBetter ? "improved" : "regressed";
}

/** SectionBenchmarks says what a section shows. The total has its own chart. */
export interface SectionBenchmarks {
  benchmarks: readonly string[];
  total?: string;
}

/** buildSection puts the trends of one or more machines on one list of commits.
 * Changes count from the baseline commit, or from the first one shown.
 * Benchmarks that no longer run are left out unless withEnded is set. */
export function buildSection(shown: SectionBenchmarks, trends: readonly Trends[], baseSha = "", withEnded = false): SectionData {
  const kept = trends.map((machine) => {
    const lastResult = new Map<string, number>();
    for (const { name, points } of machine.series) {
      lastResult.set(name, Math.max(lastResult.get(name) ?? -1, points.at(-1)?.commit ?? -1));
    }
    const runs = (name: string) => lastResult.get(name)! >= machine.commits.length - RECENT_COMMITS;
    return {
      machine,
      series: withEnded ? machine.series : machine.series.filter((series) => runs(series.name)),
      ended: [...lastResult.keys()].filter((name) => !runs(name)).length,
    };
  });
  const bySha = new Map<string, TrendCommit>();
  for (const { machine, series } of kept) {
    for (const { points } of series) {
      for (const point of points) bySha.set(machine.commits[point.commit]!.sha, machine.commits[point.commit]!);
    }
  }
  const commits = [...bySha.values()].sort(
    (a, b) => Date.parse(a.timestamp) - Date.parse(b.timestamp) || (a.sha < b.sha ? -1 : 1),
  );
  const position = new Map(commits.map((commit, at) => [commit.sha, at]));
  const base = baseSha === "" ? 0 : Math.max(0, commits.findIndex((commit) => commit.sha.startsWith(baseSha)));

  const machines = kept.map(({ machine, series, ended }): SectionMachine => {
    const at = machine.commits.map((commit) => position.get(commit.sha) ?? -1);
    const byName = new Map<string, TrendSeries[]>();
    for (const one of series) byName.set(one.name, [...(byName.get(one.name) ?? []), one]);
    const all = [...byName].map(([name, group]) => buildRow(labelOf(name, shown.benchmarks), name, group, at, base));
    const total = all.find((row) => (shown.total ? row.name === shown.total : row.label.toLowerCase() === TOTAL_LABEL)) ?? null;
    const measured = at.filter((index) => index >= 0);
    return {
      name: machine.hardware,
      total,
      rows: all.filter((row) => row !== total).sort((a, b) => a.label.localeCompare(b.label, "en", { numeric: true })),
      olderCommits: machine.older_commits,
      ended,
      newestAt: measured.at(-1) ?? null,
      measuredCommits: measured.length,
    };
  });
  return { commits, machines };
}

function buildRow(label: string, name: string, series: TrendSeries[], at: number[], base: number): SectionRow {
  const pieces = series.map((one): SectionPiece => ({
    fingerprint: one.history_fingerprint,
    context: one.context,
    points: one.points.map((point) => ({ at: at[point.commit]!, value: point.value, resultId: point.result_id })),
    steps: one.steps.map((step) => ({
      at: at[step.commit]!,
      previousAt: at[step.previous_commit]!,
      changePercent: step.change_percent,
      status: step.status,
    })),
  }));
  // The piece with the newest result is the current one, even if an older one ran beside it for a while.
  pieces.sort((a, b) => (a.points.at(-1)?.at ?? -1) - (b.points.at(-1)?.at ?? -1));
  const current = series.find((one) => one.history_fingerprint === pieces.at(-1)?.fingerprint);
  const row: SectionRow = {
    label, name, unit: current?.unit ?? null, lessIsBetter: current?.less_is_better ?? null, pieces,
    now: null, changePercent: null, changeStatus: "",
  };
  const points = pieces.at(-1)?.points ?? [];
  if (points.length === 0) return row;
  row.now = median(points.slice(-LEVEL_RESULTS).map((point) => point.value));
  const since = points.filter((point) => point.at >= base);
  if (since.length < 2) return row;
  const before = median(since.slice(0, LEVEL_RESULTS).map((point) => point.value));
  if (before !== 0) {
    row.changePercent = ((row.now - before) / Math.abs(before)) * 100;
    row.changeStatus = changeStatus(row.changePercent, row.lessIsBetter);
  }
  return row;
}

/** ratioSpan is the largest range of any row, as the logarithm of high over low.
 * Charts that all span this much compare by eye. */
export function ratioSpan(rows: readonly SectionRow[]): number {
  return Math.max(0, ...rows.map((row) => {
    const values = row.pieces.flatMap((piece) => piece.points.map((point) => point.value));
    return values.length > 0 && values.every((value) => value > 0) ? Math.log(Math.max(...values) / Math.min(...values)) : 0;
  }));
}

/** sortByChange puts the largest change first, whatever its direction. */
export function sortByChange(rows: readonly SectionRow[]): SectionRow[] {
  return [...rows].sort((a, b) => Math.abs(b.changePercent ?? 0) - Math.abs(a.changePercent ?? 0));
}

/** sectionEvents lists the commits at which a machine's benchmarks moved, newest first. */
export function sectionEvents(machine: SectionMachine): SectionEvent[] {
  const events = new Map<number, SectionEvent>();
  const eventAt = (at: number, previousAt: number): SectionEvent => {
    const event = events.get(at) ?? {
      at, previousAt, total: null, changes: [], newSeries: 0, changedContext: [],
    };
    event.previousAt = Math.min(event.previousAt, previousAt);
    events.set(at, event);
    return event;
  };
  for (const row of machine.total === null ? machine.rows : [machine.total, ...machine.rows]) {
    row.pieces.forEach((piece, i) => {
      for (const step of piece.steps) {
        const change = { label: row.label, changePercent: step.changePercent, status: step.status };
        const event = eventAt(step.at, step.previousAt);
        if (row === machine.total) event.total = change;
        else event.changes.push(change);
      }
      const previous = row.pieces[i - 1];
      const start = piece.points[0]?.at;
      if (previous === undefined || start === undefined) return;
      const event = eventAt(start, previous.points.filter((point) => point.at < start).at(-1)?.at ?? start);
      event.newSeries += 1;
      event.changedContext = [...new Set([...event.changedContext, ...changedKeys(previous.context, piece.context)])].sort();
    });
  }
  for (const event of events.values()) {
    event.changes.sort((a, b) => Math.abs(b.changePercent) - Math.abs(a.changePercent));
  }
  return [...events.values()].sort((a, b) => b.at - a.at);
}

function changedKeys(before: Record<string, unknown>, after: Record<string, unknown>): string[] {
  return [...new Set([...Object.keys(before), ...Object.keys(after)])].filter(
    (key) => JSON.stringify(before[key]) !== JSON.stringify(after[key]),
  );
}

export interface BenchmarkGroup {
  repository: string;
  pattern: string;
  benchmarks: number;
  machines: string[];
  regressed: number;
  improved: number;
  latestCommit: string;
}

/** findGroups groups benchmarks whose names differ only after their last
 * separator, such as section-q01 and section-q02. */
export function findGroups(benchmarks: readonly BenchmarkListItem[]): BenchmarkGroup[] {
  const groups = new Map<string, BenchmarkGroup & { names: Set<string> }>();
  for (const benchmark of benchmarks) {
    const start = /^.*[-/_.:](?=[^-/_.:]+$)/s.exec(benchmark.name)?.[0];
    if (start === undefined || start.includes("*")) continue;
    const key = JSON.stringify([benchmark.repository, start]);
    const group = groups.get(key) ?? {
      repository: benchmark.repository, pattern: `${start}*`, benchmarks: 0, machines: [],
      regressed: 0, improved: 0, latestCommit: "", names: new Set<string>(),
    };
    group.names.add(benchmark.name);
    group.machines = [...new Set([...group.machines, ...(benchmark.machine_names ?? [])])].sort();
    if (benchmark.status === "regressed") group.regressed += 1;
    if (benchmark.status === "improved") group.improved += 1;
    if (benchmark.latest_commit_timestamp > group.latestCommit) group.latestCommit = benchmark.latest_commit_timestamp;
    groups.set(key, group);
  }
  return [...groups.values()]
    .filter((group) => group.names.size >= MIN_GROUP_BENCHMARKS)
    .map(({ names, ...group }) => ({ ...group, benchmarks: names.size }))
    .sort((a, b) => (a.latestCommit < b.latestCommit ? 1 : a.latestCommit > b.latestCommit ? -1 : a.pattern < b.pattern ? -1 : 1));
}

const GITHUB_REPOSITORY = /^https:\/\/github\.com\/[^/]+\/[^/]+?(?:\.git)?\/?$/;

/** githubLink returns a page of a GitHub repository, or null for another host. */
export function githubLink(repository: string, ...path: string[]): string | null {
  if (!GITHUB_REPOSITORY.test(repository)) return null;
  return `${repository.replace(/(?:\.git)?\/?$/, "")}/${path.map(encodeURIComponent).join("/")}`;
}

/** splitTitle separates the pull request number that GitHub adds to a squash
 * merge's title. */
export function splitTitle(title: string): { text: string; pullRequest: string | null } {
  const match = /^(.*) \(#(\d+)\)$/.exec(title);
  return match === null ? { text: title, pullRequest: null } : { text: match[1]!, pullRequest: match[2]! };
}
