import type { AxiosInstance } from "axios";
import { fireEvent, render, screen, within } from "@testing-library/svelte";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { getBenchDB, type DashboardSection, type Release, type TrendSeries } from "../api/benchdb";
import { DEFAULT_DASHBOARD_VIEW, matchRoute, type DashboardRoute, type DashboardView } from "../router";
import DashboardList from "./DashboardList.svelte";
import DashboardPage from "./DashboardPage.svelte";

const GET = vi.fn();
let releases: Release[] | null;
const client = getBenchDB({
  get: async (path: string, config: unknown) =>
    path !== "/api/releases" ? GET(path, config) : releases === null ? { status: 502, data: { detail: "no answer" } } : { status: 200, data: { repository, releases } },
} as unknown as AxiosInstance);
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
      commit: 5, previous_commit: 4, candidates: 1, before: scale * before, after: scale * after,
      change_percent: (after / before - 1) * 100, status: after < before ? "improved" : "regressed",
    }],
  });
  return { repository, hardware, older_commits: false, commits, series: [one("q1", 2, 1), one("q2", 2, 2), one("total", 4, 3)] };
}

const definition = {
  name: "db", title: "Database", repository, updated_at: "2026-01-01T00:00:00Z", machines: ["bench-01", "bench-02"], commits: 100,
  sections: [
    { title: "Queries", benchmarks: ["suite-q*"], total: "suite-total" },
    { title: "First query", benchmarks: ["suite-q1"] },
  ],
};

let withResults: string[];
beforeEach(() => {
  withResults = ["bench-01", "bench-02"];
  releases = [];
  GET.mockReset();
  GET.mockImplementation(async (path: string, config: { params: { hardware: string; name: string[] } }) => {
    if (path === "/api/machines") return { status: 200, data: { machines: ["bench-00", "bench-01", "bench-02"] } };
    if (path === "/api/dashboards/db") return { status: 200, data: definition };
    if (path.startsWith("/api/dashboards/")) return { status: 404, data: { detail: "not found" } };
    const { hardware, name } = config.params;
    const found = trends(hardware, hardware === "bench-02" ? 10 : 1);
    if (!withResults.includes(hardware)) return { status: 200, data: { ...found, commits: [], series: [] } };
    return { status: 200, data: { ...found, series: found.series.filter((one) => name.includes(one.name) || (name[0]!.includes("*") && one.name !== "suite-total")) } };
  });
  window.history.replaceState(null, "", "/dashboards/db");
});

/** Changes fields of the definition and keeps every other answer. */
function define(fields: object) {
  const answer = GET.getMockImplementation()!;
  GET.mockImplementation(async (path: string, config: never) =>
    path === "/api/dashboards/db" ? { status: 200, data: { ...definition, ...fields } } : answer(path, config));
}

/** Serves a definition, and for each request the series and the number of commits that answer gives. */
function serve(sections: DashboardSection[], answer: (params: { name: string[]; commits: number }) => { count: number; series: Partial<TrendSeries>[] }) {
  GET.mockImplementation(async (path: string, config: { params: { name: string[]; commits: number } }) => {
    if (path !== "/api/trends") return { status: 200, data: { ...definition, sections } };
    const { count, series } = answer(config.params);
    const commits = Array.from({ length: count }, (_, i) => {
      const age = count - 1 - i;
      return { sha: `age${age}`, timestamp: new Date(Date.UTC(2026, 0, 9, -age)).toISOString(), title: `Change ${age}` };
    });
    return {
      status: 200,
      data: {
        repository, hardware: "bench-01", older_commits: false, commits,
        series: series.map((one) => ({
          history_fingerprint: JSON.stringify([one.name, one.tags]), tags: {}, context: {}, unit: "s", less_is_better: true, steps: [],
          points: commits.map((commit, i) => ({ commit: i, value: 100 - i, result_id: `${one.name}@${commit.sha}` })), ...one,
        })),
      },
    };
  });
}
const step = (commit: number) =>
  [{ commit, previous_commit: commit - 1, candidates: 1, before: 2, after: 1, change_percent: -50, status: "improved" as const }];

const saved = (view: Partial<DashboardView> = {}): DashboardRoute =>
  ({ name: "dashboard", dashboard: "db", group: null, view: { ...DEFAULT_DASHBOARD_VIEW, ...view } });
