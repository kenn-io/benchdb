import { appURL, basePath } from "./base-path";
import type { RangeSelection } from "@kenn-io/kit-ui";

export interface LeafRoute {
  name: "series-leaf";
  resultId: string;
  query: TrendQuery;
}

export interface TrendRoute {
  name: "trend";
  fingerprint: string;
  query: TrendQuery;
}

export interface BenchmarkTrendRoute {
  name: "benchmark-trend";
  benchmarkId: string;
  query: TrendQuery;
}

export interface ResultRoute {
  name: "result";
  resultId: string;
}

export interface ResultListQuery {
  runID: string;
  batchID: string;
  runReason: string;
  earliestTimestamp: string;
  latestTimestamp: string;
}

export interface ResultListRoute {
  name: "results-list";
  query: ResultListQuery;
}

export interface RunRoute {
  name: "run";
  runId: string;
}

export interface BatchRoute {
  name: "batch";
  batchId: string;
}

export interface NotFoundRoute {
  name: "not-found";
}

export interface HomeQuery {
  repository: string;
  q: string;
  offset: number;
  attention: boolean;
}

export interface HomeRoute {
  name: "home";
  query: HomeQuery;
}

export interface AccountRoute {
  name: "account";
}

export interface StorageRoute {
  name: "storage";
}

export type CIReportBaseline = "" | "fork_point" | "parent" | "latest_default";

export interface CIReportQuery {
  evaluation?: number;
  saved: boolean;
  repository: string;
  commit: string;
  runIDs: string;
  baselineRunIDs: string;
  baseline: CIReportBaseline;
  threshold: string;
  thresholdZ: string;
}

export interface CIReportRoute {
  name: "ci-report";
  query: CIReportQuery;
}

export type BrowseWindow = "all" | "30d" | "3mo" | "1y";
/** BrowseStatus filters the benchmark list by stored status; "" lists all. */
export type BrowseStatus = "" | "regressed" | "improved" | "stable" | "insufficient";

/** BrowseSort orders the loaded rows by a column and direction; "" keeps the
 * server's order, regressions first. */
export type BrowseSort =
  | ""
  | "name-asc" | "name-desc"
  | "svs-asc" | "svs-desc"
  | "points-asc" | "points-desc"
  | "commit-asc" | "commit-desc";

export interface BrowseQuery {
  q: string;
  hardware: string;
  repository: string;
  window: BrowseWindow;
  status: BrowseStatus;
  view: "table" | "charts";
  /** View preferences: they reorder or rescale loaded rows without a refetch. */
  sort: BrowseSort;
  yAxis: "observed" | "zero";
}

export interface BrowseRoute {
  name: "browse";
  query: BrowseQuery;
}

export type ChartSort = "name" | "change";
export type ChartRange = "own" | "same";

/** DashboardView is what a reader can change on a dashboard's page. Empty
 * machines and null commits leave the choice to the definition. */
export interface DashboardView {
  /** One or two. */
  machines: string[];
  commits: number | null;
  /** Changes count from this commit, or from the first one shown. */
  base: string;
  sort: ChartSort;
  range: ChartRange;
  /** Mark the releases in the charts. */
  releases: boolean;
}

/** DashboardsRoute lists the dashboards of one project, or of all. */
export interface DashboardsRoute {
  name: "dashboards";
  repository: string;
}

/** DashboardRoute shows a saved dashboard, or a group of benchmarks that the
 * address names itself. */
export interface DashboardRoute {
  name: "dashboard";
  dashboard: string | null;
  group: { repository: string; benchmarks: string[] } | null;
  view: DashboardView;
}

export type Route =
  | HomeRoute
  | DashboardsRoute
  | DashboardRoute
  | AccountRoute
  | StorageRoute
  | BrowseRoute
  | LeafRoute
  | TrendRoute
  | BenchmarkTrendRoute
  | RunRoute
  | BatchRoute
  | ResultListRoute
  | ResultRoute
  | CompareRoute
  | CIReportRoute
  | NotFoundRoute;

