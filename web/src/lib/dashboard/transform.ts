import type { BenchmarkListItem, Release, TrendCommit, Trends, TrendSeries } from "../api/benchdb";

export type ChangeStatus = "improved" | "regressed" | "";

/** A change smaller than this many percent is shown without a verdict. It is the
 * smallest step the server reports. */
export const MIN_CHANGE_PERCENT = 3;
/** The share by which a calculated percentage can miss a limit that it is exactly
 * at, so 3% has the same verdict in seconds as in nanoseconds. As on the server. */
const ROUNDING = 1e-12;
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
  /** How many commits after previousAt, up to at, can be the cause, or null when unknown. */
  candidates: number | null;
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
  /** Name, tags, and unit. Benchmarks that differ in one of them are never drawn as one. */
  key: string;
  /** The part of the name that the pattern leaves open, and what else sets the
   * benchmark apart from others in its section. */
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
  /** The commits with a result, oldest first. */
  measured: number[];
  /** When the oldest loaded commit landed, whether or not its results are shown.
   * Null if no older commits were left out. */
  loadedFrom: number | null;
}

/** ReleaseMark is the place of one or more releases in a machine's charts. */
export interface ReleaseMark {
  at: number;
  /** Oldest first. */
  releases: { version: string; sha: string; /** False for a release that the machine has not measured. */ measured: boolean }[];
}

export interface SectionEventChange {
  key: string;
  label: string;
  changePercent: number;
  status: ChangeStatus;
}

/** SectionEvent is a range of commits in which something moved, or at whose end new
 * series start. Changes that lie in different ranges are different events. */
export interface SectionEvent {
  at: number;
  /** Any commit after this one, up to at, can be the cause. */
  previousAt: number;
  /** How many commits that are. With 1, the commit at the end is the cause. Null when unknown. */
  candidates: number | null;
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
  /** The chosen baseline, or null without one or when it is not among the commits. */
  baseAt: number | null;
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
  if (lessIsBetter === null || Math.abs(changePercent) < MIN_CHANGE_PERCENT * (1 - ROUNDING)) return "";
  return changePercent < 0 === lessIsBetter ? "improved" : "regressed";
}

function keyOf({ name, tags, unit }: TrendSeries): string {
  return JSON.stringify([name, Object.entries(tags).sort(([a], [b]) => (a < b ? -1 : 1)), unit]);
}

/** labelsOf gives each benchmark of a section a label of its own. */
function labelsOf(series: readonly TrendSeries[], patterns: readonly string[]): Map<string, string> {
  const byKey = new Map(series.map((one) => [keyOf(one), one]));
  const names = new Map<string, Set<string>>();
  const sameName = new Map<string, TrendSeries[]>();
  for (const one of byKey.values()) {
    const short = labelOf(one.name, patterns);
    names.set(short, (names.get(short) ?? new Set()).add(one.name));
    sameName.set(one.name, [...(sameName.get(one.name) ?? []), one]);
  }
  return new Map([...byKey].map(([key, one]) => {
    const short = labelOf(one.name, patterns);
    const others = sameName.get(one.name)!;
    const differs = (read: (other: TrendSeries) => unknown) => new Set(others.map((other) => JSON.stringify(read(other)))).size > 1;
    const tags = [...new Set(others.flatMap((other) => Object.keys(other.tags)))].sort()
      .filter((tag) => one.tags[tag] !== undefined && differs((other) => other.tags[tag]))
      .map((tag) => `${tag}=${typeof one.tags[tag] === "string" ? one.tags[tag] : JSON.stringify(one.tags[tag])}`);
    const unit = one.unit !== null && differs((other) => other.unit) ? [`in ${one.unit}`] : [];
    return [key, [names.get(short)!.size > 1 ? one.name : short, ...tags, ...unit].join(" ")];
  }));
}

/** SectionBenchmarks says what a section shows. The total has its own chart. */
export interface SectionBenchmarks {
  benchmarks: readonly string[];
  total?: string;
}

/** buildSection puts the trends of one or more machines on one list of commits.
 * Changes count from the baseline commit, or without one from the first one
 * shown. A baseline that is not among the commits gives no changes.
 * Benchmarks that no longer run are left out unless withEnded is set. */
