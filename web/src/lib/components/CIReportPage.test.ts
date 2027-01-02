import { getBenchDB } from "../api/benchdb";
import type { AxiosInstance } from "axios";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { beforeEach, describe, expect, it, vi } from "vitest";

import CIReportPage from "./CIReportPage.svelte";

const GET = vi.fn();
const POST = vi.fn();
vi.mock("../api/client", () => ({
  createBenchDBClient: () => (getBenchDB({ get: GET, post: POST } as unknown as AxiosInstance)),
}));

const QUERY = {
  saved: false,
  repository: "https://github.com/benchdb/demo",
  commit: "c4",
  runIDs: "ci-run",
  baselineRunIDs: "",
  baseline: "fork_point" as const,
  threshold: "",
  thresholdZ: "",
};

it("opens a saved report without requesting a live comparison", async () => {
  GET.mockResolvedValue({ status: 200, data: { ...report, evaluated_at: "2026-09-30T12:00:00Z", analysis_version: 1 } });
  render(CIReportPage, { props: { query: { ...QUERY, saved: true } } });
  await screen.findByText("lookback regression detected");
  expect(GET.mock.calls.map((call) => call[0])).toEqual(expect.arrayContaining(["/api/ci/reports/ci-run", "/api/auth/capabilities"]));
  expect(GET.mock.calls.some((call) => call[0] === "/api/ci/report")).toBe(false);
  expect(screen.getByText(/Saved report/)).toBeInTheDocument();
});

it("opens a saved report that lists one run twice", async () => {
  const [run] = report.runs;
  GET.mockResolvedValue({ status: 200, data: { ...report, runs: [run, { ...run }], evaluated_at: "2026-09-30T12:00:00Z", analysis_version: 1 } });
  render(CIReportPage, { props: { query: { ...QUERY, saved: true } } });
  expect(await screen.findAllByRole("region", { name: "Run ci-run" })).toHaveLength(2);
});

const report = {
  repository: "https://github.com/benchdb/demo",
  commit_sha: "c4",
  selected_run_ids: ["ci-run"],
  missing_run_ids: [],
  baseline: "fork_point",
  status: "failure",
  status_reason: "lookback regression detected",
  threshold: 5,
  threshold_z: 5,
  report_url: "https://benchdb.example/ci/report?commit_sha=c4",
  summary: {
    runs: 1,
    missing_runs: 0,
    contender_results: 1,
    compared: 1,
    analyzed: 1,
    regressions: 1,
    improvements: 0,
    benchmark_errors: 0,
    missing_baseline: 0,
    not_comparable: 0,
  },
  runs: [
    {
      run_id: "ci-run",
      run_reason: "commit",
      run_tags: {},
      commit: { id: "c4-id", sha: "c4", repository: "https://github.com/benchdb/demo", message: "", timestamp: "2024-01-04T12:00:00Z" },
      baseline_run_id: "main-run",
      baseline_commit: { id: "c3-id", sha: "c3", repository: "https://github.com/benchdb/demo", message: "", timestamp: "2024-01-03T12:00:00Z" },
      commits_skipped: [],
      baseline_error: null,
      comparisons: [
        {
          status: "regressed",
          name: "demo-bench",
          tags: { name: "demo-bench" },
          context: { compiler: "gcc" },
          info: {},
          hardware: { id: "hw1", type: "machine", name: "m5", hash: "hash" },
          history_fingerprint: "fp1",
          unit: "s",
          less_is_better: true,
          contender: {
            result_id: "contender-id",
            run_id: "ci-run",
            result_timestamp: "2024-01-04T12:30:00Z",
            commit_sha: "c4",
            commit_timestamp: "2024-01-04T12:00:00Z",
            error: null,
            single_value_summary: 100,
            single_value_summary_type: "min",
          },
          baseline: {
            result_id: "baseline-id",
            run_id: "main-run",
            result_timestamp: "2024-01-03T12:30:00Z",
            commit_sha: "c3",
            commit_timestamp: "2024-01-03T12:00:00Z",
            single_value_summary: 30,
            single_value_summary_type: "min",
            unit: "s",
          },
          analysis: {
            pairwise: {
              percent_change: -233.3,
              percent_threshold: 5,
              regression_indicated: true,
              improvement_indicated: false,
            },
            lookback_z_score: {
              z_score: -10.47,
              z_threshold: 5,
              regression_indicated: true,
              improvement_indicated: false,
            },
          },
          error: null,
          links: {
            result: "/results/contender-id",
            compare: "/compare?baseline=baseline-id&contender=contender-id",
            series: "/series/fp1",
          },
        },
      ],
    },
  ],
};