export type TrendSigma = 1 | 2 | 3 | 5;
export type TrendYAxis = "zero" | "observed";

export interface TrendQuery {
  range: RangeSelection;
  sigma: TrendSigma;
  yAxis: TrendYAxis;
}

export const DEFAULT_TREND_QUERY: TrendQuery = {
  range: { mode: "relative", days: 90 },
  sigma: 2,
  yAxis: "zero",
};

const TREND_SIGMAS: readonly TrendSigma[] = [1, 2, 3, 5];
const TREND_CALENDAR_UNITS = ["day", "week", "month"] as const;

/** parseTrendQuery is total: absent params and unknown values fall back to the
 * defaults (90-day range, 2 sigma band). */
export function parseTrendQuery(search: string): TrendQuery {
  const params = new URLSearchParams(search);
  const sigma = Number(params.get("sigma"));
  return {
    range: parseTrendRange(params),
    sigma: TREND_SIGMAS.includes(sigma as TrendSigma) ? (sigma as TrendSigma) : 2,
    yAxis: params.get("y_axis") === "observed" ? "observed" : "zero",
  };
}

/** formatTrendQuery renders the canonical search string, omitting defaults so a
 * pristine trend URL stays bare and shared links carry only changed controls. */
export function formatTrendQuery(query: TrendQuery): string {
  const params = new URLSearchParams();
  const { range } = query;
  if (range.mode === "relative") {
    if (range.days !== 90) {
      params.set("range", relativeRangeParam(range.days));
    }
  } else if (range.mode === "calendar") {
    params.set("range", range.unit);
    params.set("date", range.anchor);
  } else {
    params.set("range", "custom");
    params.set("from", range.from);
    params.set("to", range.to);
  }
  if (query.sigma !== 2) params.set("sigma", String(query.sigma));
  if (query.yAxis !== "zero") params.set("y_axis", query.yAxis);
  const s = params.toString();
  return s === "" ? "" : `?${s}`;
}

function parseTrendRange(params: URLSearchParams): RangeSelection {
  const value = params.get("range");
  if (value === null) return DEFAULT_TREND_QUERY.range;
  if (value === "all") return { mode: "relative", days: 0 };
  if (value === "1y") return { mode: "relative", days: 365 };

  const relative = /^(\d+)d$/.exec(value);
  if (relative !== null) {
    const days = Number(relative[1]);
    if (Number.isSafeInteger(days) && days > 0) {
      return { mode: "relative", days };
    }
    return DEFAULT_TREND_QUERY.range;
  }

  if (TREND_CALENDAR_UNITS.includes(value as (typeof TREND_CALENDAR_UNITS)[number])) {
    const anchor = params.get("date");
    if (isISODate(anchor)) {
      return {
        mode: "calendar",
        unit: value as (typeof TREND_CALENDAR_UNITS)[number],
        anchor,
      };
    }
    return DEFAULT_TREND_QUERY.range;
  }

  if (value === "custom") {
    const from = params.get("from");
    const to = params.get("to");
    if (isISODate(from) && isISODate(to) && from <= to) {
      return { mode: "custom", from, to };
    }
  }
  return DEFAULT_TREND_QUERY.range;
}

function relativeRangeParam(days: number): string {
  if (days === 0) return "all";
  if (days === 365) return "1y";
  return `${days}d`;
}

function isISODate(value: string | null): value is string {
  if (value === null || !/^\d{4}-\d{2}-\d{2}$/.test(value)) return false;
  const parsed = new Date(`${value}T00:00:00Z`);
  return !Number.isNaN(parsed.getTime()) && parsed.toISOString().slice(0, 10) === value;
}

export interface CompareQuery {
  baseline: string;
  contender: string;
  threshold: number | null;
  thresholdZ: number | null;
}