export function buildSection(shown: SectionBenchmarks, trends: readonly Trends[], baseSha = "", withEnded = false): SectionData {
  const kept = trends.map((machine) => {
    const lastResult = new Map<string, number>();
    for (const series of machine.series) {
      const key = keyOf(series);
      lastResult.set(key, Math.max(lastResult.get(key) ?? -1, series.points.at(-1)?.commit ?? -1));
    }
    const runs = (key: string) => lastResult.get(key)! >= machine.commits.length - RECENT_COMMITS;
    return {
      machine,
      series: withEnded ? machine.series : machine.series.filter((series) => runs(keyOf(series))),
      ended: [...lastResult.keys()].filter((key) => !runs(key)).length,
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
  const found = baseSha === "" ? -1 : commits.findIndex((commit) => commit.sha.startsWith(baseSha));
  const baseAt = found < 0 ? null : found;
  const base = baseSha === "" ? 0 : baseAt;
  const labels = labelsOf(kept.flatMap(({ series }) => series), shown.benchmarks);

  const machines = kept.map(({ machine, series, ended }): SectionMachine => {
    const at = machine.commits.map((commit) => position.get(commit.sha) ?? -1);
    const byKey = new Map<string, TrendSeries[]>();
    for (const one of series) byKey.set(keyOf(one), [...(byKey.get(keyOf(one)) ?? []), one]);
    const all = [...byKey].sort(([a], [b]) => (a < b ? -1 : 1)).map(([key, group]) => buildRow(key, labels.get(key)!, group, at, base));
    const total = all.find((row) => (shown.total ? row.name === shown.total : row.label.toLowerCase() === TOTAL_LABEL)) ?? null;
    const measured = [...new Set(series.flatMap(({ points }) => points.map((point) => at[point.commit]!)))].sort((a, b) => a - b);
    return {
      name: machine.hardware,
      total,
      rows: all.filter((row) => row !== total).sort((a, b) => a.label.localeCompare(b.label, "en", { numeric: true })),
      olderCommits: machine.older_commits,
      ended,
      newestAt: measured.at(-1) ?? null,
      measured,
      loadedFrom: machine.older_commits && machine.commits[0] !== undefined ? Date.parse(machine.commits[0].timestamp) : null,
    };
  });
  return { commits, machines, baseAt };
}

/** releaseMarks places each release at its commit, or at the next one that the
 * machine has measured. Releases before the first or after the last commit
 * have no place. Nor have those before the machine's oldest loaded one if it has
 * older ones: one of them can be the next. */
export function releaseMarks(
  releases: readonly Release[], commits: readonly TrendCommit[], { measured, loadedFrom }: Pick<SectionMachine, "measured" | "loadedFrom">,
): ReleaseMark[] {
  const marks = new Map<number, ReleaseMark>();
  const has = new Set(measured);
  if (commits.length === 0) return [];
  const from = Math.max(Date.parse(commits[0]!.timestamp), loadedFrom ?? -Infinity);
  for (const release of [...releases].sort((a, b) => Date.parse(a.committed_at) - Date.parse(b.committed_at))) {
    const time = Date.parse(release.committed_at);
    if (time < from) continue;
    const own = commits.findIndex((commit) => commit.sha === release.commit_sha);
    const at = has.has(own) ? own : measured.find((index) => (own < 0 ? Date.parse(commits[index]!.timestamp) >= time : index > own));
    if (at === undefined) continue;
    const mark = marks.get(at) ?? { at, releases: [] };
    mark.releases.push({ version: release.version, sha: release.commit_sha, measured: at === own });
    marks.set(at, mark);
  }
  return [...marks.values()].sort((a, b) => a.at - b.at);
}

/** releaseHint says what a mark stands for, and where it is not the release itself. */
export function releaseHint({ releases }: ReleaseMark): string {
  return releases.map(({ version, sha, measured }) =>
    `${version} · ${sha.slice(0, 8)}${measured ? "" : ", not measured by the benchmarks shown. This is the next commit that they measured."}`).join("\n");
}

/** releaseNotes says which releases the machines mark at a commit, naming the
 * machines where they do not all say the same. */
export function releaseNotes(marks: readonly { machine: string; mark: ReleaseMark | null }[]): string[] {
  const hints = marks.map(({ machine, mark }) => ({ machine, hint: mark === null ? "" : releaseHint(mark).replaceAll("\n", ", ") }));
  if (new Set(hints.map(({ hint }) => hint)).size === 1) return hints[0]!.hint === "" ? [] : [hints[0]!.hint];
  return hints.filter(({ hint }) => hint !== "").map(({ machine, hint }) => `${machine}: ${hint}`);
}

function buildRow(key: string, label: string, series: TrendSeries[], at: number[], base: number | null): SectionRow {
  const pieces = series.map((one): SectionPiece => ({
    fingerprint: one.history_fingerprint,
    context: one.context,
    points: one.points.map((point) => ({ at: at[point.commit]!, value: point.value, resultId: point.result_id })),
    steps: one.steps.map((step) => ({
      at: at[step.commit]!,
      previousAt: at[step.previous_commit]!,
      candidates: step.candidates,
      changePercent: step.change_percent,
      status: step.status,
    })),
  }));
  // The piece with the newest result is the current one, even if an older one ran beside it for a while.
  pieces.sort((a, b) => (a.points.at(-1)?.at ?? -1) - (b.points.at(-1)?.at ?? -1));
  const current = series.find((one) => one.history_fingerprint === pieces.at(-1)!.fingerprint)!;
  const row: SectionRow = {
    key, label, name: current.name, unit: current.unit, lessIsBetter: current.less_is_better, pieces,
    now: null, changePercent: null, changeStatus: "",
  };
  const points = pieces.at(-1)?.points ?? [];
  if (points.length === 0) return row;
  row.now = median(points.slice(-LEVEL_RESULTS).map((point) => point.value));
  const since = base === null ? [] : points.filter((point) => point.at >= base);
  // With fewer results, the first and the newest level are the same ones, or the newest reaches behind the baseline.
  if (since.length <= LEVEL_RESULTS) return row;
  const before = median(since.slice(0, LEVEL_RESULTS).map((point) => point.value));
  if (before !== 0) {
    row.changePercent = ((row.now - before) / Math.abs(before)) * 100;
    row.changeStatus = changeStatus(row.changePercent, row.lessIsBetter);
  }
  return row;
}

/** resultAt finds a row's result at a commit, and the one before it in the same
 * piece. Where two pieces have one, the current piece counts. */
export function resultAt(row: SectionRow, at: number): { point: SectionPoint; previous: SectionPoint | null } | null {
  for (const { points } of [...row.pieces].reverse()) {
    const i = points.findIndex((point) => point.at === at);
    if (i >= 0) return { point: points[i]!, previous: points[i - 1] ?? null };
  }
  return null;
}

/** ratioSpan is the largest range of any row, as the logarithm of high over low.
 * Charts that all span this much compare by eye. */
export function ratioSpan(rows: readonly SectionRow[]): number {
  return Math.max(0, ...rows.map((row) => {
    const values = row.pieces.flatMap((piece) => piece.points.map((point) => point.value));
    return values.length > 0 && values.every((value) => value > 0) ? Math.log(Math.max(...values)) - Math.log(Math.min(...values)) : 0;
  }));
}

/** sortByChange puts the largest change first, whatever its direction. */
export function sortByChange(rows: readonly SectionRow[]): SectionRow[] {
  return [...rows].sort((a, b) => Math.abs(b.changePercent ?? 0) - Math.abs(a.changePercent ?? 0));
}

/** sectionEvents lists the ranges of commits in which a machine's benchmarks moved, newest first. */
export function sectionEvents(machine: SectionMachine): SectionEvent[] {
  const events = new Map<string, SectionEvent>();
  const eventIn = (previousAt: number, at: number): SectionEvent => {
    const key = `${previousAt} ${at}`;
    const event = events.get(key) ?? { at, previousAt, candidates: null, total: null, changes: [], newSeries: 0, changedContext: [] };
    events.set(key, event);
    return event;
  };
  for (const row of machine.total === null ? machine.rows : [machine.total, ...machine.rows]) {
    const byStart = [...row.pieces].sort((a, b) => (a.points[0]?.at ?? -1) - (b.points[0]?.at ?? -1));
    byStart.forEach((piece, i) => {
      for (const step of piece.steps) {
        const change = { key: row.key, label: row.label, changePercent: step.changePercent, status: step.status };
        const event = eventIn(step.previousAt, step.at);
        event.candidates = step.candidates;
        if (row === machine.total) event.total = change;
        else event.changes.push(change);
      }
      const previous = byStart[i - 1];
      const start = piece.points[0]?.at;
      if (previous === undefined || start === undefined) return;
      const event = eventIn(previous.points.filter((point) => point.at < start).at(-1)?.at ?? start, start);
      event.newSeries += 1;
      event.changedContext = [...new Set([...event.changedContext, ...changedKeys(previous.context, piece.context)])].sort();
    });
  }
  for (const event of events.values()) {
    event.changes.sort((a, b) => Math.abs(b.changePercent) - Math.abs(a.changePercent));
  }
  return [...events.values()].sort((a, b) => b.at - a.at || b.previousAt - a.previousAt);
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
