import type { BenchmarkListItem } from "../api/benchdb";
import { formatMeasurement, formatNumber } from "../format";
import { repositoryLabel } from "../repository";
import type { BrowseWindow } from "../router";

/** SeriesStatus is the wire enum (closed union in the generated schema). */
export type SeriesStatus = BenchmarkListItem["status"];

export interface BrowseRow {
  benchmarkId: string;
  name: string;
  repository: string;
  paramsText: string;
  machineNames: string[];
  latestSVS: number | null;
  unit: string | null;
  svsText: string;
  pointCount: number;
  status: SeriesStatus;
  /** The latest point's change from its history mean, in percent, on changeMachine. */
  changePercent: number | null;
  changeMachine: string | null;
  commitSha: string;
  commitTimestampMs: number;
  commitDateText: string;
  previewTracks: BrowsePreviewTrack[];
}

export interface BrowsePreviewPoint {
  chartMs: number;
  resultId: string;
  value: number;
  unit: string | null;
}

export interface BrowsePreviewTrack {
  machineName: string;
  points: BrowsePreviewPoint[];
}

/** formatSVS renders an SVS for dense tables: exact grouped integers and
 * compact decimal values with trailing zeros trimmed. */
export function formatSVS(value: number): string {
  return formatNumber(value);
}

/** formatDate renders a short local date; datetimes are UTC on the wire and
 * local-time conversion belongs here in the UI. locale is injectable for tests. */
export function formatDate(iso: string, locale?: string): string {
  return new Intl.DateTimeFormat(locale, { year: "numeric", month: "short", day: "numeric" }).format(
    new Date(iso),
  );
}

/** formatDateTime renders a local date and time, with the year unless it is this one. */
export function formatDateTime(ms: number, locale?: string): string {
  const date = new Date(ms);
  return new Intl.DateTimeFormat(locale, {
    ...(date.getFullYear() !== new Date().getFullYear() && { year: "numeric" }),
    month: "short",
    day: "numeric",
    hour: "numeric",
    minute: "2-digit",
  }).format(date);
}

/** tagsText joins tags as `k=v · k2=v2`, keys sorted for determinism. */
export function tagsText(tags: Record<string, unknown>, omit: string[] = []): string {
  const skip = new Set(omit);
  return Object.keys(tags)
    .filter((k) => !skip.has(k))
    .sort()
    .map((k) => `${k}=${String(tags[k])}`)
    .join(" · ");
}

export function toBrowseRows(items: BenchmarkListItem[], locale?: string): BrowseRow[] {
  return items.map((item) => {
    const svs = item.latest_single_value_summary;
    return {
      benchmarkId: item.benchmark_id,
      name: item.name,
      repository: item.repository,
      paramsText: tagsText(item.tags, ["name"]),
      machineNames: item.machine_names ?? [],
      latestSVS: svs,
      unit: item.unit,
      svsText: formatMeasurement(svs, item.unit),
      pointCount: item.point_count,
      status: item.status,
      changePercent: item.change_percent,
      changeMachine: item.change_machine,
      commitSha: item.latest_commit_sha.slice(0, 7),
      commitTimestampMs: Date.parse(item.latest_commit_timestamp),
      commitDateText: formatDate(item.latest_commit_timestamp, locale),
      previewTracks: (item.preview_tracks ?? []).map((track) => ({
        machineName: track.machine_name,
        points: (track.points ?? []).map((point) => ({
          chartMs: Date.parse(point.commit_timestamp),
          resultId: point.result_id,
          value: point.value,
          unit: point.unit,
        })),
      })),
    };
  });
}

/** mergeRows appends a later page. A benchmark whose status changed between
 * requests can come back on a later page; its newer row replaces the loaded
 * one instead of listing it twice. */
export function mergeRows(loaded: BrowseRow[], page: BrowseRow[]): BrowseRow[] {
  const incoming = new Map(page.map((row) => [row.benchmarkId, row]));
  const merged = loaded.map((row) => incoming.get(row.benchmarkId) ?? row);
  const loadedIds = new Set(loaded.map((row) => row.benchmarkId));
  return [...merged, ...page.filter((row) => !loadedIds.has(row.benchmarkId))];
}

export type SortKey = "name" | "svs" | "points" | "commit";

export interface SortSpec {
  key: SortKey;
  dir: "asc" | "desc";
}

const SORT_ACCESSORS: Record<SortKey, (r: BrowseRow) => string | number | null> = {
  name: (r) => r.name,
  svs: (r) => (r.latestSVS !== null && r.unit === "ns" ? r.latestSVS / 1e9 : r.latestSVS),
  points: (r) => r.pointCount,
  commit: (r) => r.commitTimestampMs,
};

/** unitGroup is the same for rows whose values compare. Times sort before any unit's name. */
function unitGroup(row: BrowseRow): string {
  return row.unit === "s" || row.unit === "ns" ? "" : (row.unit ?? "none");
}

const STATUS_ATTENTION: Record<SeriesStatus, number> = {
  regressed: 0,
  improved: 1,
  stable: 2,
  insufficient: 3,
};

