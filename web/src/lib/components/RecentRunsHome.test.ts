import { getBenchDB } from "../api/benchdb";
import type { AxiosInstance } from "axios";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { DEFAULT_HOME_QUERY } from "../router";
import RecentRunsHome from "./RecentRunsHome.svelte";

const GET = vi.fn();
vi.mock("../api/client", () => ({
  createBenchDBClient: () => (getBenchDB({ get: GET } as unknown as AxiosInstance)),
}));

const run = (overrides: Record<string, unknown> = {}) => ({
  run_id: "run-a",
  run_reason: "nightly",
  run_tags: { arch: "x86" },
  machine_names: ["m5"],
  batch_count: 1,
  latest_batch_id: "batch-a",
  result_count: 180,
  error_count: 1,
  series_count: 90,
  latest_result_id: "result-a",
  repository: "https://github.com/apache/arrow",
  commit_sha: "abcdef123456",
  first_result_at: "2026-01-01T00:00:00Z",
  last_result_at: "2026-01-02T00:00:00Z",
  attention_checked: true,
  commit: {
    hash: "abcdef123456",
    repository: "https://github.com/apache/arrow",
    message: "Improve vector kernel dispatch",
    author_name: "Contributor A",
    author_login: "contributor-a",
    author_avatar: "https://avatars.githubusercontent.com/u/12345?v=4",
    timestamp: "2026-01-02T00:00:00Z",
  },
  ...overrides,
});

beforeEach(() => {
  GET.mockReset();
  window.history.replaceState(null, "", "/");
});