const current = () => matchRoute(window.location.pathname, window.location.search) as DashboardRoute;
const text = (element: Element | null) => element!.textContent!.replace(/\s+/g, " ");

describe("DashboardPage", () => {
  it("shows each section of the definition on its first machine", async () => {
    render(DashboardPage, { props: { route: saved() } });
    const queries = await screen.findByRole("region", { name: "Queries" });
    expect(screen.getByRole("heading", { level: 1, name: "Database" })).toBeInTheDocument();
    const q1 = await within(queries).findByRole("article", { name: "q1" });
    expect(text(q1)).toContain("1 s −50%");
    expect(within(q1).getByRole("link", { name: "q1" })).toHaveAttribute("href", expect.stringContaining("/series/bench-01-q1"));
    expect(text(queries.querySelector(".total"))).toContain("3 s −25%");
    const single = screen.getByRole("region", { name: "First query" });
    expect(await within(single).findAllByRole("article")).toHaveLength(1);
    const asked = GET.mock.calls.filter(([path]) => path === "/api/trends").map(([, config]) => config.params);
    expect(asked).toEqual([
      { repository, hardware: "bench-01", name: ["suite-q*", "suite-total"], commits: 100 },
      { repository, hardware: "bench-01", name: ["suite-q1"], commits: 100 },
    ]);
  });

  it("marks the releases in each chart, and one switch takes them away", async () => {
    releases = [
      { version: "v1.1", commit_sha: "f".repeat(40), committed_at: "2026-01-01T06:30:00Z" },
      { version: "v1.0", commit_sha: "3".repeat(40), committed_at: "2026-01-01T03:00:00Z" },
    ];
    const page = render(DashboardPage, { props: { route: saved() } });
    const chart = async () => within(await within(await screen.findByRole("region", { name: "Queries" })).findByRole("article", { name: "q1" })).getByRole("img");
    const marks = async () => [...(await chart()).querySelectorAll(".release title")].map((title) => title.textContent);
    await screen.findByRole("button", { name: "Releases" });
    expect(await marks()).toEqual([
      "v1.0 · 33333333",
      "v1.1 · ffffffff, not measured by the benchmarks shown. This is the next commit that they measured.",
    ]);
    expect(await chart()).toHaveAccessibleName(/, releases v1\.0, v1\.1$/);

    await fireEvent.click(screen.getByRole("button", { name: "Releases" }));
    expect(window.location.search).toBe("?releases=off");
    await page.rerender({ route: current() });
    expect(await marks()).toEqual([]);
    expect(screen.getByRole("button", { name: "Releases", pressed: false })).toBeInTheDocument();
  });

  it("names a release at a commit where the benchmark has no result", async () => {
    releases = [{ version: "v1.0", commit_sha: "age6", committed_at: new Date(Date.UTC(2026, 0, 9, -6)).toISOString() }];
    serve([{ title: "Queries", benchmarks: ["suite-*"] }], () => ({
      count: 10,
      series: [
        { name: "suite-q1", steps: step(6), points: [0, 1, 2, 4, 5, 6, 7, 8, 9].map((i) => ({ commit: i, value: 2, result_id: `q1-${i}` })) },
        { name: "suite-q2" },
      ],
    }));
    render(DashboardPage, { props: { route: saved() } });
    await screen.findByRole("button", { name: "Releases" });
    await fireEvent.click(screen.getByRole("button", { name: "Show" }));
    const slider = screen.getByRole("slider", { name: "Commit" });
    expect(slider).toHaveAttribute("aria-valuetext", "Change 3, age3");
    for (let i = 0; i < 3; i++) await fireEvent.keyDown(slider, { key: "ArrowLeft" });
    expect(slider).toHaveAttribute("aria-valuetext", "Change 6, age6, v1.0 · age6");
    const bar = screen.getByRole("region", { name: "Commit" });
    expect(within(bar).getByText("q1: no result")).toBeInTheDocument();
    expect(within(bar).getByText("v1.0 · age6")).toBeInTheDocument();
  });

  it("shows the charts when the releases cannot be read", async () => {
    releases = null;
    render(DashboardPage, { props: { route: saved() } });
    expect(await within(await screen.findByRole("region", { name: "Queries" })).findByRole("article", { name: "q1" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Releases" })).toBeNull();
  });

  it("gives two machines a chart each, with their own values", async () => {
    render(DashboardPage, { props: { route: saved({ machines: ["bench-01", "bench-02"] }) } });
    const q1 = await within(await screen.findByRole("region", { name: "Queries" })).findByRole("article", { name: "q1" });
    expect(text(q1)).toContain("bench-01 1 s −50%");
    expect(text(q1)).toContain("bench-02 10 s −50%");
    expect(within(q1).getAllByRole("img")).toHaveLength(2);
  });

  it("shows a machine's label in place of its name", async () => {
    define({ machine_labels: { "bench-01": "16-core server" } });
    const page = render(DashboardPage, { props: { route: saved({ machines: ["bench-01", "bench-02"] }) } });
    const queries = await screen.findByRole("region", { name: "Queries" });
    await fireEvent.click(within(await within(queries).findByRole("region", { name: "Changes on 16-core server" })).getByRole("button", { name: "Show" }));
    expect(text(within(queries).getByRole("article", { name: "q1" }))).toContain("16-core server 1 s");
    expect(text(screen.getByRole("region", { name: "Commit" }))).toContain("total on 16-core server 3 s");
    expect(text(page.container)).toContain("bench-02");
    expect(page.container.innerHTML.replaceAll(/href="[^"]*"/g, "")).not.toContain("bench-01");
  });

  it("tells a labeled machine from an unlisted one whose name is that label", async () => {
    define({ machines: ["bench-01"], machine_labels: { "bench-01": "bench-02" } });
    render(DashboardPage, { props: { route: saved({ machines: ["bench-01", "bench-02"] }) } });
    const q1 = await within(await screen.findByRole("region", { name: "Queries" })).findByRole("article", { name: "q1" });
    expect(text(q1)).toContain("bench-02 1 s");
    expect(text(q1)).toContain("bench-02 (unlisted) 10 s");
    expect(screen.getByRole("combobox", { name: "Second machine: bench-02 (unlisted)" })).toBeInTheDocument();
  });

  it("fits the y axis to the values", async () => {
    render(DashboardPage, { props: { route: saved() } });
    const q1 = await within(await screen.findByRole("region", { name: "Queries" })).findByRole("article", { name: "q1" });
    const heights = [...q1.querySelector(".line")!.getAttribute("d")!.matchAll(/[ML][\d.]+ ([\d.]+)/g)].map((match) => Number(match[1]));
    const chart = Number(q1.querySelector("svg")!.getAttribute("height"));
    // From 2 s to 1 s, the line runs from the top of the plot to its bottom.
    expect(Math.min(...heights)).toBeLessThan(chart * 0.1);
    expect(Math.max(...heights)).toBeGreaterThan(chart * 0.8);
  });

  it("names the commit that must be the cause, and the size of each change", async () => {
    render(DashboardPage, { props: { route: saved() } });
    const queries = await screen.findByRole("region", { name: "Queries" });
    const changes = await within(queries).findByRole("region", { name: "Changes on bench-01" });
    expect(within(changes).getAllByRole("listitem")).toHaveLength(1);
    expect(within(changes).getByRole("link", { name: "#105" })).toHaveAttribute("href", `${repository}/pull/105`);
    expect(within(changes).getByText("total −25%")).toBeInTheDocument();
    expect(within(changes).getByText("q1 −50%")).toBeInTheDocument();
    expect(text(changes)).toContain("#105 Change 5");
    expect(within(changes).queryByText(/commit/)).toBeNull();
  });

  it("names no single commit as the cause when others were not measured", async () => {
    const found = (candidates: number | null, previous: number) => ({ steps: step(6).map((one) => ({ ...one, previous_commit: previous, candidates })) });
    serve([{ title: "Queries", benchmarks: ["suite-*"] }], () => ({
      count: 12, series: [{ name: "suite-q1", ...found(7, 5) }, { name: "suite-q2", ...found(null, 4) }],
    }));
    render(DashboardPage, { props: { route: saved() } });
    const [first, second] = within(await screen.findByRole("region", { name: "Changes on bench-01" })).getAllByRole("listitem");
    expect(text(first!)).toContain("Between age6 and age5");
    expect(text(first!)).not.toContain("Change 5");
    const compare = (from: string) => `${repository}/compare/${encodeURIComponent(`${from}...age5`)}`;
    expect(within(first!).getByRole("link", { name: "7 commits" })).toHaveAttribute("href", compare("age6"));
    expect(text(second!)).toContain("Between age7 and age5");
    expect(within(second!).getByRole("link", { name: "Commits in this range" })).toHaveAttribute("href", compare("age7"));
  });

  it("holds a commit, walks on with the keyboard, and measures from there", async () => {
    render(DashboardPage, { props: { route: saved() } });
    const queries = await screen.findByRole("region", { name: "Queries" });
    await fireEvent.click(await within(queries).findByRole("button", { name: "Show" }));
    const slider = screen.getByRole("slider", { name: "Commit" });
    expect(slider).toHaveAttribute("aria-valuenow", "6");
    await fireEvent.keyDown(slider, { key: "Home" });
    await fireEvent.keyDown(slider, { key: "ArrowRight" });
    expect(slider).toHaveAttribute("aria-valuenow", "2");
    const bar = screen.getByRole("region", { name: "Commit" });
    expect(within(bar).getByText("4 s")).toBeInTheDocument();
    expect(text(within(queries).getByRole("article", { name: "q1" }))).toContain("2 s");
    expect(within(bar).getByRole("link", { name: "Result" })).toHaveAttribute("href", expect.stringContaining("/results/bench-01-total-1"));
    expect(within(bar).getByRole("link", { name: "Compare with the result before" }))
      .toHaveAttribute("href", expect.stringContaining("baseline=bench-01-total-0&contender=bench-01-total-1"));
    await fireEvent.click(within(bar).getByRole("button", { name: "Measure change from here" }));
    expect(current()).toMatchObject({ dashboard: "db", view: { base: "1".repeat(40) } });
  });

  it("shows the change only beside the newest value", async () => {
    render(DashboardPage, { props: { route: saved() } });
    const queries = await screen.findByRole("region", { name: "Queries" });
    await fireEvent.click(await within(queries).findByRole("button", { name: "Show" }));
    const q1 = within(queries).getByRole("article", { name: "q1" });
    expect(text(q1)).not.toContain("−50%");
    await fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(text(q1)).toContain("1 s −50%");
  });

  it("keeps the loaded results and the held commit when only the view changes", async () => {
    const page = render(DashboardPage, { props: { route: saved() } });
    const queries = await screen.findByRole("region", { name: "Queries" });
    await fireEvent.click(await within(queries).findByRole("button", { name: "Show" }));
    const requests = GET.mock.calls.length;
    await page.rerender({ route: saved({ sort: "change", range: "same", base: "2".repeat(40) }) });
    expect(screen.getByRole("slider", { name: "Commit" })).toHaveAttribute("aria-valuenow", "6");
    expect(GET.mock.calls).toHaveLength(requests);
    await page.rerender({ route: saved({ machines: ["bench-02"] }) });
    await within(queries).findByRole("region", { name: "Changes on bench-02" });
    expect(GET.mock.calls.length).toBeGreaterThan(requests);
  });

  it("walks through the commits of a longer range from the held commit", async () => {
    serve([{ title: "Queries", benchmarks: ["suite-*"] }], ({ commits }) => ({ count: commits, series: [{ name: "suite-q1", steps: step(commits - 5) }] }));
    const page = render(DashboardPage, { props: { route: saved({ commits: 50 }) } });
    await fireEvent.click(await screen.findByRole("button", { name: "Show" }));
    const slider = screen.getByRole("slider", { name: "Commit" });
    expect(slider).toHaveAttribute("aria-valuenow", "46");
    await page.rerender({ route: saved({ commits: 100 }) });
    await vi.waitFor(() => expect(slider).toHaveAttribute("aria-valuemax", "100"));
    expect(slider).toHaveAttribute("aria-valuenow", "96");
    await fireEvent.keyDown(slider, { key: "Home" });
    expect(slider).toHaveAttribute("aria-valuetext", "Change 99, age99");
    // The shorter range no longer has this commit, so the page goes back to the newest values.
    await page.rerender({ route: saved({ commits: 50 }) });
    await vi.waitFor(() => expect(screen.queryByRole("slider")).toBeNull());
    expect(text(screen.getByRole("article", { name: "q1" }))).toContain("%");
  });

  it("keeps the held commit's results when benchmarks without recent results appear", async () => {
    serve([{ title: "Queries", benchmarks: ["suite-*"] }], () => ({
      count: 40,
      series: [
        { name: "suite-q1", steps: step(30), points: Array.from({ length: 30 }, (_, i) => ({ commit: i + 10, value: i, result_id: `q1-at-${i + 10}` })) },
        { name: "suite-old", points: Array.from({ length: 15 }, (_, i) => ({ commit: i, value: i, result_id: `old-at-${i}` })) },
      ],
    }));
    render(DashboardPage, { props: { route: saved() } });
    await fireEvent.click(await screen.findByRole("button", { name: "Show" }));
    const result = () => within(screen.getByRole("region", { name: "Commit" })).getByRole("link", { name: "Result" });
    expect(result()).toHaveAttribute("href", expect.stringContaining("q1-at-30"));
    await fireEvent.click(screen.getByRole("button", { name: "Show 1 benchmark without recent results" }));
    expect(screen.getByRole("article", { name: "old" })).toBeInTheDocument();
    expect(result()).toHaveAttribute("href", expect.stringContaining("q1-at-30"));
  });

  it("shows no value in a section without the held commit", async () => {
    serve([{ title: "Long", benchmarks: ["long-*"] }, { title: "Short", benchmarks: ["short-*"] }], ({ name }) =>
      name[0] === "long-*" ? { count: 30, series: [{ name: "long-q1", steps: step(5) }] } : { count: 10, series: [{ name: "short-q2" }] });
    render(DashboardPage, { props: { route: saved() } });
    const other = await screen.findByRole("article", { name: "q2" });
    expect(text(other)).toMatch(/s −\d/);
    await fireEvent.click(await screen.findByRole("button", { name: "Show" }));
    expect(text(other.querySelector(".reading")).trim()).toBe("—");
    await fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(text(other)).toMatch(/s −\d/);
  });

  it("names the tags that set a total apart from others with its name", async () => {
    serve([{ title: "Queries", benchmarks: ["suite-q*"], total: "suite-total" }], () => ({
      count: 10, series: [{ name: "suite-total", tags: { rows: 10 } }, { name: "suite-total", tags: { rows: 1000 } }],
    }));
    render(DashboardPage, { props: { route: saved() } });
    const other = await screen.findByRole("article", { name: "suite-total rows=10" });
    const total = other.closest("section")!.querySelector<HTMLElement>(".total")!;
    expect(within(total).getByRole("heading")).toHaveTextContent("suite-total rows=1000");
  });

  it("says when the baseline is not among the commits", async () => {
    render(DashboardPage, { props: { route: saved({ base: "f".repeat(40) }) } });
    const queries = await screen.findByRole("region", { name: "Queries" });
    expect(await within(queries).findByText("Baseline is not in this range")).toBeInTheDocument();
    expect(text(within(queries).getByRole("article", { name: "q1" }))).not.toContain("%");
  });

  it("keeps the view in the address", async () => {
    render(DashboardPage, { props: { route: saved({ machines: ["bench-02"] }) } });
    await fireEvent.click(await screen.findByRole("button", { name: "Largest change" }));
    expect(current()).toMatchObject({ dashboard: "db", view: { machines: ["bench-02"], sort: "change" } });
  });

  it("opens a group that the address names on the first machine with results", async () => {
    const group = { repository, benchmarks: ["suite-*"] };
    render(DashboardPage, { props: { route: { ...saved(), dashboard: null, group } } });
    expect(await screen.findByRole("article", { name: "q1" })).toHaveTextContent("1 s");
    expect(screen.getByRole("region", { name: "Changes on bench-01" })).toBeInTheDocument();
  });

  it("shows the other sections when one fails while it looks for a machine", async () => {
    const answer = GET.getMockImplementation()!;
    GET.mockImplementation(async (path: string, config: { params: { name: string[] } }) => {
      if (path === "/api/dashboards/db") return { status: 200, data: { ...definition, machines: [] } };
      if (path === "/api/trends" && config.params.name.includes("suite-total")) return { status: 422, data: { detail: "too many series match" } };
      return answer(path, config);
    });
    render(DashboardPage, { props: { route: saved({ machines: [] }) } });
    expect(await screen.findByRole("alert")).toHaveTextContent("too many series match");
    expect(screen.getByRole("region", { name: "First query" })).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /^Machine/ })).toBeInTheDocument();
  });

  it("lets the keyboard choose a commit in a suite without changes", async () => {
    serve([{ title: "Queries", benchmarks: ["suite-*"] }], () => ({ count: 10, series: [{ name: "suite-q1" }] }));
    render(DashboardPage, { props: { route: saved() } });
    await fireEvent.click(await screen.findByRole("button", { name: "Choose a commit of q1" }));
    const slider = await screen.findByRole("slider", { name: "Commit" });
    await vi.waitFor(() => expect(slider).toHaveFocus());
    await fireEvent.keyDown(slider, { key: "ArrowLeft" });
    expect(screen.getByRole("link", { name: "Result" })).toHaveAttribute("href", expect.stringContaining("suite-q1@age1"));
  });

  it("says which charts keep their own range beside others in the same one", async () => {
    serve([{ title: "Queries", benchmarks: ["suite-*"] }], () => ({
      count: 10, series: [{ name: "suite-q1" }, { name: "suite-saved", points: [{ commit: 0, value: -1, result_id: "a" }, { commit: 9, value: 2, result_id: "b" }] }],
    }));
    const page = render(DashboardPage, { props: { route: saved({ range: "same" }) } });
    const own = await screen.findByRole("article", { name: "saved" });
    expect(within(own).getByText("Own range")).toBeInTheDocument();
    expect(screen.getAllByText("Own range")).toHaveLength(1);
    await page.rerender({ route: saved() });
    expect(screen.queryByText("Own range")).toBeNull();
  });

  it("opens on a machine that has results only in a later section", async () => {
    withResults = ["bench-02"];
    GET.mockResolvedValueOnce({
      status: 200, data: { ...definition, machines: [], sections: [{ title: "None", benchmarks: ["other"] }, definition.sections[0]] },
    });
    render(DashboardPage, { props: { route: saved() } });
    expect(await screen.findByRole("region", { name: "Changes on bench-02" })).toBeInTheDocument();
  });

  it("says that a dashboard does not exist", async () => {
    render(DashboardPage, { props: { route: { ...saved(), dashboard: "none" } } });
    expect(await screen.findByRole("alert")).toHaveTextContent("There is no dashboard named none.");
  });

  it("shows the server's reason for one section and tries again", async () => {
    GET.mockResolvedValueOnce({ status: 200, data: definition });
    GET.mockResolvedValueOnce({ status: 422, data: { detail: "too many series match" } });
    render(DashboardPage, { props: { route: saved() } });
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("too many series match");
    await fireEvent.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await within(screen.getByRole("region", { name: "Queries" })).findByRole("article", { name: "q1" })).toBeInTheDocument();
  });
});

