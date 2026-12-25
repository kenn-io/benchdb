import type { AxiosInstance } from "axios";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/svelte";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { getBenchDB } from "../api/benchdb";
import { DEFAULT_SUITE_QUERY, parseSuiteQuery } from "../router";
import SuitePage from "./SuitePage.svelte";

const GET = vi.fn();
const client = getBenchDB({ get: GET } as unknown as AxiosInstance);
vi.mock("../api/client", () => ({ createBenchDBClient: () => client }));

const repository = "https://github.com/org/repo";

function trends(hardware: string, scale: number) {
  const commits = Array.from({ length: 10 }, (_, i) => ({
    sha: `${i}`.repeat(40), timestamp: new Date(Date.UTC(2026, 0, 1, i)).toISOString(), title: `Change ${i} (#${100 + i})`,
  }));
  const one = (name: string, before: number, after: number) => ({
    history_fingerprint: `${hardware}-${name}`, name: `suite-${name}`, tags: {}, context: {}, unit: "s", less_is_better: true,
    points: commits.map((_, i) => ({ commit: i, value: scale * (i < 5 ? before : after), result_id: `${hardware}-${name}-${i}` })),
    steps: before === after ? [] : [{
      commit: 5, previous_commit: 4, before: scale * before, after: scale * after,
      change_percent: (after / before - 1) * 100, status: after < before ? "improved" : "regressed",
    }],
  });
  return { repository, hardware, older_commits: false, commits, series: [one("q1", 2, 1), one("q2", 2, 2), one("total", 4, 3)] };
}

let withResults: string[];
beforeEach(() => {
  withResults = ["bench-01", "bench-02"];
  GET.mockReset();
  GET.mockImplementation(async (path: string, config: { params: { hardware: string } }) => {
    if (path === "/api/machines") return { status: 200, data: { machines: ["bench-00", "bench-01", "bench-02"] } };
    const { hardware } = config.params;
    const found = trends(hardware, hardware === "bench-02" ? 10 : 1);
    return { status: 200, data: withResults.includes(hardware) ? found : { ...found, commits: [], series: [] } };
  });
  window.history.replaceState(null, "", "/suites");
});

const query = { ...DEFAULT_SUITE_QUERY, repository, name: "suite-*" };
const currentQuery = () => parseSuiteQuery(window.location.search);

describe("SuitePage", () => {
  it("shows each machine with its own values, without the ones that have no results", async () => {
    render(SuitePage, { props: { query } });
    const one = await screen.findByRole("region", { name: "bench-01" });
    const two = screen.getByRole("region", { name: "bench-02" });
    expect(screen.queryByRole("region", { name: "bench-00" })).toBeNull();
    const total = (machine: HTMLElement) => machine.querySelector(".row.total")!.textContent!.replace(/\s+/g, " ");
    expect(total(one)).toContain("3 s −25%");
    expect(total(two)).toContain("30 s −25%");
    expect(within(one).getByRole("link", { name: "q1" })).toHaveAttribute("href", expect.stringContaining("/series/bench-01-q1"));
  });

  it("asks only for the machine in the address", async () => {
    render(SuitePage, { props: { query: { ...query, machines: ["bench-02"], commits: 100 } } });
    await screen.findByRole("region", { name: "bench-02" });
    const asked = GET.mock.calls.filter(([path]) => path === "/api/trends").map(([, config]) => config.params);
    expect(asked).toEqual([{ repository, hardware: "bench-02", name: "suite-*", commits: 100 }]);
  });

  it("names the commit, the size of each change, and links to its possible causes", async () => {
    render(SuitePage, { props: { query: { ...query, machines: ["bench-01"] } } });
    const changes = await screen.findByRole("region", { name: "Changes on bench-01" });
    expect(within(changes).getAllByRole("listitem")).toHaveLength(1);
    expect(within(changes).getByRole("link", { name: "#105" })).toHaveAttribute("href", `${repository}/pull/105`);
    expect(within(changes).getByText("total −25%")).toBeInTheDocument();
    expect(within(changes).getByText("q1 −50%")).toBeInTheDocument();
    const range = encodeURIComponent(`${"4".repeat(40)}...${"5".repeat(40)}`);
    expect(within(changes).getByRole("link", { name: "Commits since the last result" })).toHaveAttribute("href", `${repository}/compare/${range}`);
  });

  it("walks through the commits with the keyboard and measures from the chosen one", async () => {
    render(SuitePage, { props: { query: { ...query, machines: ["bench-01"] } } });
    const slider = await screen.findByRole("slider", { name: "Commit" });
    await fireEvent.keyDown(slider, { key: "Home" });
    await fireEvent.keyDown(slider, { key: "ArrowRight" });
    expect(slider).toHaveAttribute("aria-valuenow", "2");
    const panel = screen.getByRole("region", { name: "Commit" });
    expect(within(panel).getByText("4 s")).toBeInTheDocument();
    expect(within(panel).getByRole("link", { name: "Result" })).toHaveAttribute("href", expect.stringContaining("/results/bench-01-total-1"));
    expect(within(panel).getByRole("link", { name: "Compare with the result before" }))
      .toHaveAttribute("href", expect.stringContaining("baseline=bench-01-total-0&contender=bench-01-total-1"));
    await fireEvent.click(within(panel).getByRole("button", { name: "Measure change from here" }));
    expect(currentQuery().base).toBe("1".repeat(40));
  });

  it("keeps the view in the address", async () => {
    render(SuitePage, { props: { query: { ...query, machines: ["bench-01"] } } });
    await fireEvent.click(await screen.findByRole("button", { name: "Largest change" }));
    expect(currentQuery()).toMatchObject({ name: "suite-*", machines: ["bench-01"], sort: "change" });
  });

  it("shows the server's reason and tries again", async () => {
    GET.mockResolvedValueOnce({ status: 200, data: { machines: ["bench-01"] } });
    GET.mockResolvedValueOnce({ status: 422, data: { detail: "too many series match" } });
    render(SuitePage, { props: { query } });
    expect(await screen.findByRole("alert")).toHaveTextContent("too many series match");
    await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("region", { name: "bench-01" })).toBeInTheDocument();
  });

  it("lists the suites of a project over all pages", async () => {
    const page = (names: string[], next: string | null) => ({
      status: 200,
      data: {
        benchmarks: names.map((name) => ({
          name: `suite-${name}`, repository, machine_names: ["bench-01"], status: "stable", latest_commit_timestamp: "2026-01-01T00:00:00Z",
        })),
        next_page_cursor: next,
      },
    });
    GET.mockReset();
    GET.mockResolvedValueOnce(page(["q1", "q2", "q3"], "more")).mockResolvedValueOnce(page(["q4", "q5"], null));
    render(SuitePage, { props: { query: { ...DEFAULT_SUITE_QUERY, repository } } });
    await fireEvent.click(await screen.findByRole("link", { name: "suite-*" }));
    await waitFor(() => expect(currentQuery()).toMatchObject({ repository, name: "suite-*", machines: ["bench-01"] }));
  });
});