export interface CompareRoute {
  name: "compare";
  query: CompareQuery;
}

/** parseCompareQuery is total: missing ids become "" (the page renders a
 * pick-two explainer, not an error) and thresholds become null, meaning "use
 * the server defaults" (5% / 2 sigma). Only finite positive numbers survive,
 * so junk never reaches the API. */
export function parseCompareQuery(search: string): CompareQuery {
  const params = new URLSearchParams(search);
  return {
    baseline: params.get("baseline") ?? "",
    contender: params.get("contender") ?? "",
    threshold: positiveOrNull(params.get("threshold")),
    thresholdZ: positiveOrNull(params.get("threshold_z")),
  };
}

const CI_BASELINES: readonly CIReportBaseline[] = ["fork_point", "parent", "latest_default"];

export function parseCIReportQuery(search: string): CIReportQuery {
  const params = new URLSearchParams(search);
  const baseline = params.get("baseline") ?? "";
  return {
    saved: params.get("saved") === "true",
    ...(params.has("evaluation") ? { evaluation: Number(params.get("evaluation")) } : {}),
    repository: params.get("repository") ?? "",
    commit: params.get("commit_sha") ?? params.get("commit") ?? "",
    runIDs: params.get("run_ids") ?? "",
    baselineRunIDs: params.get("baseline_run_ids") ?? "",
    baseline: CI_BASELINES.includes(baseline as CIReportBaseline) ? (baseline as CIReportBaseline) : "",
    threshold: params.get("threshold") ?? "",
    thresholdZ: params.get("threshold_z") ?? "",
  };
}

function positiveOrNull(raw: string | null): number | null {
  if (raw === null) {
    return null;
  }
  const n = Number(raw);
  return Number.isFinite(n) && n > 0 ? n : null;
}

/** formatCompareQuery renders the canonical search string, omitting empty ids
 * and null thresholds so default-threshold links stay minimal. */
export function formatCompareQuery(query: CompareQuery): string {
  const params = new URLSearchParams();
  if (query.baseline !== "") params.set("baseline", query.baseline);
  if (query.contender !== "") params.set("contender", query.contender);
  if (query.threshold !== null) params.set("threshold", String(query.threshold));
  if (query.thresholdZ !== null) params.set("threshold_z", String(query.thresholdZ));
  const s = params.toString();
  return s === "" ? "" : `?${s}`;
}

export const DEFAULT_BROWSE_QUERY: BrowseQuery = {
  q: "",
  hardware: "",
  repository: "",
  window: "all",
  status: "",
  view: "table",
  sort: "",
  yAxis: "observed",
};
export const DEFAULT_HOME_QUERY: HomeQuery = { repository: "", q: "", offset: 0, attention: false };
export const DEFAULT_RESULT_LIST_QUERY: ResultListQuery = {
  runID: "",
  batchID: "",
  runReason: "",
  earliestTimestamp: "",
  latestTimestamp: "",
};

const BROWSE_WINDOWS: readonly BrowseWindow[] = ["all", "30d", "3mo", "1y"];
const BROWSE_STATUSES: readonly BrowseStatus[] = ["regressed", "improved", "stable", "insufficient"];
const BROWSE_SORTS: readonly BrowseSort[] = [
  "name-asc", "name-desc", "svs-asc", "svs-desc", "points-asc", "points-desc", "commit-asc", "commit-desc",
];

export function parseHomeQuery(search: string): HomeQuery {
  const params = new URLSearchParams(search);
  const offset = Number(params.get("offset"));
  return {
    repository: params.get("repository") ?? "",
    q: (params.get("q") ?? "").trim(),
    offset: Number.isSafeInteger(offset) && offset > 0 && offset <= 2147483647 ? offset : 0,
    attention: params.get("attention") === "1",
  };
}