/** sortRows orders the LOADED rows client-side. The default (null) puts
 * regressions first, then improvements, then the rest, each by name, so
 * related benchmarks such as `*-wall-time` and `*-cpu-time` stay together.
 * A null SVS sorts last in both directions. Sorting by value keeps units
 * together, times first, because a time and a size have no order. Pure: returns
 * a copy. */
export function sortRows(rows: BrowseRow[], sort: SortSpec | null): BrowseRow[] {
  if (sort === null) {
    return [...rows].sort((a, b) =>
      STATUS_ATTENTION[a.status] - STATUS_ATTENTION[b.status] || a.name.localeCompare(b.name),
    );
  }
  const get = SORT_ACCESSORS[sort.key];
  const dir = sort.dir === "asc" ? 1 : -1;
  return [...rows].sort((a, b) => {
    const av = get(a);
    const bv = get(b);
    if (av === null) return bv === null ? 0 : 1;
    if (bv === null) return -1;
    if (sort.key === "svs") {
      const units = unitGroup(a).localeCompare(unitGroup(b));
      if (units !== 0) return units;
    }
    if (typeof av === "string" && typeof bv === "string") return dir * av.localeCompare(bv);
    return dir * ((av as number) - (bv as number));
  });
}

const WINDOW_DAYS: Record<Exclude<BrowseWindow, "all">, number> = {
  "30d": 30,
  "3mo": 90,
  "1y": 365,
};

/** windowStartIso turns a window preset into the absolute UTC active_since the
 * endpoint takes; "all" means unconstrained (null). Presets are FIXED-LENGTH
 * rolling windows (30/90/365 days ending at now), not calendar-aligned months
 * or years: deterministic, DST-free, and shared with the trend's range presets
 * (windowPoints in series/transform.ts). now is injectable. */
export function windowStartIso(window: BrowseWindow, now: Date): string | null {
  if (window === "all") {
    return null;
  }
  return new Date(now.getTime() - WINDOW_DAYS[window] * 24 * 60 * 60 * 1000).toISOString();
}

export interface BrowseGroup {
  repository: string;
  label: string;
  rows: BrowseRow[];
}

/** groupByRepository splits ordered rows into one group per repository,
 * keeping each group's row order. Groups holding the most urgent status come
 * first, so a project with regressions leads; ties sort by label. */
export function groupByRepository(rows: BrowseRow[]): BrowseGroup[] {
  const groups = new Map<string, BrowseGroup & { attention: number }>();
  for (const row of rows) {
    let group = groups.get(row.repository);
    if (group === undefined) {
      group = { repository: row.repository, label: repositoryLabel(row.repository), rows: [], attention: Infinity };
      groups.set(row.repository, group);
    }
    group.rows.push(row);
    group.attention = Math.min(group.attention, STATUS_ATTENTION[row.status]);
  }
  return [...groups.values()]
    .sort((a, b) => a.attention - b.attention || a.label.localeCompare(b.label))
    .map(({ repository, label, rows: groupRows }) => ({ repository, label, rows: groupRows }));
}

/** comparePreviewPoints orders points the way the API picks a latest result:
 * by commit time, then by result ID. */
export function comparePreviewPoints(a: BrowsePreviewPoint, b: BrowsePreviewPoint): number {
  if (a.chartMs !== b.chartMs) return a.chartMs - b.chartMs;
  return a.resultId < b.resultId ? -1 : a.resultId > b.resultId ? 1 : 0;
}

/** latestPreviewPoint returns the point the API would report as latest. */
export function latestPreviewPoint(points: readonly BrowsePreviewPoint[]): BrowsePreviewPoint | undefined {
  let latest: BrowsePreviewPoint | undefined;
  for (const point of points) {
    if (latest === undefined || comparePreviewPoints(point, latest) > 0) latest = point;
  }
  return latest;
}

/** trackSummary describes one machine's plotted points for screen readers:
 * its latest value, and how many points span which range. It reads the
 * points in one pass, so a long history cannot exceed an argument limit. */
export function trackSummary(track: BrowsePreviewTrack): string | null {
  const latest = latestPreviewPoint(track.points);
  let min = Infinity;
  let max = -Infinity;
  for (const point of track.points) {
    min = Math.min(min, point.value);
    max = Math.max(max, point.value);
  }
  if (latest === undefined) return null;
  const unit = latest.unit;
  return `${track.machineName}: latest ${formatMeasurement(latest.value, unit)}, ` +
    `${track.points.length} results from ${formatMeasurement(min, unit)} to ${formatMeasurement(max, unit)}`;
}

/** formatChange renders a percent change with its sign, such as "+12.0%" or
 * "−3.2%", to one decimal below 100% and whole percents above. */
export function formatChange(percent: number): string {
  const digits = Math.abs(percent) >= 100 ? 0 : 1;
  const size = Math.abs(percent).toFixed(digits);
  if (Number(size) === 0) return `${size}%`;
  return `${percent > 0 ? "+" : "\u2212"}${size}%`;
}