describe("DashboardList", () => {
  const page = (names: string[], next: string | null) => ({
    status: 200,
    data: {
      benchmarks: names.map((name) => ({
        name: `suite-${name}`, repository, machine_names: ["bench-01"], status: "stable", latest_commit_timestamp: "2026-01-01T00:00:00Z",
      })),
      next_page_cursor: next,
    },
  });

  it("lists the project's dashboards, and groups of benchmarks over all pages", async () => {
    const other = { ...definition, name: "other", title: "Other", repository: "https://github.com/org/other" };
    GET.mockImplementation(async (path: string, config?: { params: { cursor?: string } }) => {
      if (path === "/api/dashboards") return { status: 200, data: { dashboards: [definition, other] } };
      return config!.params.cursor === "more" ? page(["q4", "q5"], null) : page(["q1", "q2", "q3"], "more");
    });
    render(DashboardList, { props: { repository } });
    expect(await screen.findByRole("link", { name: /Database/ })).toHaveAttribute("href", "/dashboards/db");
    expect(screen.queryByRole("link", { name: /Other/ })).toBeNull();
    await fireEvent.click(await screen.findByRole("link", { name: "suite-*" }));
    expect(current()).toMatchObject({ dashboard: null, group: { repository, benchmarks: ["suite-*"] } });
  });
});