function comparison(overrides: Record<string, unknown> = {}) {
  const baseRun = report.runs[0];
  const baseComparison = baseRun?.comparisons[0];
  if (!baseRun || !baseComparison) {
    throw new Error("CI report fixture must contain one run with one comparison");
  }
  return {
    ...baseComparison,
    ...overrides,
  };
}

function withMixedComparisons() {
  const baseRun = report.runs[0];
  const baseComparison = baseRun?.comparisons[0];
  if (!baseRun || !baseComparison) {
    throw new Error("CI report fixture must contain one run with one comparison");
  }
  const contender = baseComparison.contender;
  return {
    ...report,
    summary: {
      ...report.summary,
      contender_results: 4,
      compared: 2,
      analyzed: 2,
      regressions: 1,
      benchmark_errors: 1,
      missing_baseline: 1,
      not_comparable: 0,
    },
    runs: [
      {
        ...baseRun,
        comparisons: [
          comparison({
            status: "regressed",
            name: "regress-bench",
            history_fingerprint: "fp-regressed",
            hardware: { id: "hw1", type: "machine", name: "m5", hash: "hash1" },
            contender: { ...contender, result_id: "contender-regressed" },
            links: { result: "/results/contender-regressed", compare: "/compare?baseline=b&contender=r", series: "/series/fp-regressed" },
          }),
          comparison({
            status: "stable",
            name: "stable-bench",
            history_fingerprint: "fp-stable",
            hardware: { id: "hw2", type: "machine", name: "c6", hash: "hash2" },
            contender: { ...contender, result_id: "contender-stable" },
            links: { result: "/results/contender-stable", compare: "/compare?baseline=b&contender=s", series: "/series/fp-stable" },
          }),
          comparison({
            status: "errored",
            name: "errored-bench",
            history_fingerprint: "fp-errored",
            hardware: { id: "hw1", type: "machine", name: "m5", hash: "hash1" },
            contender: { ...contender, result_id: "contender-errored", error: { message: "benchmark failed" } },
            links: { result: "/results/contender-errored", series: "/series/fp-errored" },
          }),
          comparison({
            status: "missing_baseline",
            name: "missing-bench",
            history_fingerprint: "fp-missing",
            hardware: { id: "hw3", type: "machine", name: "m6", hash: "hash3" },
            baseline: null,
            contender: { ...contender, result_id: "contender-missing" },
            reason: "no matching baseline result",
            links: { result: "/results/contender-missing", series: "/series/fp-missing" },
          }),
        ],
      },
    ],
  };
}

function withComparisons(count: number, runID = "ci-run") {
  const baseRun = report.runs[0];
  const baseComparison = baseRun?.comparisons[0];
  if (!baseRun || !baseComparison) {
    throw new Error("CI report fixture must contain one run with one comparison");
  }

  return {
    ...report,
    summary: { ...report.summary, contender_results: count, compared: count, analyzed: count, regressions: count },
    runs: [
      {
        ...baseRun,
        run_id: runID,
        comparisons: Array.from({ length: count }, (_, i) => ({
          ...baseComparison,
          name: `bench-${i}`,
          history_fingerprint: `fp-${i}`,
          contender: {
            ...baseComparison.contender,
            result_id: `contender-${i}`,
          },
          links: {
            ...baseComparison.links,
            result: `/results/contender-${i}`,
            series: `/series/fp-${i}`,
          },
        })),
      },
    ],
  };
}

