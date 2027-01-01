import { getBenchDB } from "../api/benchdb";
import type { AxiosInstance } from "axios";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type { HistorySample, ZScoreStats } from "../api/benchdb";
import { DEFAULT_TREND_QUERY, type TrendQuery } from "../router";
import { formatDate, formatDateTime } from "../browse/transform";
import TrendPage from "./TrendPage.svelte";

const GET = vi.fn();
const ALL_TREND_QUERY = {
  ...DEFAULT_TREND_QUERY,
  range: { mode: "relative", days: 0 },
} satisfies TrendQuery;
vi.mock("../api/client", () => ({
  createBenchDBClient: () => (getBenchDB({ get: GET } as unknown as AxiosInstance)),
}));
vi.mock("./SeriesChart.svelte", async () => await import("./SeriesChart.stub.svelte"));
vi.mock("./FleetSeriesChart.svelte", async () => await import("./SeriesChart.stub.svelte"));

function zstats(over: Partial<NonNullable<ZScoreStats>> = {}): ZScoreStats {
  return {
    begins_distribution_change: false,
    fixed_baseline: false,
    is_outlier: false,
    is_step: false,
    residual: 0.1,
    rolling_mean: 1,
    rolling_mean_excluding_this_commit: 1,
    rolling_stddev: 0.05,
    segment_id: 0,
    ...over,
  };
}

const sample = (
  id: string,
  ts: string,
  svs = 1.1,
  over: Partial<HistorySample> = {},
): HistorySample => ({
  benchmark_result_id: id,
  commit_hash: `sha-${id}`,
  commit_message: "msg",
  commit_repository: "https://github.com/benchdb/demo",
  commit_timestamp: ts,
  data: null,
  hardware_hash: "hw1",
  mean: svs,
  result_timestamp: ts,
  single_value_summary: svs,
  single_value_summary_type: "min",
  unit: "s",
  run_tags: {},
  info: {},
  change_annotations: {},
  zscorestats: null,
  ...over,
});

const manySamples = (n: number) =>
  Array.from({ length: n }, (_, i) =>
    sample(`r${i}`, `2024-01-${String((i % 28) + 1).padStart(2, "0")}T12:00:00Z`, i + 1),
  );

const detail = {
  id: "r1",
  benchmark_id: "b1",
  tags: { name: "demo-benchmark", scale: "sf10" },
  context: { compiler: "gcc" },
  hardware: { id: "h1", type: "machine", name: "m5", hash: "hw1" },
  commit: { sha: "sha-r1", is_default_branch: true },
  commit_repo_url: "https://github.com/benchdb/demo",
  unit: "s",
  less_is_better: true,
  history_fingerprint: "fp1",
};

function benchmarkHistory(samples: unknown[], unit: string | null = "s") {
  return {
    benchmark_id: "b1",
    name: "demo-benchmark",
    tags: { name: "demo-benchmark", scale: "sf10" },
    repository: "https://github.com/benchdb/demo",
    unit,
    less_is_better: unit === null ? null : true,
    tracks: [
      {
        machine_name: "m5",
        segments: [
          {
            history_fingerprint: "fp1",
            context: { compiler: "gcc" },
            hardware: { id: "h1", type: "machine", name: "m5", hash: "hw1" },
            samples,
          },
        ],
      },
    ],
  };
}

function mockResultEntry(samples: unknown[]) {
  GET.mockImplementation(async (url: string) => {
    if (url.startsWith("/api/benchmark-results/")) return { status: 200,  data: detail };
    if (url.startsWith("/api/benchmarks/")) {
      return { status: 200,  data: benchmarkHistory(samples) };
    }
    throw new Error(`unexpected ${url}`);
  });
}

beforeEach(() => {
  GET.mockReset();
  window.history.replaceState(null, "", "/benchmarks/history/r1");
});

const RESULT_SOURCE = { kind: "result", resultId: "r1" } as const;