export function formatHomeQuery(query: Partial<HomeQuery>): string {
  const params = new URLSearchParams();
  if (query.repository) params.set("repository", query.repository);
  if (query.q) params.set("q", query.q);
  if (query.offset) params.set("offset", String(query.offset));
  if (query.attention) params.set("attention", "1");
  const s = params.toString();
  return s === "" ? "" : `?${s}`;
}

/** parseBrowseQuery is total: absent params and unknown window/status/view values
 * fall back to the defaults, so a hand-edited URL can never produce an invalid route. */
export function parseBrowseQuery(search: string): BrowseQuery {
  const params = new URLSearchParams(search);
  const window = params.get("window");
  const status = params.get("status");
  const sort = params.get("sort");
  return {
    q: params.get("q") ?? "",
    hardware: params.get("hardware") ?? "",
    repository: params.get("repository") ?? "",
    window: BROWSE_WINDOWS.includes(window as BrowseWindow) ? (window as BrowseWindow) : "all",
    status: BROWSE_STATUSES.includes(status as BrowseStatus) ? (status as BrowseStatus) : "",
    view: params.get("view") === "charts" ? "charts" : "table",
    sort: BROWSE_SORTS.includes(sort as BrowseSort) ? (sort as BrowseSort) : "",
    yAxis: params.get("y") === "zero" ? "zero" : "observed",
  };
}

/** formatBrowseQuery renders the canonical search string, omitting defaults so
 * the browse URL stays bare and shared links carry the active filters and view. */
export function formatBrowseQuery(query: BrowseQuery): string {
  const params = new URLSearchParams();
  if (query.q !== "") params.set("q", query.q);
  if (query.hardware !== "") params.set("hardware", query.hardware);
  if (query.repository !== "") params.set("repository", query.repository);
  if (query.window !== "all") params.set("window", query.window);
  if (query.status !== "") params.set("status", query.status);
  if (query.view === "charts") params.set("view", "charts");
  if (query.sort !== "") params.set("sort", query.sort);
  if (query.yAxis === "zero") params.set("y", "zero");
  const s = params.toString();
  return s === "" ? "" : `?${s}`;
}

export const DASHBOARD_COMMITS: readonly number[] = [50, 100, 200, 500, 1000];

export const DEFAULT_DASHBOARD_VIEW: DashboardView = { machines: [], commits: null, base: "", sort: "name", range: "own", releases: true };

/** parseDashboardView is total: unknown values fall back to the defaults. */
export function parseDashboardView(search: string): DashboardView {
  const params = new URLSearchParams(search);
  const commits = Number(params.get("commits"));
  return {
    machines: [...new Set(params.getAll("hardware").filter((name) => name !== ""))],
    commits: Number.isInteger(commits) && commits >= 1 && commits <= 1000 ? commits : null,
    base: params.get("base") ?? "",
    sort: params.get("sort") === "change" ? "change" : "name",
    range: params.get("range") === "same" ? "same" : "own",
    releases: params.get("releases") !== "off",
  };
}

/** dashboardHref renders the canonical address without defaults. */
export function dashboardHref(target: Pick<DashboardRoute, "dashboard" | "group">, view: Partial<DashboardView> = {}): string {
  const params = new URLSearchParams();
  if (target.group !== null) {
    params.set("repository", target.group.repository);
    for (const name of target.group.benchmarks) params.append("benchmarks", name);
  }
  for (const machine of view.machines ?? []) params.append("hardware", machine);
  if (view.commits) params.set("commits", String(view.commits));
  if (view.base) params.set("base", view.base);
  if (view.sort === "change") params.set("sort", "change");
  if (view.range === "same") params.set("range", "same");
  if (view.releases === false) params.set("releases", "off");
  const search = params.size === 0 ? "" : `?${params}`;
  return `/dashboards${target.dashboard === null ? "" : `/${encodeURIComponent(target.dashboard)}`}${search}`;
}

export function dashboardsHref(repository: string): string {
  return `/dashboards${repository === "" ? "" : `?${new URLSearchParams({ repository })}`}`;
}