function withLateRegression(count: number, index: number) {
  const baseRun = report.runs[0];
  const baseComparison = baseRun?.comparisons[0];
  if (!baseRun || !baseComparison) {
    throw new Error("CI report fixture must contain one run with one comparison");
  }
  return {
    ...report,
    summary: { ...report.summary, contender_results: count, regressions: 1 },
    runs: [
      {
        ...baseRun,
        comparisons: Array.from({ length: count }, (_, i) => ({
          ...baseComparison,
          status: i === index ? "regressed" : "stable",
          name: `bench-${i}`,
          history_fingerprint: `fp-${i}`,
          contender: {
            ...baseComparison.contender,
            result_id: `contender-${i}`,
          },
          links: {
            ...baseComparison.links,
            result: `/results/contender-${i}`,
            series: `/series/fp-${i}`,
          },
        })),
      },
    ],
  };
}

beforeEach(() => {
  GET.mockReset();
  POST.mockReset();
});

describe("CIReportPage", () => {
  it("does not call the API without a selector", () => {
    render(CIReportPage, {
      props: {
        query: { saved: false, repository: "", commit: "", runIDs: "", baselineRunIDs: "", baseline: "", threshold: "", thresholdZ: "" },
      },
    });
    expect(screen.getByText(/open a ci report url/i)).toBeInTheDocument();
    expect(GET).not.toHaveBeenCalled();
  });

  it("renders report status, summary, rows, and links", async () => {
    GET.mockResolvedValue({ status: 200,  data: report });
    render(CIReportPage, { props: { query: QUERY } });
    await waitFor(() => screen.getByText("failure"));

    expect(screen.getByText("lookback regression detected")).toBeInTheDocument();
    expect(screen.getByLabelText("CI report summary")).toHaveTextContent("1 of 1 compared");
    expect(screen.queryByRole("region", { name: /comparison coverage/i })).toBeNull();
    expect(screen.queryByLabelText("Machine")).toBeNull();
    expect(screen.getAllByText("demo-bench").length).toBeGreaterThan(0);
    expect(screen.getByText("ci-run")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "result" })).toHaveAttribute("href", "/results/contender-id");
    expect(screen.getByRole("link", { name: "compare" })).toHaveAttribute(
      "href",
      "/compare?baseline=baseline-id&contender=contender-id",
    );
    expect(GET).toHaveBeenCalledWith("/api/ci/report", { params: { repository: QUERY.repository, commit_sha: "c4", run_ids: "ci-run", baseline: "fork_point" } });
  });

  it("renders filters, coverage gaps, and regressions first", async () => {
    GET.mockResolvedValue({ status: 200,  data: withMixedComparisons() });
    render(CIReportPage, { props: { query: QUERY } });

    await waitFor(() => screen.getByRole("button", { name: /^all 4$/i }));

    expect(screen.getByLabelText(/search comparisons/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/machine/i)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /regressed 1/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /errored 1/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /missing baseline 1/i })).toBeInTheDocument();
    const coverage = screen.getByRole("region", { name: /comparison coverage/i });
    expect(within(coverage).getByText("2 results not compared")).toBeInTheDocument();
    expect(within(coverage).getByRole("progressbar", { name: /m6: 0 of 1 results compared/i })).toBeInTheDocument();
    expect(within(coverage).getByText("1 missing baseline")).toBeInTheDocument();
    const benchmarks = screen.getAllByRole("row").slice(1).map((row) => within(row).getAllByRole("cell")[1]?.textContent);
    expect(benchmarks[0]).toContain("regress-bench");
    expect(benchmarks[1]).toContain("errored-bench");
    const baselineGap = screen.getByRole("region", { name: /missing baseline coverage for ci-run/i });
    expect(within(baselineGap).getByText(/1 benchmark has no matching baseline result/i)).toBeInTheDocument();
    expect(within(baselineGap).getByText("no matching baseline result")).toBeInTheDocument();
    expect(within(baselineGap).getByRole("button", { name: /show affected benchmarks/i })).toBeInTheDocument();
    expect(screen.queryByText("missing-bench")).toBeNull();
    expect(screen.queryByText(/matching comparisons/i)).toBeNull();
    expect(screen.getAllByText(/1 benchmark error/i).length).toBeGreaterThan(0);
    expect(screen.getAllByText(/1 missing baseline/i).length).toBeGreaterThan(0);

    await fireEvent.click(within(baselineGap).getByRole("button", { name: /show affected benchmarks/i }));
    expect(screen.getAllByText("missing-bench").length).toBeGreaterThan(0);
  });

  it("filters comparisons by status, machine, and search text", async () => {
    GET.mockResolvedValue({ status: 200,  data: withMixedComparisons() });
    render(CIReportPage, { props: { query: QUERY } });
    await waitFor(() => screen.getAllByText("regress-bench"));

    await fireEvent.click(screen.getByRole("button", { name: /errored 1/i }));
    expect(screen.getAllByText("errored-bench").length).toBeGreaterThan(0);
    expect(screen.queryByText("regress-bench")).toBeNull();
    expect(screen.queryByText("stable-bench")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: /^all 4$/i }));
    await fireEvent.change(screen.getByLabelText(/machine/i), { target: { value: "m6" } });
    expect(screen.getByRole("region", { name: /missing baseline coverage for ci-run/i })).toBeInTheDocument();
    expect(screen.queryByText("missing-bench")).toBeNull();
    expect(screen.queryByText("errored-bench")).toBeNull();

    await fireEvent.click(screen.getByRole("button", { name: /missing baseline 1/i }));
    expect(screen.getAllByText("missing-bench").length).toBeGreaterThan(0);

    await fireEvent.change(screen.getByLabelText(/machine/i), { target: { value: "all" } });
    await fireEvent.click(screen.getByRole("button", { name: /^all 4$/i }));
    await fireEvent.input(screen.getByLabelText(/search comparisons/i), { target: { value: "stable" } });
    expect(screen.getAllByText("stable-bench").length).toBeGreaterThan(0);
    expect(screen.queryByText("missing-bench")).toBeNull();
  });

  it("shows benchmark tags and lets search match them", async () => {
    const baseRun = report.runs[0];
    if (!baseRun) throw new Error("fixture missing run");
    GET.mockResolvedValue({
      status: 200,
      data: {
        ...report,
        summary: { ...report.summary, contender_results: 2, compared: 2, analyzed: 2, regressions: 1 },
        runs: [
          {
            ...baseRun,
            comparisons: [
              comparison({
                status: "stable",
                name: "sort",
                tags: { name: "sort", rows: "1000" },
                history_fingerprint: "fp-small",
              }),
              comparison({
                status: "regressed",
                name: "sort",
                tags: { name: "sort", rows: "1000000" },
                history_fingerprint: "fp-large",
              }),
            ],
          },
        ],
      },
    });
    render(CIReportPage, { props: { query: QUERY } });

    await screen.findByText("rows=1000000");
    await fireEvent.input(screen.getByLabelText(/search comparisons/i), { target: { value: "1000000" } });
    expect(screen.getByText("rows=1000000")).toBeInTheDocument();
    expect(screen.queryByText("rows=1000")).toBeNull();

    await fireEvent.input(screen.getByLabelText(/search comparisons/i), { target: { value: "rows=1000" } });
    expect(screen.getByText("rows=1000")).toBeInTheDocument();
  });

  it("passes explicit baseline run IDs to the API", async () => {
    GET.mockResolvedValue({ status: 200,  data: { ...report, baseline: "explicit_run" } });
    render(CIReportPage, { props: { query: { ...QUERY, baseline: "", baselineRunIDs: "main-run" } } });
    await waitFor(() => screen.getByText("failure"));

    expect(GET).toHaveBeenCalledWith("/api/ci/report", { params: { repository: QUERY.repository, commit_sha: "c4", run_ids: "ci-run", baseline_run_ids: "main-run" } });
  });

  it("renders the error state when loading fails", async () => {
    GET.mockResolvedValue({ data: { detail: "bad selector" }, status: 422 });
    render(CIReportPage, { props: { query: QUERY } });
    await waitFor(() => expect(screen.getByText(/bad selector/)).toBeInTheDocument());
  });

  it("renders comparison rows progressively per run", async () => {
    GET.mockResolvedValue({ status: 200,  data: withComparisons(250) });
    render(CIReportPage, { props: { query: QUERY } });

    await waitFor(() => screen.getByText(/showing 200 of 250 comparisons/i));
    expect(screen.getByText("bench-199")).toBeInTheDocument();
    expect(screen.queryByText("bench-200")).not.toBeInTheDocument();

    await fireEvent.click(screen.getByRole("button", { name: /show more/i }));
    expect(screen.queryByText(/showing \d+ of/i)).toBeNull();
    expect(screen.getAllByText("bench-249").length).toBeGreaterThan(0);
  });

  it("filters before applying row chunk limits", async () => {
    GET.mockResolvedValue({ status: 200,  data: withComparisons(250) });
    render(CIReportPage, { props: { query: QUERY } });

    await waitFor(() => screen.getByText(/showing 200 of 250 comparisons/i));
    expect(screen.queryByText("bench-249")).not.toBeInTheDocument();

    await fireEvent.input(screen.getByLabelText(/search comparisons/i), { target: { value: "bench-249" } });

    expect(screen.getByText(/showing 1 of 1 matching comparisons/i)).toBeInTheDocument();
    expect(screen.getAllByText("bench-249").length).toBeGreaterThan(0);
    expect(screen.queryByText("bench-199")).not.toBeInTheDocument();
  });

  it("lists a regression first and collapses stable rows behind a toggle", async () => {
    GET.mockResolvedValue({ status: 200,  data: withLateRegression(250, 240) });
    render(CIReportPage, { props: { query: QUERY } });

    const run = await screen.findByRole("region", { name: "Run ci-run" });
    const names = within(run).getAllByRole("row").slice(1).map((row) => row.querySelector(".bench-name")?.textContent);
    expect(names).toEqual(["bench-240"]);

    await fireEvent.click(within(run).getByRole("button", { name: "Show 249 stable comparisons" }));
    expect(screen.getByText(/showing 200 of 250 comparisons/i)).toBeInTheDocument();
    const shown = within(run).getAllByRole("row").slice(1, 4).map((row) => row.querySelector(".bench-name")?.textContent);
    expect(shown).toEqual(["bench-240", "bench-0", "bench-1"]);
    expect(within(run).queryByRole("button", { name: /stable comparisons/i })).toBeNull();
  });

  it("shows the raw change with its direction", async () => {
    GET.mockResolvedValue({ status: 200, data: report });
    render(CIReportPage, { props: { query: QUERY } });
    const run = await screen.findByRole("region", { name: "Run ci-run" });
    // percent_change -233.3 is oriented (negative = worse); the time went up.
    expect(within(run).getByText("+233.3% worse")).toBeInTheDocument();
    expect(within(run).getByText("100 s")).toBeInTheDocument();
    expect(within(run).getByText("30 s")).toBeInTheDocument();
  });

  it("uses the default row limit for run IDs that match object prototype keys", async () => {
    GET.mockResolvedValue({ status: 200,  data: withComparisons(250, "constructor") });
    render(CIReportPage, { props: { query: QUERY } });

    await waitFor(() => screen.getByText(/showing 200 of 250 comparisons/i));
    expect(screen.getByText("bench-199")).toBeInTheDocument();
    expect(screen.queryByText("bench-200")).not.toBeInTheDocument();
  });
});