describe("TrendPage", () => {
  it("shows all fleet machines by default and filters to one machine", async () => {
    const fleet = benchmarkHistory([sample("m5-r1", "2024-01-07T12:00:00Z")]);
    fleet.tracks.push({
      machine_name: "m7",
      segments: [
        {
          history_fingerprint: "fp2",
          context: { compiler: "clang" },
          hardware: { id: "h2", type: "machine", name: "m7", hash: "hw2" },
          samples: [sample("m7-r1", "2024-01-07T12:00:00Z", 2.1)],
        },
      ],
    });
    GET.mockResolvedValue({ status: 200,  data: fleet });
    render(TrendPage, {
      props: {
        source: { kind: "benchmark", benchmarkId: "b1" },
        query: ALL_TREND_QUERY,
      },
    });
    await waitFor(() => screen.getByRole("heading", { name: "demo-benchmark" }));
    const machineSelect = screen.getByRole("combobox", { name: /machine: all machines/i });
    expect(document.querySelector(".chart-stub")).toHaveAttribute("data-tracks", "2");
    expect(screen.getByRole("columnheader", { name: "machine" })).toBeInTheDocument();

    await fireEvent.click(machineSelect);
    await fireEvent.click(screen.getByRole("option", { name: /m7/i }));
    expect(document.querySelector(".chart-stub")).toHaveAttribute("data-points", "1");
    expect(screen.getByText("Selected machine environment")).toBeInTheDocument();
  });

  it("renders header identity, orientation, controls, and the table", async () => {
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z")]);
    render(TrendPage, {
      props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY },
    });
    await waitFor(() => screen.getByRole("heading", { name: "demo-benchmark" }));
    expect(screen.getByText(/scale=sf10/)).toBeInTheDocument();
    expect(screen.getByText(/lower is better/)).toBeInTheDocument();
    expect(screen.getByText("benchdb/demo")).toHaveAttribute(
      "title",
      "https://github.com/benchdb/demo",
    );
    expect(within(screen.getByRole("heading", { name: "demo-benchmark" })).getByTitle("b1")).toHaveTextContent(
      "demo-benchmark",
    );
    expect(screen.getByText("1 machine")).toBeInTheDocument();
    expect(screen.getByText("Selected machine environment").closest("details")).not.toHaveAttribute(
      "open",
    );
    expect(screen.getByRole("button", { name: "All time" })).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /band: ±2σ/i })).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /y-axis: start at zero/i })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "sha-r1" })).toBeInTheDocument();
  });

  it("keeps the Y-axis baseline choice in the trend URL", async () => {
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z")]);
    render(TrendPage, {
      props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY },
    });
    await waitFor(() => screen.getByRole("heading", { name: "demo-benchmark" }));

    await fireEvent.click(screen.getByRole("combobox", { name: /y-axis: start at zero/i }));
    await fireEvent.click(screen.getByRole("option", { name: /fit to data/i }));

    expect(window.location.search).toBe("?range=all&y_axis=observed");
  });

  it("marks the opened result as the current chart point", async () => {
    mockResultEntry([
      sample("older", "2024-01-06T12:00:00Z"),
      sample("r1", "2024-01-07T12:00:00Z"),
    ]);
    render(TrendPage, {
      props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY },
    });
    await waitFor(() => screen.getByRole("link", { name: "sha-r1" }));
    expect(document.querySelector(".chart-stub")).toHaveAttribute("data-current-index", "1");
  });

  it("shows the error state when loading fails", async () => {
    GET.mockResolvedValue({ data: { detail: "boom" }, status: 400 });
    render(TrendPage, { props: { source: RESULT_SOURCE, query: DEFAULT_TREND_QUERY } });
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(/failed to load series/i));
    expect(screen.getByRole("link", { name: /open result details/i })).toHaveAttribute(
      "href",
      "/results/r1",
    );
  });

  it("refreshes the trend and calls out newly arrived results", async () => {
    // The write-capability check is the first request.
    GET.mockResolvedValueOnce({ status: 200, data: { can_write_results: false } }).mockResolvedValueOnce({ status: 200,
      data: benchmarkHistory([sample("r1", "2024-01-07T12:00:00Z")]),
    }).mockResolvedValueOnce({ status: 200,
      data: benchmarkHistory([
        sample("r1", "2024-01-07T12:00:00Z"),
        sample("r2", "2024-01-08T12:00:00Z"),
      ]),
    });
    render(TrendPage, {
      props: {
        source: { kind: "benchmark", benchmarkId: "b1" },
        query: ALL_TREND_QUERY,
      },
    });

    await waitFor(() => expect(screen.getByText(/^1 machine result$/i)).toBeInTheDocument());
    await fireEvent.click(screen.getByRole("button", { name: "Refresh" }));

    await waitFor(() => expect(screen.getByText("1 new result")).toBeInTheDocument());
    expect(
      within(screen.getByLabelText("Trend summary")).getByText("2 machine results"),
    ).toBeInTheDocument();
    expect(screen.getByText(/m5 · sha-r2 · Jan 8, 2024/)).toBeInTheDocument();
    const historyRows = within(screen.getByRole("region", { name: "Trend history" }))
      .getAllByRole("row")
      .slice(1);
    expect(historyRows[0]).toHaveTextContent("sha-r2");
  });

  it("keeps the selected result when a refresh inserts an earlier point", async () => {
    // The write-capability check is the first request.
    GET.mockResolvedValueOnce({ status: 200, data: { can_write_results: false } }).mockResolvedValueOnce({ status: 200,
      data: benchmarkHistory([
        sample("r1", "2024-01-07T12:00:00Z"),
        sample("r3", "2024-01-09T12:00:00Z"),
      ]),
    }).mockResolvedValueOnce({ status: 200,
      data: benchmarkHistory([
        sample("r1", "2024-01-07T12:00:00Z"),
        sample("r2", "2024-01-08T12:00:00Z"),
        sample("r3", "2024-01-09T12:00:00Z"),
      ]),
    });
    render(TrendPage, {
      props: {
        source: { kind: "benchmark", benchmarkId: "b1" },
        query: ALL_TREND_QUERY,
        baseUrl: "https://benchdb.example",
      },
    });

    await waitFor(() => screen.getByRole("link", { name: "sha-r3" }));
    await fireEvent.click(screen.getByRole("link", { name: "sha-r3" }).closest("tr")!);
    expect(document.querySelector(".chart-stub")).toHaveAttribute("data-selected-index", "1");

    await fireEvent.click(screen.getByRole("button", { name: "Refresh" }));

    await waitFor(() => expect(screen.getByText("1 new result")).toBeInTheDocument());
    expect(screen.getByRole("region", { name: /selected point/i })).toHaveTextContent("r3");
    expect(screen.getByRole("region", { name: /history export/i })).toHaveTextContent(
      "benchdb history export r3",
    );
    expect(document.querySelector(".chart-stub")).toHaveAttribute("data-selected-index", "2");
  });

  it("shows the no-history state for an empty series", async () => {
    mockResultEntry([]);
    render(TrendPage, { props: { source: RESULT_SOURCE, query: DEFAULT_TREND_QUERY } });
    await waitFor(() => expect(screen.getByText(/no default-branch history/i)).toBeInTheDocument());
  });

  it("anchors the default range at the newest series result instead of wall-clock today", async () => {
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z")]);
    render(TrendPage, { props: { source: RESULT_SOURCE, query: DEFAULT_TREND_QUERY } });
    await waitFor(() => expect(screen.getByText(/^1 machine result$/i)).toBeInTheDocument());
    expect(screen.queryByText(/no points in the selected range/i)).not.toBeInTheDocument();
  });

  it("gives the dates of the results in the range", async () => {
    mockResultEntry(["2024-01-01", "2024-03-01", "2024-03-20"].map((day, i) => sample(`r${i}`, `${day}T12:00:00Z`)));
    const { rerender } = render(TrendPage, { props: {
      source: RESULT_SOURCE,
      query: { ...DEFAULT_TREND_QUERY, range: { mode: "custom", from: "2024-02-20", to: "2024-03-10" } },
    } });
    const summary = await screen.findByLabelText("Trend summary");
    const day = (iso: string) => formatDate(`${iso}T12:00:00Z`);
    expect(summary).toHaveTextContent(`1 machine result 1 commit ${day("2024-03-01")} – ${day("2024-03-01")}`);
    await rerender({ query: ALL_TREND_QUERY });
    expect(summary).toHaveTextContent(`${day("2024-01-01")} – ${day("2024-03-20")}`);
  });

  it("tells when a commit was made from when it was measured", async () => {
    mockResultEntry([sample("r1", "2024-06-03T12:00:00Z", 1, { result_timestamp: "2024-11-01T12:00:00Z" })]);
    render(TrendPage, { props: { source: RESULT_SOURCE, query: DEFAULT_TREND_QUERY } });
    expect(await screen.findByRole("columnheader", { name: "committed" })).toBeInTheDocument();
    await fireEvent.click(screen.getByRole("button", { name: formatDateTime(Date.UTC(2024, 5, 3, 12)) }));
    const panel = screen.getByRole("region", { name: "Selected point" });
    expect(within(panel).getByText("measured").nextElementSibling).toHaveTextContent(formatDateTime(Date.UTC(2024, 10, 1, 12)));
  });

  it("starts with a range that has the linked result", async () => {
    const shown = async (linked: string, query: TrendQuery = DEFAULT_TREND_QUERY) => {
      mockResultEntry([sample("r1", linked), sample("r2", "2024-12-01T12:00:00Z")]);
      const { unmount } = render(TrendPage, { props: { source: RESULT_SOURCE, query } });
      await screen.findByRole("table");
      const range = screen.getByRole("button", { name: /all time|last \d+ days/i }).textContent!.trim();
      const linkedRow = screen.queryByRole("link", { name: "sha-r1" }) !== null;
      unmount();
      return [range, linkedRow];
    };
    expect(await shown("2024-11-01T12:00:00Z")).toEqual(["Last 90 days", true]);
    expect(await shown("2024-05-15T12:00:00Z")).toEqual(["Last 365 days", true]);
    expect(await shown("2022-05-15T12:00:00Z")).toEqual(["All time", true]);
    const chosen: TrendQuery = { ...DEFAULT_TREND_QUERY, range: { mode: "relative", days: 90 } };
    expect(await shown("2024-05-15T12:00:00Z", chosen)).toEqual(["Last 90 days", false]);
  });

  it("selects a point and sets it as baseline with the keyboard", async () => {
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z"), sample("r2", "2024-01-08T12:00:00Z")]);
    render(TrendPage, { props: { source: RESULT_SOURCE, query: DEFAULT_TREND_QUERY } });
    const point = await screen.findByRole("button", { name: formatDateTime(Date.UTC(2024, 0, 7, 12)) });
    const user = userEvent.setup();
    while (document.activeElement !== point) {
      await user.tab();
      expect(document.body).not.toHaveFocus();
    }
    await user.keyboard("{Enter}");
    expect(screen.getByRole("region", { name: "Selected point" })).toHaveFocus();
    expect(point).toHaveAttribute("aria-pressed", "true");
    for (let stops = 0; stops < 3; stops++) await user.tab();
    expect(screen.getByRole("button", { name: "set baseline" })).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.getByText("baseline: sha-r1")).toBeInTheDocument();
  });

  it("writes control changes to the URL, preserving the entry path", async () => {
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z")]);
    render(TrendPage, {
      props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY },
    });
    await waitFor(() => screen.getByRole("combobox", { name: /band: ±2σ/i }));
    await fireEvent.click(screen.getByRole("combobox", { name: /band: ±2σ/i }));
    await fireEvent.click(screen.getByRole("option", { name: "±5σ" }));
    expect(window.location.pathname).toBe("/benchmarks/history/r1");
    expect(window.location.search).toBe("?range=all&sigma=5");
  });

  it("renders a capped history table with progressive reveal", async () => {
    mockResultEntry(manySamples(250));
    render(TrendPage, {
      props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY },
    });

    await waitFor(() => screen.getByText(/showing 200 of 250 points/i));
    expect(screen.queryByText("sha-r0")).not.toBeInTheDocument();
    expect(screen.getByText("sha-r249")).toBeInTheDocument();

    await fireEvent.click(screen.getByRole("button", { name: /show more/i }));
    expect(screen.queryByText(/showing \d+ of/i)).not.toBeInTheDocument();
    expect(screen.getByText("sha-r0")).toBeInTheDocument();
  });

  it("summarizes and filters flagged points before applying the history cap", async () => {
    const samples = Array.from({ length: 250 }, (_, i) =>
      sample(`r${i}`, new Date(Date.UTC(2024, 0, i + 1, 12)).toISOString(), i + 1),
    );
    samples[10] = sample("r10", "2024-01-11T12:00:00Z", 10, {
      zscorestats: zstats({ is_outlier: true, residual: 0.3, rolling_stddev: 0.1 }),
    });
    samples[12] = sample("r12", "2024-01-13T12:00:00Z", 12, {
      zscorestats: zstats({ is_step: true }),
    });
    mockResultEntry(samples);
    render(TrendPage, {
      props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY },
    });

    await waitFor(() => screen.getByText(/^250 machine results$/i));
    const summary = screen.getByLabelText(/trend summary/i);
    expect(within(summary).getByText(/^1 outlier$/i)).toBeInTheDocument();
    expect(within(summary).getByText(/^1 step$/i)).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "sha-r10" })).not.toBeInTheDocument();
    await fireEvent.click(screen.getByRole("button", { name: /outliers 1/i }));
    expect(screen.getByText(/showing 1 of 1 filtered points/i)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "sha-r10" })).toBeInTheDocument();
    expect(screen.queryByText("sha-r249")).not.toBeInTheDocument();

    await fireEvent.click(screen.getByRole("button", { name: /steps 1/i }));
    expect(screen.getByRole("link", { name: "sha-r12" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "sha-r10" })).not.toBeInTheDocument();
  });

  it("keeps trend identity and compare state in a compact context", async () => {
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z"), sample("r2", "2024-01-08T12:00:00Z")]);
    render(TrendPage, {
      props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY },
    });

    await waitFor(() => screen.getByRole("heading", { name: "demo-benchmark" }));
    expect(screen.getByRole("main")).toHaveClass("trend-page");
    const context = screen.getByRole("region", { name: /trend context/i });
    expect(context).toHaveClass("trend-context");
    expect(within(context).getByRole("heading", { name: "demo-benchmark" })).toBeInTheDocument();
    expect(within(context).getByRole("button", { name: "All time" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /all 2/i })).toBeInTheDocument();

    await fireEvent.click(screen.getByText("sha-r1").closest("tr")!);
    await fireEvent.click(screen.getByRole("button", { name: "set baseline" }));
    expect(within(context).getByText(/baseline: sha-r1/i)).toBeInTheDocument();
    expect(within(context).getByText(/pick both points to compare/i)).toBeInTheDocument();
  });

  it("quotes a server URL the shell would split in the export command", async () => {
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z"), sample("r2", "2024-01-08T12:00:00Z", 1.4)]);
    render(TrendPage, {
      props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY, baseUrl: "https://benchdb.example/tools/bench&dev" },
    });

    await waitFor(() => screen.getByRole("link", { name: "sha-r2" }));
    await fireEvent.click(screen.getByRole("link", { name: "sha-r2" }).closest("tr")!);

    expect(screen.getByRole("region", { name: /history export/i })).toHaveTextContent(
      "benchdb history export r2 --server 'https://benchdb.example/tools/bench&dev' --output history.csv",
    );
  });

  it("renders a selected-point inspector with compare and history export actions", async () => {
    mockResultEntry([
      sample("r1", "2024-01-07T12:00:00Z"),
      sample("r2", "2024-01-08T12:00:00Z", 1.4, {
        zscorestats: zstats({ is_outlier: true, residual: 0.3, rolling_stddev: 0.1 }),
      }),
    ]);
    render(TrendPage, {
      props: {
        source: RESULT_SOURCE,
        query: ALL_TREND_QUERY,
        baseUrl: "https://benchdb.example",
      },
    });

    await waitFor(() => screen.getByRole("link", { name: "sha-r2" }));
    await fireEvent.click(screen.getByRole("link", { name: "sha-r2" }).closest("tr")!);

    const inspector = screen.getByRole("region", { name: /selected point/i });
    expect(within(inspector).getByText("sha-r2")).toBeInTheDocument();
    expect(within(inspector).getByText("r2")).toBeInTheDocument();
    expect(within(inspector).getByText("3.00σ worse")).toBeInTheDocument();
    expect(within(inspector).getByText("outlier")).toBeInTheDocument();
    expect(within(inspector).getByRole("link", { name: /open result/i })).toHaveAttribute(
      "href",
      "/results/r2",
    );
    expect(within(inspector).getByRole("button", { name: "set baseline" })).toBeInTheDocument();
    expect(within(inspector).getByRole("button", { name: "set contender" })).toBeInTheDocument();

    const exportPanel = screen.getByRole("region", { name: /history export/i });
    expect(exportPanel).toHaveTextContent(
      "benchdb history export r2 --server https://benchdb.example --output history.csv",
    );
    expect(
      within(exportPanel).getByRole("button", { name: /copy export command/i }),
    ).toBeInTheDocument();
  });

  it("resets the copied export state when the selected point changes", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z"), sample("r2", "2024-01-08T12:00:00Z")]);
    render(TrendPage, {
      props: {
        source: RESULT_SOURCE,
        query: ALL_TREND_QUERY,
        baseUrl: "https://benchdb.example",
      },
    });

    await waitFor(() => screen.getByText("sha-r1"));
    await fireEvent.click(screen.getByText("sha-r1").closest("tr")!);
    await fireEvent.click(screen.getByRole("button", { name: /copy export command/i }));
    await waitFor(() => expect(screen.getByText("copied")).toBeInTheDocument());
    expect(writeText).toHaveBeenLastCalledWith(
      "benchdb history export r1 --server https://benchdb.example --output history.csv",
    );

    await fireEvent.click(screen.getByRole("link", { name: "sha-r2" }).closest("tr")!);
    expect(screen.queryByText("copied")).not.toBeInTheDocument();
    expect(screen.getByRole("region", { name: /history export/i })).toHaveTextContent(
      "benchdb history export r2 --server https://benchdb.example --output history.csv",
    );
  });

  it.each([[true, "copied"], [false, "copying failed"]])("copies the export command over plain HTTP: %s", async (works, message) => {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
    let selection = "";
    document.execCommand = vi.fn(() => {
      selection = document.querySelector("textarea")!.value;
      return works;
    });
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z")]);
    render(TrendPage, { props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY, baseUrl: "https://benchdb.example" } });
    await fireEvent.click(await screen.findByRole("button", { name: /copy export command/i }));
    expect(await screen.findByText(message)).toBeInTheDocument();
    expect(selection).toBe("benchdb history export r1 --server https://benchdb.example --output history.csv");
  });

  it("ignores a stale clipboard completion after the selected point changes", async () => {
    let resolveWrite!: () => void;
    const writeText = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          resolveWrite = resolve;
        }),
    );
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z"), sample("r2", "2024-01-08T12:00:00Z")]);
    render(TrendPage, {
      props: {
        source: RESULT_SOURCE,
        query: ALL_TREND_QUERY,
        baseUrl: "https://benchdb.example",
      },
    });

    await waitFor(() => screen.getByText("sha-r1"));
    await fireEvent.click(screen.getByText("sha-r1").closest("tr")!);
    await fireEvent.click(screen.getByRole("button", { name: /copy export command/i }));
    await fireEvent.click(screen.getByRole("link", { name: "sha-r2" }).closest("tr")!);
    expect(screen.queryByText("copied")).not.toBeInTheDocument();

    resolveWrite();
    await Promise.resolve();
    await Promise.resolve();
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.queryByText("copied")).not.toBeInTheDocument();
    expect(screen.getByRole("region", { name: /history export/i })).toHaveTextContent(
      "benchdb history export r2 --server https://benchdb.example --output history.csv",
    );
  });

  it.each(["", "/tools/bench"])("keeps the compare link and navigation under prefix %s", async (prefix) => {
    const base = document.createElement("base");
    base.href = `${prefix}/`;
    document.head.append(base);
    try {
      mockResultEntry([sample("r1", "2024-01-07T12:00:00Z"), sample("r2", "2024-01-08T12:00:00Z")]);
      render(TrendPage, {
        props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY },
      });
      await waitFor(() => screen.getByText("sha-r1"));
      await fireEvent.click(screen.getByText("sha-r1").closest("tr")!);
      await fireEvent.click(screen.getByRole("button", { name: "set baseline" }));
      expect(screen.getByText(/pick both points to compare/i)).toBeInTheDocument();
      await fireEvent.click(screen.getByRole("link", { name: "sha-r2" }).closest("tr")!);
      await fireEvent.click(screen.getByRole("button", { name: "set contender" }));
      const compare = screen.getByRole("link", { name: "Compare" });
      expect(compare).toHaveAttribute(
        "href",
        `${prefix}/compare?baseline=r1&contender=r2`,
      );
      await fireEvent.click(compare);
      expect(window.location.pathname + window.location.search).toBe(
        `${prefix}/compare?baseline=r1&contender=r2`,
      );
    } finally {
      base.remove();
    }
  });

  it("rejects compare picks from different fingerprint segments", async () => {
    const fleet = benchmarkHistory([sample("r1", "2024-01-07T12:00:00Z")]);
    fleet.tracks[0]!.segments.push({
      history_fingerprint: "fp2",
      context: { compiler: "clang" },
      hardware: { id: "h1", type: "machine", name: "m5", hash: "hw1" },
      samples: [sample("r2", "2024-01-08T12:00:00Z")],
    });
    GET.mockResolvedValue({ status: 200,  data: fleet });
    render(TrendPage, {
      props: { source: { kind: "benchmark", benchmarkId: "b1" }, query: ALL_TREND_QUERY },
    });

    await waitFor(() => screen.getByText("sha-r1"));
    await fireEvent.click(screen.getByText("sha-r1").closest("tr")!);
    await fireEvent.click(screen.getByRole("button", { name: "set baseline" }));
    await fireEvent.click(screen.getByRole("link", { name: "sha-r2" }).closest("tr")!);
    await fireEvent.click(screen.getByRole("button", { name: "set contender" }));

    expect(screen.queryByRole("link", { name: "Compare" })).not.toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent(/same machine, environment, and unit/i);
  });

  it("clears the compare picks", async () => {
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z")]);
    render(TrendPage, {
      props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY },
    });
    await waitFor(() => screen.getByText("sha-r1"));
    await fireEvent.click(screen.getByText("sha-r1").closest("tr")!);
    await fireEvent.click(screen.getByRole("button", { name: "set baseline" }));
    await fireEvent.click(screen.getByRole("button", { name: "clear" }));
    expect(screen.queryByText(/pick both points to compare/i)).not.toBeInTheDocument();
  });

  it("keeps the compare bar across range changes", async () => {
    mockResultEntry([sample("r1", "2024-01-07T12:00:00Z")]);
    const { rerender } = render(TrendPage, {
      props: { source: RESULT_SOURCE, query: ALL_TREND_QUERY },
    });
    await waitFor(() => screen.getByText("sha-r1"));
    await fireEvent.click(screen.getByText("sha-r1").closest("tr")!);
    await fireEvent.click(screen.getByRole("button", { name: "set baseline" }));
    await rerender({
      query: { ...DEFAULT_TREND_QUERY, range: { mode: "relative", days: 30 } },
    });
    expect(screen.queryByText(/no points in the selected range/i)).not.toBeInTheDocument();
    expect(screen.getByText(/pick both points to compare/i)).toBeInTheDocument();
  });

  it("loads by fingerprint and surfaces the mixed-unit banner", async () => {
    GET.mockImplementation(async (url: string) => {
      if (url.startsWith("/api/benchmarks/")) {
        return { status: 200,
          data: benchmarkHistory(
            [
              sample("r1", "2024-01-07T12:00:00Z"),
              { ...sample("r2", "2024-01-08T12:00:00Z"), unit: "ms" },
            ],
            null,
          ),
        };
      }
      throw new Error(`unexpected ${url}`);
    });
    window.history.replaceState(null, "", "/benchmarks/b1");
    render(TrendPage, {
      props: {
        source: { kind: "benchmark", benchmarkId: "b1" },
        query: ALL_TREND_QUERY,
      },
    });
    await waitFor(() => screen.getByRole("heading", { name: "demo-benchmark" }));
    expect(screen.getByRole("alert")).toHaveTextContent(/mixes units/);
    expect(screen.getByText(/chart unavailable/i)).toBeInTheDocument();
    expect(document.querySelector(".chart-stub")).toBeNull();
  });

  it("treats unitless and measured samples as mixed units", async () => {
    GET.mockResolvedValue({ status: 200,
      data: benchmarkHistory(
        [
          sample("r1", "2024-01-07T12:00:00Z", 1, { unit: null }),
          sample("r2", "2024-01-08T12:00:00Z", 2),
        ],
        null,
      ),
    });
    render(TrendPage, {
      props: { source: { kind: "benchmark", benchmarkId: "b1" }, query: ALL_TREND_QUERY },
    });

    await waitFor(() => screen.getByRole("heading", { name: "demo-benchmark" }));
    expect(screen.getByRole("alert")).toHaveTextContent(/unit not set, s/);
    expect(document.querySelector(".chart-stub")).toBeNull();
  });
});