export function parseResultListQuery(search: string): ResultListQuery {
  const params = new URLSearchParams(search);
  return {
    runID: params.get("run_id") ?? "",
    batchID: params.get("batch_id") ?? "",
    runReason: params.get("run_reason") ?? "",
    earliestTimestamp: params.get("earliest_timestamp") ?? "",
    latestTimestamp: params.get("latest_timestamp") ?? "",
  };
}

export function formatResultListQuery(query: ResultListQuery): string {
  const params = new URLSearchParams();
  if (query.runID !== "") params.set("run_id", query.runID);
  if (query.batchID !== "") params.set("batch_id", query.batchID);
  if (query.runReason !== "") params.set("run_reason", query.runReason);
  if (query.earliestTimestamp !== "") params.set("earliest_timestamp", query.earliestTimestamp);
  if (query.latestTimestamp !== "") params.set("latest_timestamp", query.latestTimestamp);
  const s = params.toString();
  return s === "" ? "" : `?${s}`;
}

/** NAVIGATE_EVENT notifies the shell that navigate() pushed an SPA history
 * entry; the shell re-resolves the route exactly as it does on popstate. */
export const NAVIGATE_EVENT = "benchdb:navigate";

export function navigate(url: string): void {
  history.pushState(null, "", appURL(url));
  window.dispatchEvent(new CustomEvent(NAVIGATE_EVENT));
}

/** interceptNavClick reports whether an anchor click should become an in-app
 * navigation: unmodified primary-button clicks only. Middle-click and
 * Cmd/Ctrl/Shift/Alt-click fall through to the browser's native new-tab /
 * new-window semantics. */
export function interceptNavClick(e: MouseEvent): boolean {
  return e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey;
}

// Result-entry leaf aliases. Their two-segment paths can never collide with the
// single-segment benchmark trend route ([^/]+ cannot span "by-result/<id>"),
// so the by-result alias is preserved by shape, not by match order.
const LEAF_PATTERNS: RegExp[] = [
  /^\/benchmarks\/history\/([^/]+)\/?$/,
  /^\/series\/by-result\/([^/]+)\/?$/,
];

const TREND_PATTERN = /^\/series\/([^/]+)\/?$/;
const BENCHMARK_TREND_PATTERN = /^\/benchmarks\/([^/]+)\/?$/;
const RUN_PATTERN = /^\/runs\/([^/]+)\/?$/;
const DASHBOARD_PATTERN = /^\/dashboards\/([^/]+)\/?$/;
const BATCH_PATTERN = /^\/batches\/([^/]+)\/?$/;
const RESULT_PATTERN = /^\/results\/([^/]+)\/?$/;
const RESULT_ALIAS_PATTERN = /^\/benchmark-results\/([^/]+)\/?$/;

/** decodePathSegment decodes a captured id, returning null for a malformed
 * percent-encoding so matchRoute stays total (never throws) — callers feed it
 * raw window.location.pathname, which can carry a bad %-sequence. */
function decodePathSegment(raw: string): string | null {
  try {
    return decodeURIComponent(raw);
  } catch {
    return null;
  }
}