it("keeps a suppressed change visible with its tolerance explanation", async () => {
  const tolerance = {metric_kind: "duration", absolute: 0.03, relative_percent: 0, reference: 0.1, delta: 0.02, minimum_change: 0.03, within_tolerance: true};
  const row = comparison({status: "stable", analysis: {
    pairwise: {percent_change: -20, percent_threshold: 5, regression_indicated: false, improvement_indicated: false, tolerance},
    lookback_z_score: {z_score: -12, z_threshold: 2, regression_indicated: false, improvement_indicated: false, tolerance},
  }});
  GET.mockResolvedValue({data: {...report, status: "success", status_reason: "no regressions", summary: {...report.summary, regressions: 0}, runs: [{...report.runs[0], comparisons: [row]}]}});
  render(CIReportPage, {props: {query: QUERY}});
  await fireEvent.click(await screen.findByRole("button", { name: "Show 1 stable comparison" }));
  expect(screen.getByText("within tolerance")).toBeInTheDocument();
  expect(screen.getByText("+20 ms")).toBeInTheDocument();
  expect(screen.getByText("Change 20 ms from reference 100 ms; must exceed 30 ms.")).toBeInTheDocument();
});

it("shows contender, baseline, and delta in the same scaled unit", async () => {
  const base = comparison();
  const tolerance = {metric_kind: "duration", absolute: 0, relative_percent: 0, reference: 0.00007772, delta: 0.00005268, minimum_change: 0, within_tolerance: false};
  const row = comparison({
    contender: {...base.contender, single_value_summary: 0.0001304},
    baseline: {...base.baseline, single_value_summary: 0.00007772},
    analysis: {pairwise: {percent_change: -67.8, percent_threshold: 5, regression_indicated: true, improvement_indicated: false, tolerance}},
  });
  GET.mockResolvedValue({data: {...report, runs: [{...report.runs[0], comparisons: [row]}]}});
  render(CIReportPage, {props: {query: QUERY}});

  const table = await screen.findByRole("table");
  const cells = within(table).getAllByRole("cell");
  const cell = (label: string) => cells.find((c) => c.dataset["label"] === label);
  expect(cell("Contender")).toHaveTextContent("130.4 µs");
  expect(cell("Baseline")).toHaveTextContent("77.72 µs");
  expect(cell("Change")).toHaveTextContent("+52.68 µs");
});

