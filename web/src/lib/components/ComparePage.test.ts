import { getBenchDB } from "../api/benchdb";
import type { AxiosInstance } from "axios";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { beforeEach, describe, expect, it, vi } from "vitest";

import ComparePage from "./ComparePage.svelte";

const GET = vi.fn();
vi.mock("../api/client", () => ({
  createBenchDBClient: () => (getBenchDB({ get: GET } as unknown as AxiosInstance)),
}));
vi.mock("./SeriesChart.svelte", async () => await import("./SeriesChart.stub.svelte"));

const QUERY = { baseline: "b1", contender: "c1", threshold: null, thresholdZ: null };

const detail = (id: string) => ({
  id,
  benchmark_id: "benchmark-1",
  batch_id: null,
  run_id: `run-${id}`,
  run_reason: "commit",
  run_tags: {},
  tags: { name: "demo-benchmark", scale: "sf10" },
  context: { compiler: "gcc" },
  info: {},
  hardware: { id: "h1", type: "machine", name: "m5", hash: "hw1" },
  commit: {
    id: `c-${id}`,
    message: `msg ${id}`,
    repository: "https://github.com/benchdb/demo",
    sha: `sha-${id}`,
    timestamp: "2024-01-07T12:00:00Z",
  },
  commit_repo_url: "https://github.com/benchdb/demo",
  unit: "s",
  less_is_better: true,
  single_value_summary: 1.5,
  single_value_summary_type: "min",
  iterations: 3,
  data: [1.5],
  times: null,
  time_unit: null,
  error: null,
  stats: { min: null, max: null, mean: 1.5, median: null, q1: null, q3: null, stdev: null, iqr: null },
  history_fingerprint: "fp1",
  timestamp: "2024-01-07T13:00:00Z",
});

const compareBody = (lookback: unknown, pairwise: unknown) => ({
  analysis: { lookback_z_score: lookback, pairwise },
  baseline: { benchmark_result_id: "b1", run_id: "run-b1", single_value_summary: 1.5 },
  contender: { benchmark_result_id: "c1", run_id: "run-c1", single_value_summary: 1.8 },
  less_is_better: true,
  unit: "s",
});

const seriesListItem = (overrides: Record<string, unknown> = {}) => ({
  benchmark_id: "benchmark-1",
  name: "demo-benchmark",
  tags: { name: "demo-benchmark", dataset: "uniform" },
  machine_names: ["demo-runner"],
  latest_single_value_summary: 1.45,
  unit: "s",
  point_count: 2,
  status: "stable",
  latest_commit_sha: "sha-c1abcdef",
  latest_commit_timestamp: "2024-01-06T00:00:00Z",
  repository: "https://github.com/benchdb/demo",
  less_is_better: true,
  ...overrides,
});

const historySample = (over: Record<string, unknown>) => ({
  benchmark_result_id: "x",
  commit_hash: "sha-x",
  commit_message: "msg",
  commit_repository: "repo",
  commit_timestamp: "2024-01-01T00:00:00Z",
  data: null,
  hardware_hash: "hw1",
  mean: 1,
  result_timestamp: "2024-01-01T01:00:00Z",
  single_value_summary: 1,
  single_value_summary_type: "min",
  unit: "s",
  run_tags: {},
  info: {},
  change_annotations: {},
  zscorestats: null,
  ...over,
});

const PICKER_SAMPLES = [
  historySample({
    benchmark_result_id: "b1",
    commit_hash: "sha-b1",
    commit_message: "Add baseline sort",
    commit_timestamp: "2024-01-01T00:00:00Z",
    single_value_summary: 1.0,
  }),
  historySample({
    benchmark_result_id: "c1",
    commit_hash: "sha-c1",
    commit_message: "Cache-friendly layout",
    commit_timestamp: "2024-01-06T00:00:00Z",
    single_value_summary: 1.45,
  }),
];

const EMPTY_QUERY = { baseline: "", contender: "", threshold: null, thresholdZ: null };