export function matchRoute(pathname: string, search = ""): Route {
  const prefix = basePath();
  if (prefix) {
    if (!pathname.startsWith(prefix + "/")) return { name: "not-found" };
    pathname = pathname.slice(prefix.length);
  }
  if (pathname === "/" || pathname === "") {
    return { name: "home", query: parseHomeQuery(search) };
  }
  if (pathname === "/series" || pathname === "/series/") {
    return { name: "browse", query: parseBrowseQuery(search) };
  }
  if (pathname === "/dashboards" || pathname === "/dashboards/") {
    const params = new URLSearchParams(search);
    const repository = params.get("repository") ?? "";
    const benchmarks = params.getAll("benchmarks").map((name) => name.trim()).filter((name) => name !== "");
    if (repository === "" || benchmarks.length === 0) return { name: "dashboards", repository };
    return { name: "dashboard", dashboard: null, group: { repository, benchmarks }, view: parseDashboardView(search) };
  }
  const dashboard = DASHBOARD_PATTERN.exec(pathname);
  if (dashboard) {
    const name = decodePathSegment(dashboard[1]!);
    return name === null ? { name: "not-found" } : { name: "dashboard", dashboard: name, group: null, view: parseDashboardView(search) };
  }
  if (pathname === "/results" || pathname === "/results/") {
    return { name: "results-list", query: parseResultListQuery(search) };
  }
  if (pathname === "/compare" || pathname === "/compare/") {
    return { name: "compare", query: parseCompareQuery(search) };
  }
  if (pathname === "/account" || pathname === "/account/") {
    return { name: "account" };
  }
  if (pathname === "/storage" || pathname === "/storage/") {
    return { name: "storage" };
  }
  if (pathname === "/ci/report" || pathname === "/ci/report/") {
    return { name: "ci-report", query: parseCIReportQuery(search) };
  }
  const run = RUN_PATTERN.exec(pathname);
  if (run) {
    const runId = decodePathSegment(run[1]!);
    return runId === null ? { name: "not-found" } : { name: "run", runId };
  }
  const batch = BATCH_PATTERN.exec(pathname);
  if (batch) {
    const batchId = decodePathSegment(batch[1]!);
    return batchId === null ? { name: "not-found" } : { name: "batch", batchId };
  }
  for (const pattern of LEAF_PATTERNS) {
    const match = pattern.exec(pathname);
    if (match) {
      const resultId = decodePathSegment(match[1]!);
      return resultId === null
        ? { name: "not-found" }
        : { name: "series-leaf", resultId, query: parseTrendQuery(search) };
    }
  }
  const trend = TREND_PATTERN.exec(pathname);
  if (trend) {
    const fingerprint = decodePathSegment(trend[1]!);
    return fingerprint === null
      ? { name: "not-found" }
      : { name: "trend", fingerprint, query: parseTrendQuery(search) };
  }
  const benchmarkTrend = BENCHMARK_TREND_PATTERN.exec(pathname);
  if (benchmarkTrend) {
    const benchmarkId = decodePathSegment(benchmarkTrend[1]!);
    return benchmarkId === null
      ? { name: "not-found" }
      : { name: "benchmark-trend", benchmarkId, query: parseTrendQuery(search) };
  }
  const result = RESULT_PATTERN.exec(pathname) ?? RESULT_ALIAS_PATTERN.exec(pathname);
  if (result) {
    const resultId = decodePathSegment(result[1]!);
    return resultId === null ? { name: "not-found" } : { name: "result", resultId };
  }
  return { name: "not-found" };
}

const ROUTE_TITLES: Record<Route["name"], string> = {
  home: "Runs",
  account: "Account",
  storage: "Storage",
  browse: "Benchmarks",
  dashboards: "Dashboards",
  dashboard: "Dashboard",
  "series-leaf": "Benchmark trend",
  trend: "Benchmark trend",
  "benchmark-trend": "Benchmark trend",
  run: "Run",
  batch: "Batch",
  "results-list": "Results",
  result: "Result",
  compare: "Compare",
  "ci-report": "CI report",
  "not-found": "Not found",
};

/** pageTitle names the document for a route, so browser tabs, history, and
 * screen readers can tell pages apart. */
export function pageTitle(route: Route): string {
  let page = ROUTE_TITLES[route.name];
  if (route.name === "run") page = `Run ${route.runId}`;
  if (route.name === "batch") page = `Batch ${route.batchId}`;
  if (route.name === "result") page = `Result ${route.resultId}`;
  if (route.name === "dashboard") page = route.dashboard ?? route.group!.benchmarks.join(", ");
  return `${page} · BenchDB`;
}