it("shows each side in its own unit when the units differ", async () => {
  const base = comparison();
  const row = comparison({
    status: "not_comparable",
    unit: "s",
    analysis: null,
    reason: "not comparable: units differ (ns vs s)",
    contender: {...base.contender, single_value_summary: 0.0001304},
    baseline: {...base.baseline, single_value_summary: 77720, unit: "ns"},
  });
  GET.mockResolvedValue({data: {...report, runs: [{...report.runs[0], comparisons: [row]}]}});
  render(CIReportPage, {props: {query: QUERY}});

  const table = await screen.findByRole("table");
  const cells = within(table).getAllByRole("cell");
  const cell = (label: string) => cells.find((c) => c.dataset["label"] === label);
  expect(cell("Contender")).toHaveTextContent("130.4 µs");
  expect(cell("Baseline")).toHaveTextContent("77.72 µs");
  expect(cell("Baseline")).not.toHaveTextContent("77,720 s");
});

it("reevaluates a saved report and navigates to the new immutable evaluation", async () => {
 GET.mockImplementation(async (path: string) => ({ status: 200, data: path === "/api/auth/capabilities" ? { can_write_results: true } : { ...report, evaluation: 1, evaluated_at: "2026-10-20T12:00:00Z" } }));
 POST.mockResolvedValue({ status: 200, data: { evaluation: 2 } });
 render(CIReportPage, { props: { query: { ...QUERY, saved: true } } });
 await fireEvent.click(await screen.findByRole("button", { name: "Reevaluate" }));
 await waitFor(() => expect(POST).toHaveBeenCalledTimes(1));
 expect(POST.mock.calls[0]?.[0]).toBe("/api/ci/reports/ci-run/reevaluate");
 await waitFor(() => expect(window.location.search).toContain("evaluation=2"));
 expect(window.location.search).toContain("run_ids=ci-run");
});