function mockBenchmarkList(rowsFor: (q: string | undefined) => ReturnType<typeof seriesListItem>[]) {
  GET.mockImplementation(async (url: string, opts?: { params?: { q?: string } }) => {
    if (url === "/api/benchmarks") {
      return { status: 200, data: { benchmarks: rowsFor(opts?.params?.q), next_page_cursor: null } };
    }
    throw new Error(`unexpected ${url}`);
  });
}

function compareCalls(): unknown[][] {
  return GET.mock.calls.filter(([url]) => url !== "/api/benchmarks");
}

function mockHappy(lookback: unknown, pairwise: unknown) {
  GET.mockImplementation(async (url: string, opts?: { params?: { path?: { id?: string } } }) => {
    if (url === "/api/compare/benchmark-results") {
      return { status: 200,  data: compareBody(lookback, pairwise) };
    }
    if (url.startsWith("/api/benchmark-results/")) {
      return { status: 200,  data: detail(url.split("/").at(-1)!) };
    }
    if (url.startsWith("/api/history/")) {
      return { status: 200,
        data: {
          history_fingerprint: "fp1",
          samples: [
            {
              benchmark_result_id: "b1",
              commit_hash: "sha-b1",
              commit_message: "msg",
              commit_repository: "repo",
              commit_timestamp: "2024-01-01T12:00:00Z",
              data: null,
              hardware_hash: "hw1",
              mean: 1.5,
              result_timestamp: "2024-01-01T13:00:00Z",
              single_value_summary: 1.5,
              single_value_summary_type: "min",
              unit: "s",
              run_tags: {},
              info: {},
              change_annotations: {},
              zscorestats: null,
            },
            {
              benchmark_result_id: "c1",
              commit_hash: "sha-c1",
              commit_message: "msg",
              commit_repository: "repo",
              commit_timestamp: "2024-01-02T12:00:00Z",
              data: null,
              hardware_hash: "hw1",
              mean: 1.8,
              result_timestamp: "2024-01-02T13:00:00Z",
              single_value_summary: 1.8,
              single_value_summary_type: "min",
              unit: "s",
              run_tags: {},
              info: {},
              change_annotations: {},
              zscorestats: null,
            },
          ],
        },
      };
    }
    throw new Error(`unexpected ${url}`);
  });
}

// Engine sign convention: oriented values are negative for regressions.
const REGRESSED = {
  improvement_indicated: false,
  regression_indicated: true,
  z_score: -6.3,
  z_threshold: 5,
};

beforeEach(() => {
  GET.mockReset();
  window.history.replaceState(null, "", "/compare?baseline=b1&contender=c1");
});