describe("RecentRunsHome", () => {
  it("renders benchmark run triage around commit, author, and machine identity", async () => {
    GET.mockResolvedValueOnce({ status: 200,
      data: {
        attention_runs: 1,
        runs: [
          run({
            attention: {
              status: "failure",
              status_reason: "lookback regression detected",
              report_url: "/ci/report?run_ids=run-a&baseline=fork_point",
              summary: {
                compared: 4,
                regressions: 2,
                benchmark_errors: 0,
                missing_baseline: 0,
                not_comparable: 0,
              },
            },
          }),
          run({ run_id: "run-b", error_count: 0 }),
        ],
      },
    });

    render(RecentRunsHome, { props: {} });

    expect(screen.getByText(/loading/i)).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("heading", { name: "Runs" })).toBeInTheDocument());

    expect(screen.getByLabelText("Recent run summary")).toHaveTextContent("On this page: 2 runs");
    expect(screen.getByText(/360 results/i)).toBeInTheDocument();
    expect(screen.getAllByText(/1 error/i)).not.toHaveLength(0);
    expect(screen.getByText(/1 machine/i)).toBeInTheDocument();
    const filters = screen.getByRole("navigation", { name: "Filter runs" });
    expect(within(filters).getByRole("link", { name: "All runs" })).toHaveAttribute("aria-current", "true");
    expect(within(filters).getByRole("link", { name: "Needs attention 1" })).toHaveAttribute("href", "/?attention=1");
    expect(screen.getByRole("link", { name: "2 regressions, CI report" })).toHaveAttribute(
      "href",
      "/ci/report?run_ids=run-a&baseline=fork_point",
    );
    // Each link's accessible name is its visible text, so voice control and
    // screen-reader link lists match what is on screen (WCAG 2.5.3).
    const runLinks = screen.getAllByRole("link", { name: "Improve vector kernel dispatch" });
    expect(runLinks.map((link) => link.getAttribute("href"))).toContain("/runs/run-a");
    expect(screen.getAllByRole("link", { name: "batch batch-a" })[0]).toHaveAttribute("href", "/batches/batch-a");
    expect(screen.getAllByText("nightly", { selector: ".reason-chip" })).toHaveLength(2);
    expect(screen.getAllByRole("link", { name: "Open commit abcdef12 on GitHub" })[0]).toHaveAttribute(
      "href",
      "https://github.com/apache/arrow/commit/abcdef123456",
    );
    expect(screen.getAllByRole("columnheader").map((th) => th.textContent)).toEqual(["Commit", "Run", "Results", "When"]);
    const when = screen.getAllByRole("time")[0]!;
    expect(when).toHaveAttribute("datetime", "2026-01-02T00:00:00Z");
    expect(when.textContent).toMatch(/ago|yesterday|last/);
  });

  it("loads runs for the URL's project and names the project", async () => {
    GET.mockResolvedValueOnce({ status: 200,
      data: {
        runs: [
          run({
            run_id: "run-arrow-go",
            repository: "https://github.com/apache/arrow-go",
            commit: {
              ...run().commit,
              repository: "https://github.com/apache/arrow-go",
            },
          }),
        ],
      },
    });

    render(RecentRunsHome, {
      props: { query: { ...DEFAULT_HOME_QUERY, repository: "https://github.com/apache/arrow-go" } },
    });

    await waitFor(() => expect(screen.getByRole("heading", { name: "Runs" })).toBeInTheDocument());
    expect(screen.getByText("apache/arrow-go", { selector: ".eyebrow" })).toBeInTheDocument();
    expect(GET).toHaveBeenCalledWith("/api/runs/recent", { params: {
          page_size: 25,
          repository: "https://github.com/apache/arrow-go",
        } });
  });

  it("uses compact production identifiers without losing full link targets", async () => {
    const longRunID = "66f23037065241d6ac22aaeaea96d29b";
    const longBatchID = "66f23037065241d6ac22aaeaea96d29b-1p";
    GET.mockResolvedValueOnce({ status: 200,
      data: {
        runs: [
          run({
            run_id: longRunID,
            latest_batch_id: longBatchID,
            repository: "https://github.com/apache/arrow",
            result_count: 4568,
            series_count: 4568,
            error_count: 0,
          }),
        ],
      },
    });

    render(RecentRunsHome, { props: {} });

    await waitFor(() => expect(screen.getByRole("heading", { name: "Runs" })).toBeInTheDocument());
    expect(screen.getByText("66f230370652…ea96d29b")).toHaveAttribute("title", longRunID);
    expect(screen.getByText("batch 66f230370652…29b-1p")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Improve vector kernel dispatch" })).toHaveAttribute(
      "href",
      `/runs/${longRunID}`,
    );
    const batchLink = screen.getByRole("link", { name: "batch 66f230370652…29b-1p" });
    expect(batchLink).toHaveAttribute("href", `/batches/${longBatchID}`);
    expect(batchLink).toHaveAttribute("title", longBatchID);
  });

  it("adds a project column only when runs span several projects", async () => {
    GET.mockResolvedValueOnce({ status: 200,
      data: {
        runs: [
          run({ run_id: "run-a", run_reason: null, error_count: 0 }),
          run({ run_id: "run-b", run_reason: null, error_count: 0, repository: "https://github.com/apache/arrow-go" }),
        ],
      },
    });
    render(RecentRunsHome, { props: {} });
    await waitFor(() => expect(screen.getByRole("heading", { name: "Runs" })).toBeInTheDocument());
    expect(screen.getAllByRole("columnheader").map((th) => th.textContent)).toEqual(["Commit", "Project", "Run", "Results", "When"]);
    expect(screen.getByText("apache/arrow-go")).toBeInTheDocument();
    expect(screen.queryByText("0 errors")).not.toBeInTheDocument();
    expect(screen.queryByText("nightly")).toBeNull();
  });

  it("renders separate rows when one run_id spans two repositories", async () => {
    GET.mockResolvedValueOnce({ status: 200,
      data: {
        attention_runs: 1,
        runs: [
          run({
            run_id: "shared-run",
            repository: "https://github.com/apache/arrow",
            error_count: 0,
          }),
          run({
            run_id: "shared-run",
            repository: "https://github.com/apache/arrow-go",
            error_count: 0,
            commit: {
              ...run().commit,
              repository: "https://github.com/apache/arrow-go",
              message: "Arrow Go benchmark commit",
            },
            attention: {
              status: "failure",
              status_reason: "lookback regression detected",
              report_url: "/ci/report?run_ids=shared-run&baseline=fork_point",
              summary: {
                compared: 2,
                regressions: 1,
                benchmark_errors: 0,
                missing_baseline: 0,
                not_comparable: 0,
              },
            },
          }),
        ],
      },
    });

    render(RecentRunsHome, { props: {} });
    await waitFor(() => expect(screen.getByRole("heading", { name: "Runs" })).toBeInTheDocument());
    expect(screen.getByLabelText("Recent run summary")).toHaveTextContent("On this page: 2 runs");
    expect(screen.getAllByRole("columnheader").map((th) => th.textContent)).toEqual(["Commit", "Project", "Run", "Results", "When"]);
    expect(screen.getByText("apache/arrow")).toBeInTheDocument();
    expect(screen.getByText("apache/arrow-go")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "1 regression, CI report" })).toBeInTheDocument();
  });

  it("says nothing needs attention when the server counts no such runs", async () => {
    GET.mockResolvedValueOnce({ status: 200, data: { attention_runs: 0, runs: Array.from({ length: 7 }, (_, i) => run({ run_id: `run-${i}` })) } });
    render(RecentRunsHome, { props: {} });
    expect(await screen.findByLabelText("Recent run summary")).toHaveTextContent("Nothing needs attention");
    expect(screen.queryByRole("navigation", { name: "Filter runs" })).toBeNull();
  });

  it("shows unchecked runs as checking and reloads until their verdicts arrive", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      GET.mockResolvedValueOnce({ status: 200, data: { attention_runs: 0, runs: [run({ attention_checked: false })] } });
      GET.mockResolvedValueOnce({ status: 200, data: { attention_runs: 1, runs: [run({
        attention: {
          status: "action_required",
          status_reason: "missing baseline",
          report_url: "/ci/report?run_ids=run-a&baseline=fork_point",
          summary: { compared: 0, regressions: 0, benchmark_errors: 0, missing_baseline: 4, not_comparable: 0 },
        },
      })] } });
      render(RecentRunsHome, { props: {} });
      await vi.advanceTimersByTimeAsync(0);
      expect(screen.getByText("Checking…")).toBeInTheDocument();

      await vi.advanceTimersByTimeAsync(4000);
      expect(screen.getByRole("link", { name: "4 missing baselines, CI report" })).toBeInTheDocument();
      expect(screen.queryByText("Checking…")).toBeNull();

      await vi.advanceTimersByTimeAsync(20_000);
      expect(GET).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps an empty attention filter refreshing while verdicts are pending", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      GET.mockResolvedValueOnce({ status: 200, data: { attention_runs: 0, verdicts_pending: true, runs: [] } });
      GET.mockResolvedValueOnce({ status: 200, data: { attention_runs: 1, verdicts_pending: false, runs: [run({
        attention: {
          status: "failure",
          status_reason: "lookback regression detected",
          report_url: "/ci/report?run_ids=run-a&baseline=fork_point",
          summary: { compared: 3, regressions: 1, benchmark_errors: 0, missing_baseline: 0, not_comparable: 0 },
        },
      })] } });
      render(RecentRunsHome, { props: { query: { ...DEFAULT_HOME_QUERY, attention: true } } });
      await vi.advanceTimersByTimeAsync(0);
      expect(screen.getByText("Some runs are still being checked.")).toBeInTheDocument();

      await vi.advanceTimersByTimeAsync(4000);
      expect(screen.getByRole("link", { name: "1 regression, CI report" })).toBeInTheDocument();
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps refreshing long enough for a repository-wide recheck", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      const pending = { status: 200, data: { attention_runs: 0, verdicts_pending: true, runs: [run({ attention_checked: false })] } };
      const checked = { status: 200, data: { attention_runs: 1, verdicts_pending: false, runs: [run({
        attention: {
          status: "failure",
          status_reason: "lookback regression detected",
          report_url: "/ci/report?run_ids=run-a&baseline=fork_point",
          summary: { compared: 3, regressions: 1, benchmark_errors: 0, missing_baseline: 0, not_comparable: 0 },
        },
      })] } };
      let calls = 0;
      GET.mockImplementation(async () => (++calls <= 5 ? pending : checked));
      render(RecentRunsHome, { props: {} });

      await vi.advanceTimersByTimeAsync(40_000);
      expect(screen.getByText("Checking…")).toBeInTheDocument();
      await vi.advanceTimersByTimeAsync(10_000);
      expect(screen.getByRole("link", { name: "1 regression, CI report" })).toBeInTheDocument();

      const settledCalls = GET.mock.calls.length;
      await vi.advanceTimersByTimeAsync(120_000);
      expect(GET).toHaveBeenCalledTimes(settledCalls);
    } finally {
      vi.useRealTimers();
    }
  });

  it("stops refreshing after its time budget even if verdicts stay pending", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      GET.mockResolvedValue({ status: 200, data: { attention_runs: 0, verdicts_pending: true, runs: [run({ attention_checked: false })] } });
      render(RecentRunsHome, { props: {} });
      await vi.advanceTimersByTimeAsync(130_000);
      const calls = GET.mock.calls.length;
      await vi.advanceTimersByTimeAsync(300_000);
      expect(GET).toHaveBeenCalledTimes(calls);
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps the runs shown when a background refresh fails", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    try {
      GET.mockResolvedValueOnce({ status: 200, data: { attention_runs: 0, runs: [run({ attention_checked: false })] } });
      GET.mockResolvedValueOnce({ data: { detail: "statement timeout" }, status: 503 });
      GET.mockResolvedValueOnce({ status: 200, data: { attention_runs: 0, runs: [run()] } });
      render(RecentRunsHome, { props: {} });
      await vi.advanceTimersByTimeAsync(0);
      expect(screen.getByText("Checking…")).toBeInTheDocument();

      await vi.advanceTimersByTimeAsync(4000);
      expect(screen.getByRole("status")).toHaveTextContent("Couldn't refresh run verdicts: statement timeout");
      expect(screen.getByRole("table")).toBeInTheDocument();

      await vi.advanceTimersByTimeAsync(6000);
      expect(screen.queryByRole("status")).toBeNull();
      expect(screen.queryByText("Checking…")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("filters to runs that need attention", async () => {
    GET.mockResolvedValueOnce({ status: 200, data: { attention_runs: 0, runs: [] } });
    render(RecentRunsHome, { props: { query: { ...DEFAULT_HOME_QUERY, attention: true } } });
    expect(await screen.findByRole("heading", { name: "Nothing needs attention" })).toBeInTheDocument();
    expect(GET).toHaveBeenCalledWith("/api/runs/recent", { params: { page_size: 25, needs_attention: true } });
    const filters = screen.getByRole("navigation", { name: "Filter runs" });
    expect(within(filters).getByRole("link", { name: "Needs attention 0" })).toHaveAttribute("aria-current", "true");
    expect(screen.getByRole("link", { name: "Show all runs" })).toHaveAttribute("href", "/");
  });

  it("advances relative times while the page stays open", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
    try {
      vi.setSystemTime(new Date("2026-01-02T00:00:20Z"));
      GET.mockResolvedValueOnce({ status: 200, data: { runs: [run()] } });
      render(RecentRunsHome, { props: {} });
      const when = await screen.findByRole("time");
      expect(when).toHaveTextContent("just now");
      await vi.advanceTimersByTimeAsync(2 * 3600 * 1000);
      expect(when).toHaveTextContent("2 hours ago");
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows an error state", async () => {
    GET.mockResolvedValueOnce({ data: { detail: "statement timeout" }, status: 400 });
    render(RecentRunsHome, { props: {} });
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(/failed to load runs/i));
    expect(screen.getByText(/statement timeout/i)).toBeInTheDocument();
  });

  it("retries a failed load", async () => {
    GET.mockResolvedValueOnce({ data: { detail: "statement timeout" }, status: 400 });
    render(RecentRunsHome, { props: {} });
    const alert = await screen.findByRole("alert");

    GET.mockResolvedValueOnce({ status: 200, data: { runs: [run()] } });
    await fireEvent.click(within(alert).getByRole("button", { name: "Retry" }));

    expect(await screen.findByRole("link", { name: "Improve vector kernel dispatch" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("announces loading", () => {
    GET.mockReturnValueOnce(new Promise(() => {}));
    render(RecentRunsHome, { props: {} });
    expect(screen.getByRole("status")).toHaveTextContent("Loading runs…");
  });

  it("shows how to submit results before any run exists", async () => {
    GET.mockResolvedValueOnce({ status: 200, data: { runs: [] } });
    render(RecentRunsHome, { props: {} });
    await screen.findByText("No runs yet");

    expect(screen.getByText(`benchdb results submit "bench-results/*.json" --server ${window.location.origin}`))
      .toBeInTheDocument();
    expect(screen.getByRole("link", { name: "How to format and submit results" }))
      .toHaveAttribute("href", "https://benchdb.io/docs/submitting-results/");
    expect(screen.getByRole("link", { name: "account" })).toHaveAttribute("href", "/account");
  });

  it("leaves the submit hint out when a search finds nothing", async () => {
    GET.mockResolvedValueOnce({ status: 200, data: { runs: [] } });
    render(RecentRunsHome, { props: { query: { ...DEFAULT_HOME_QUERY, q: "abcdef" } } });
    await screen.findByText("No matching runs");
    expect(screen.queryByRole("button", { name: "Copy command" })).toBeNull();
  });
});

it("submits a commit URL search and resets pagination", async () => {
  GET.mockResolvedValueOnce({ status: 200,  data: { runs: [], repositories: [], has_more: false } });
  render(RecentRunsHome, { props: { query: { ...DEFAULT_HOME_QUERY, offset: 25 } } });
  await fireEvent.input(screen.getByRole("searchbox"), { target: { value: " commit/abcdef " } });
  await fireEvent.submit(screen.getByRole("search"));
  expect(new URLSearchParams(location.search).get("q")).toBe("commit/abcdef");
  expect(new URLSearchParams(location.search).has("offset")).toBe(false);
});

it("keeps the search and project when paging to older runs", async () => {
  GET.mockResolvedValueOnce({ status: 200,  data: { runs: [run()], repositories: [], has_more: true } });
  render(RecentRunsHome, {
    props: { query: { repository: "https://github.com/apache/arrow", q: "abcdef", offset: 25, attention: false } },
  });
  await waitFor(() => expect(screen.getByRole("link", { name: "Next" })).toBeInTheDocument());
  expect(GET).toHaveBeenCalledWith("/api/runs/recent", { params: {
    page_size: 25, repository: "https://github.com/apache/arrow", q: "abcdef", offset: 25,
  } });
  await fireEvent.click(screen.getByRole("link", { name: "Next" }));
  const params = new URLSearchParams(location.search);
  expect(params.get("offset")).toBe("50");
  expect(params.get("q")).toBe("abcdef");
  expect(params.get("repository")).toBe("https://github.com/apache/arrow");
});