describe("ComparePage", () => {
  it("keeps baseline and contender diagnostic downloads associated with their result", async () => {
    mockHappy(REGRESSED, null);
    const previous = GET.getMockImplementation()!;
    GET.mockImplementation(async (url: string, opts?: { params?: { path?: { id?: string } } }) => {
      if (url.startsWith("/api/benchmark-results/")) {
        const id = url.split("/").at(-1)!;
        return { status: 200,  data: {
          ...detail(id),
          info: { diagnostics: { state: id === "b1" ? "unsupported" : "complete" } },
          artifacts: id === "b1" ? [] : [{ id: "artifact-1", name: "worker-1-cpu.pprof", kind: "cpu-profile", media_type: "application/vnd.google.pprof", size_bytes: 1234, sha256: "digest" }],
        } };
      }
      return previous(url, opts);
    });
    render(ComparePage, { props: { query: QUERY } });
    const row = await screen.findByRole("row", { name: /diagnostics.*worker profiles unavailable/i });
    expect(within(row).getByText("Diagnostic capture complete.").closest("td")).toHaveAttribute("data-label", "contender");
    expect(within(row).getByRole("link", { name: "worker-1-cpu.pprof" })).toHaveAttribute("href", "/api/benchmark-results/c1/artifacts/artifact-1");
  });

  it("lists recently active benchmarks before anything is typed", async () => {
    mockBenchmarkList((q) => q === undefined
      ? [
          seriesListItem({ benchmark_id: "recent", name: "recent-benchmark", machine_names: ["m1", "m2"] }),
          seriesListItem({ benchmark_id: "older", name: "older-benchmark", point_count: 1 }),
        ]
      : []);
    render(ComparePage, { props: { query: EMPTY_QUERY } });

    const list = await screen.findByRole("list", { name: "Benchmarks" });
    const names = within(list).getAllByRole("button").map((button) => button.textContent ?? "");
    expect(names).toHaveLength(2);
    expect(names[0]).toMatch(/^recent-benchmark.*2 machines/);
    expect(names[1]).toMatch(/^older-benchmark.*1 machine · 1 point ·/);
    expect(screen.getByRole("searchbox", { name: /search benchmarks/i })).toHaveValue("");
  });

  it("mounts benchmark picker overlay scrollbars outside the list so only list items live inside ul", async () => {
    mockBenchmarkList(() => [
      seriesListItem({ benchmark_id: "a", name: "alpha" }),
      seriesListItem({ benchmark_id: "b", name: "beta" }),
    ]);
    render(ComparePage, { props: { query: EMPTY_QUERY } });

    const list = await screen.findByRole("list", { name: "Benchmarks" });
    const frame = list.parentElement!;
    expect(list).toHaveAttribute("data-kit-overlay-scroll-viewport");
    expect(frame).toHaveAttribute("data-kit-overlay-scroll-host");
    expect(frame.querySelectorAll(":scope > .kit-scrollbar--y")).toHaveLength(1);
    expect(Array.from(list.children).every((child) => child.tagName === "LI")).toBe(true);
  });

  it("filters the benchmark list as the user types", async () => {
    mockBenchmarkList((q) => q === undefined
      ? [seriesListItem({ benchmark_id: "a", name: "alpha" }), seriesListItem({ benchmark_id: "b", name: "beta" })]
      : [seriesListItem({ benchmark_id: "b", name: "beta" })].filter((item) => item.name.includes(q)));
    render(ComparePage, { props: { query: EMPTY_QUERY } });
    await screen.findByRole("button", { name: /alpha/ });

    const search = screen.getByRole("searchbox", { name: /search benchmarks/i });
    await fireEvent.input(search, { target: { value: "bet" } });
    await waitFor(() => expect(screen.queryByRole("button", { name: /alpha/ })).toBeNull());
    expect(screen.getByRole("button", { name: /beta/ })).toBeInTheDocument();

    await fireEvent.input(search, { target: { value: "zzz" } });
    expect(await screen.findByText("No benchmarks match “zzz”.")).toBeInTheDocument();

    await fireEvent.input(search, { target: { value: "" } });
    expect(await screen.findByRole("button", { name: /alpha/ })).toBeInTheDocument();
  });

  it("loads the rest of a long list for the same search", async () => {
    const pages: Record<string, { ids: string[]; next: string | null }> = {
      "": { ids: ["b1", "b2"], next: "after-b2" }, "after-b2": { ids: ["b2", "b3"], next: null },
    };
    let fail = true;
    GET.mockImplementation(async (_url: string, opts: { params: { q?: string; cursor?: string } }) => {
      if (opts.params.q !== "size") return { status: 200, data: { benchmarks: [seriesListItem()], next_page_cursor: "all" } };
      if (opts.params.cursor !== undefined && fail) return { status: 503, data: { detail: "too busy" } };
      const page = pages[opts.params.cursor ?? ""]!;
      return { status: 200, data: { benchmarks: page.ids.map((id) => seriesListItem({ benchmark_id: id, name: id })), next_page_cursor: page.next } };
    });
    render(ComparePage, { props: { query: EMPTY_QUERY } });
    const names = () => within(screen.getByRole("list", { name: "Benchmarks" })).getAllByRole("button").map((button) => button.textContent!.slice(0, 2));
    await fireEvent.input(await screen.findByRole("searchbox", { name: /search benchmarks/i }), { target: { value: "size" } });
    await screen.findByRole("button", { name: /^b2/ });

    await fireEvent.click(screen.getByRole("button", { name: "Load more" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Failed to load more: too busy");
    expect(names()).toEqual(["b1", "b2"]);
    fail = false;
    await fireEvent.click(screen.getByRole("button", { name: "Load more" }));
    await screen.findByRole("button", { name: /^b3/ });
    expect(names()).toEqual(["b1", "b2", "b3"]);
    expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("names the project of each benchmark when there are several", async () => {
    const twin = (id: string, project: string) => seriesListItem({ benchmark_id: id, repository: `https://github.com/org/${project}` });
    mockBenchmarkList((q) => (q === undefined ? [twin("a", "one"), twin("b", "two")] : [twin("a", "one")]));
    render(ComparePage, { props: { query: EMPTY_QUERY } });
    expect(await screen.findByRole("button", { name: /org\/one/ })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /org\/two/ })).toBeInTheDocument();
    await fireEvent.input(screen.getByRole("searchbox", { name: /search benchmarks/i }), { target: { value: "x" } });
    await waitFor(() => expect(screen.queryByRole("button", { name: /org\// })).toBeNull());
    expect(screen.getByRole("button", { name: /demo-benchmark/ })).toBeInTheDocument();
  });

  it("searches a benchmark and compares its latest two commits in one click", async () => {
    GET.mockImplementation(async (url: string) => {
      if (url === "/api/benchmarks") {
        return { status: 200,  data: { benchmarks: [seriesListItem()], next_page_cursor: null } };
      }
      if (url.startsWith("/api/benchmarks/")) {
        return { status: 200,  data: {
          benchmark_id: "benchmark-1",
          name: "demo-benchmark",
          tags: { name: "demo-benchmark", dataset: "uniform" },
          repository: "https://github.com/benchdb/demo",
          unit: "s",
          less_is_better: true,
          tracks: [{
            machine_name: "demo-runner",
            segments: [{
              history_fingerprint: "fp-shared",
              context: {},
              hardware: { id: "h1", type: "machine", name: "demo-runner", hash: "hw1" },
              samples: PICKER_SAMPLES,
            }],
          }],
        } };
      }
      throw new Error(`unexpected ${url}`);
    });

    render(ComparePage, { props: { query: EMPTY_QUERY } });

    await fireEvent.input(screen.getByRole("searchbox", { name: /search benchmarks/i }), {
      target: { value: "demo" },
    });
    await waitFor(() => screen.getByRole("button", { name: /demo-benchmark/i }));
    await fireEvent.click(screen.getByRole("button", { name: /demo-benchmark/i }));

    // The latest commit (contender) and the one before it (baseline) are
    // preselected, so the page is one click from a comparison.
    const compareBtn = await screen.findByRole("button", { name: /^Compare/ });
    expect(compareBtn).toBeEnabled();
    await fireEvent.click(compareBtn);

    expect(window.location.pathname).toBe("/compare");
    expect(window.location.search).toBe("?baseline=b1&contender=c1");
  });

  it("compares by pasted result IDs via the advanced option, without searching", async () => {
    mockBenchmarkList(() => []);
    render(ComparePage, { props: { query: EMPTY_QUERY } });

    await fireEvent.click(screen.getByRole("button", { name: /advanced: compare by result id/i }));
    await fireEvent.input(screen.getByLabelText(/baseline result id/i), { target: { value: "b1" } });
    await fireEvent.input(screen.getByLabelText(/contender result id/i), { target: { value: "c1" } });
    await fireEvent.click(screen.getByRole("button", { name: /open compare/i }));

    expect(window.location.pathname).toBe("/compare");
    expect(window.location.search).toBe("?baseline=b1&contender=c1");
    expect(compareCalls()).toEqual([]);
  });

  it("preserves a one-sided compare URL in the advanced result-ID picker", async () => {
    mockBenchmarkList(() => []);
    render(ComparePage, {
      props: { query: { baseline: "b1", contender: "", threshold: null, thresholdZ: null } },
    });

    await fireEvent.click(screen.getByRole("button", { name: /advanced: compare by result id/i }));
    expect(screen.getByLabelText(/baseline result id/i)).toHaveValue("b1");
    expect(screen.getByLabelText(/contender result id/i)).toHaveValue("");
    expect(compareCalls()).toEqual([]);
  });

  it("renders the badge, verdict rows, side table, and marked mini-trend", async () => {
    mockHappy(REGRESSED, {
      improvement_indicated: false,
      regression_indicated: false,
      percent_change: 4.25,
      percent_threshold: 5,
    });
    render(ComparePage, { props: { query: QUERY } });
    await waitFor(() => screen.getByText("regressed"));
    expect(screen.getByRole("main")).toHaveClass("compare-page");
    expect(screen.getByRole("region", { name: /comparison verdict/i })).toBeInTheDocument();
    expect(screen.getByRole("region", { name: /threshold controls/i })).toBeInTheDocument();
    expect(screen.getByRole("region", { name: /baseline and contender/i })).toBeInTheDocument();
    expect(screen.getByText("z -6.30 vs threshold 5 — regression indicated")).toBeInTheDocument();
    expect(screen.getByText("+4.3% vs threshold 5% — within threshold")).toBeInTheDocument();
    expect(screen.getByText("sha-b1")).toBeInTheDocument();
    expect(screen.getByText("sha-c1")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /view full trend/i })).toHaveAttribute(
      "href",
      "/benchmarks/history/b1",
    );
    expect(document.querySelector(".chart-stub")).not.toBeNull();
  });

  it("renders n/a for null verdicts and an insufficient badge", async () => {
    mockHappy(null, null);
    render(ComparePage, { props: { query: QUERY } });
    await waitFor(() => screen.getByText("insufficient"));
    expect(screen.getAllByText("n/a")).toHaveLength(2);
  });

  it("surfaces the endpoint's 422 inline", async () => {
    GET.mockImplementation(async (url: string) => {
      if (url === "/api/compare/benchmark-results") {
        return { data: { detail: "not comparable: history fingerprints differ" }, status: 422 };
      }
      return { status: 200,  data: detail("b1") };
    });
    render(ComparePage, { props: { query: QUERY } });
    await waitFor(() =>
      expect(screen.getByRole("alert")).toHaveTextContent(/history fingerprints differ/),
    );
  });

  it("shows the error state when loading fails", async () => {
    GET.mockResolvedValue({ data: { detail: "boom" }, status: 500 });
    render(ComparePage, { props: { query: QUERY } });
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(/failed to load comparison/i));
  });

  it("clears a stale not-comparable alert when a refetch fails generically", async () => {
    GET.mockImplementation(async (url: string) => {
      if (url === "/api/compare/benchmark-results") {
        return { data: { detail: "not comparable: history fingerprints differ" }, status: 422 };
      }
      return { status: 200,  data: detail("b1") };
    });
    const { rerender } = render(ComparePage, { props: { query: QUERY } });
    await waitFor(() => screen.getByRole("alert"));

    GET.mockResolvedValue({ data: { detail: "boom" }, status: 500 });
    await rerender({ query: { ...QUERY, thresholdZ: 3 } });
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(/failed to load comparison/i));
    expect(screen.queryByText(/not comparable/i)).not.toBeInTheDocument();
  });

  it("writes threshold changes to the URL and refetches on the new query", async () => {
    mockHappy(REGRESSED, null);
    const { rerender } = render(ComparePage, { props: { query: QUERY } });
    await waitFor(() => screen.getByText("regressed"));
    const zInput = screen.getByLabelText(/threshold σ/i);
    await fireEvent.input(zInput, { target: { value: "3" } });
    await fireEvent.blur(zInput);
    expect(window.location.search).toBe("?baseline=b1&contender=c1&threshold_z=3");

    GET.mockClear();
    mockHappy(REGRESSED, null);
    await rerender({ query: { ...QUERY, thresholdZ: 3 } });
    await waitFor(() => {
      const call = GET.mock.calls.find((c) => c[0] === "/api/compare/benchmark-results");
      expect(call?.[1]?.params).toMatchObject({ threshold_z: 3 });
    });
  });
});
