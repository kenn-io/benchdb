import type { AxiosInstance } from "axios";
import { fireEvent, render, screen, within } from "@testing-library/svelte";
import { beforeEach, expect, it, vi } from "vitest";

import { getBenchDB, type Dashboard, type Table, type TableCell } from "../api/benchdb";
import { matchRoute, type DashboardRoute } from "../router";
import DashboardPage from "./DashboardPage.svelte";

const GET = vi.fn();
const client = getBenchDB({
  get: async (path: string, config: unknown) => (path === "/api/releases" ? { status: 200, data: { repository: "", releases: [] } } : GET(path, config)),
} as unknown as AxiosInstance);
vi.mock("../api/client", () => ({ createBenchDBClient: () => client }));

const repository = "https://github.com/org/repo";
const commits = ["a", "b"].map((letter, i) => ({ sha: letter.repeat(40), timestamp: `2026-01-0${i + 1}T00:00:00Z`, title: `Release 1.${i}` }));

function cell(column: number, value: number, more: Partial<TableCell> = {}): TableCell {
  return {
    column, value, unit: "s", less_is_better: true, result_id: `result-${value}`, commit: column, previous: null,
    change_percent: null, status: "none", best: false, from_best_percent: null, ...more,
  };
}
const versions = [{ label: "1.0", commit: 0 }, { label: "1.1", commit: 1 }];

const byVersion: Table = {
  repository, rows: "machine", columns: "run_tags.version", older_commits: false, commits,
  parts: [{
    benchmark: "suite-total", columns: versions,
    rows: [
      { label: "bench-01", commit: null, cells: [
        cell(0, 10, { from_best_percent: 25 }), cell(1, 8, { previous: 0, change_percent: -20, status: "improved", best: true, from_best_percent: 0 }),
      ] },
      { label: "bench-02", commit: null, cells: [cell(1, 5)] },
      { label: "bench-03", commit: null, cells: [
        cell(0, 4, { best: true, from_best_percent: 0 }), cell(1, 6, { previous: 0, change_percent: 50, status: "regressed", from_best_percent: 50 }),
      ] },
      { label: "bench-04", commit: null, cells: [cell(0, 7), cell(1, 3, { previous: 0, status: "setup_changed" })] },
    ],
  }],
};

let definition: Partial<Dashboard>;
let answer: { status: number; data: unknown };
beforeEach(() => {
  definition = {
    name: "db", title: "Database", repository, machines: ["bench-01", "bench-02", "bench-03", "bench-04"], machine_labels: { "bench-01": "16-core server" },
    sections: [{ title: "Releases", benchmarks: ["suite-total"], table: { rows: "machine", columns: "run_tags.version" } }],
  };
  answer = { status: 200, data: byVersion };
  GET.mockReset();
  GET.mockImplementation(async (path: string) => (path === "/api/table" ? answer : { status: 200, data: definition }));
  window.history.replaceState(null, "", "/dashboards/db");
});
const show = () => render(DashboardPage, { route: matchRoute("/dashboards/db", "") as DashboardRoute });
const rowNames = () => screen.getAllByRole("rowheader").map((header) => header.textContent);

it("compares every machine across the versions", async () => {
  show();
  const first = await screen.findByRole("row", { name: /16-core server/ });
  expect(GET).toHaveBeenCalledWith("/api/table", expect.objectContaining({
    params: { repository, name: ["suite-total"], rows: "machine", columns: "run_tags.version", hardware: definition.machines },
  }));
  expect(within(first).getByRole("link", { name: "8 s" })).toHaveAttribute("href", "/results/result-8");
  expect(first).toHaveTextContent(/10 s.*8 s.*best.*−20%.*improved/);

  expect(screen.getByRole("columnheader", { name: "Version" })).toHaveAttribute("colspan", "2");
  expect(screen.queryByText(/No results here/)).toBeNull();

  const second = screen.getByRole("row", { name: /bench-02/ });
  expect(within(second).getByText("no result")).toBeInTheDocument();
  expect(screen.getByRole("row", { name: /bench-03/ })).toHaveTextContent(/\+50%.*regressed.*50% behind best/);
  expect(screen.getByRole("row", { name: /bench-04/ })).toHaveTextContent("new setup");
  expect(within(first).getByRole("link", { name: "8 s" }).title).toMatch(/^Release 1\.1, .*, −20% from 1\.0$/);

  // The table has every machine, so there is nothing to select.
  expect(screen.queryByRole("button", { name: /Machine/ })).not.toBeNull();
  expect(screen.queryByRole("combobox", { name: "Machine" })).toBeNull();
  expect(screen.queryByRole("group", { name: "Y axis" })).toBeNull();
});

it("shows a change from 0 without a percentage", async () => {
  answer.data = { ...byVersion, parts: [{ benchmark: "suite-total", columns: versions, rows: [{ label: "bench-01", commit: null, cells: [
    cell(0, 0, { unit: "B", best: true }), cell(1, 64, { unit: "B", previous: 0, status: "regressed" }),
  ] }, { label: "bench-02", commit: null, cells: [
    cell(0, 0, { unit: "B", best: true }), cell(1, 0, { unit: "B", previous: 0, status: "unchanged", best: true }),
  ] }] }] };
  show();
  const first = await screen.findByRole("row", { name: /16-core server/ });
  expect(first).toHaveTextContent(/0 B.*best.*64 B.*▲.*from 0 regressed$/);
  expect(first).not.toHaveTextContent("%");
  expect(screen.getByRole("row", { name: /bench-02/ })).toHaveTextContent(/0 B best 0 B best from 0$/);
});

it("says that the best is the one with this setup when a row has several", async () => {
  const [third, version] = [{ sha: "c".repeat(40), timestamp: "2026-01-03T00:00:00Z", title: "Release 1.2" }, { label: "1.2", commit: 2 }];
  answer.data = { ...byVersion, commits: [...commits, third], parts: [{ benchmark: "suite-total", columns: [...versions, version], rows: [
    { label: "bench-01", commit: null, cells: [
      cell(0, 1), cell(1, 3, { previous: 0, status: "setup_changed", best: true, from_best_percent: 0 }),
      cell(2, 4, { previous: 1, change_percent: 33, status: "regressed", from_best_percent: 33 }),
    ] },
    { label: "bench-02", commit: null, cells: [cell(1, 5, { best: true, from_best_percent: 0 }), cell(2, 6, { previous: 1, change_percent: 20, status: "regressed", from_best_percent: 20 })] },
  ] }] };
  show();
  const changed = await screen.findByRole("row", { name: /16-core server/ });
  expect(changed).toHaveTextContent(/1 s.*3 s best with this setup new setup.*33% behind best with this setup$/);
  expect(within(changed).getByRole("link", { name: "4 s" }).title).toMatch(/\+33% from the best with this setup$/);
  const same = screen.getByRole("row", { name: /bench-02/ });
  expect(same).toHaveTextContent(/5 s best .*20% behind best$/);
  expect(within(same).getByRole("link", { name: "6 s" }).title).toMatch(/\+20% from the best in this row$/);
});

it("sorts by a version when its heading is clicked", async () => {
  show();
  await screen.findByRole("table");
  expect(rowNames()).toEqual(["16-core server", "bench-02", "bench-03", "bench-04"]);
  await fireEvent.click(screen.getByRole("button", { name: "1.0" }));
  expect(rowNames()).toEqual(["bench-03", "bench-04", "16-core server", "bench-02"]);
  expect(screen.getByRole("columnheader", { name: /1\.0/ })).toHaveAttribute("aria-sort", "ascending");
  await fireEvent.click(screen.getByRole("button", { name: /1\.0/ }));
  expect(rowNames()).toEqual(["16-core server", "bench-04", "bench-03", "bench-02"]);
});

it("says how many times the best each machine takes, and names each table", async () => {
  definition.sections = [{ title: "Queries", benchmarks: ["suite-*"], table: { rows: "tags.format", columns: "machine", commits: 20 } }];
  definition.machines = ["bench-01", "bench-02"];
  answer.data = {
    repository, rows: "tags.format", columns: "machine", older_commits: true, commits,
    parts: ["suite-read", "suite-write"].map((benchmark) => ({
      benchmark, columns: [{ label: "bench-01", commit: null }, { label: "bench-02", commit: null }],
      rows: [{ label: "parquet", commit: null, cells: [cell(0, 9, { from_best_percent: 200 }), cell(1, 3, { best: true, from_best_percent: 0 })] },
        { label: "csv", commit: null, cells: [cell(0, 1.04, { from_best_percent: 4 }), cell(1, 1, { best: true, from_best_percent: 0 })] },
        { label: "orc", commit: null, cells: [cell(0, 2, { status: "setup_changed" }), cell(1, 5)] }],
    })),
  } satisfies Table;
  show();
  expect(await screen.findByRole("heading", { name: "read" })).toBeInTheDocument();
  expect(screen.getByRole("heading", { name: "write" })).toBeInTheDocument();
  expect(screen.getAllByText("3× best")).toHaveLength(2);
  expect(screen.getAllByText("1.04× best")).toHaveLength(2);
  expect(screen.getAllByText("other setup")).toHaveLength(2);
  expect(GET).toHaveBeenCalledWith("/api/table", expect.objectContaining({ params: expect.objectContaining({ commits: 20 }) }));
  expect(screen.getByText("Results from before the newest 2 commits are left out")).toBeInTheDocument();
});

it("names the benchmark of a single table, and says that older versions are left out", async () => {
  answer.data = { ...byVersion, older_commits: true, parts: [{ ...byVersion.parts[0]!, columns: [{ label: "", commit: 0 }, { label: "1.1", commit: 1 }] }] };
  show();
  expect(await screen.findByRole("heading", { name: "suite-total" })).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Empty value" })).toBeInTheDocument();
  expect(screen.getByText("Older versions, and rows without a newer result, are left out")).toBeInTheDocument();
});

it("names the machines of the dashboard that a table has no results from", async () => {
  definition.machines!.push("bench-05", "bench-06");
  definition.machine_labels!["bench-06"] = "GPU server";
  show();
  expect(await screen.findByText("No results here from bench-05, GPU server")).toBeInTheDocument();
});

it("marks the numbers of one machine as old while another one loads", async () => {
  definition.sections = [{ title: "Releases", benchmarks: ["suite-*"], table: { rows: "benchmark", columns: "run_tags.version" } }];
  const of = (machine: string): Table => ({ ...byVersion, rows: "benchmark", parts: byVersion.parts.map(({ columns, rows }) => ({ machine, columns, rows })) });
  answer.data = of("bench-02");
  const { rerender } = render(DashboardPage, { route: matchRoute("/dashboards/db", "?hardware=bench-02") as DashboardRoute });
  expect(await screen.findByRole("heading", { name: "bench-02" })).toBeInTheDocument();
  let finish = (_: unknown) => {};
  GET.mockImplementation(() => new Promise((resolve) => { finish = resolve; }));
  await rerender({ route: matchRoute("/dashboards/db", "?hardware=bench-03") as DashboardRoute });
  expect(screen.getByRole("heading", { name: "bench-02" }).closest(".stale")).not.toBeNull();
  expect(screen.queryByText(/No results here/)).toBeNull();
  finish({ status: 200, data: of("bench-03") });
  expect((await screen.findByRole("heading", { name: "bench-03" })).closest(".stale")).toBeNull();
  expect(screen.queryByRole("heading", { name: "bench-02" })).toBeNull();
});

it("shows why a table failed, and tries again", async () => {
  answer = { status: 422, data: { detail: "the table is too large" } };
  show();
  expect(await screen.findByRole("alert")).toHaveTextContent("the table is too large");
  answer = { status: 200, data: { ...byVersion, commits: [], parts: [] } };
  await fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  expect(await screen.findByText("No results")).toBeInTheDocument();
});

it("asks for every machine when the dashboard lists none", async () => {
  delete definition.machines;
  delete definition.machine_labels;
  const everyMachine = Array.from({ length: 30 }, (_, i) => `bench-${i}`);
  GET.mockImplementation(async (path: string) =>
    path === "/api/table" ? answer : { status: 200, data: path === "/api/machines" ? { machines: everyMachine } : definition });
  show();
  await screen.findByRole("table");
  expect(GET).toHaveBeenCalledWith("/api/table", expect.objectContaining({ params: expect.objectContaining({ hardware: [] }) }));
});

it("shows a comparison of machines beside a section that has no machine yet", async () => {
  delete definition.machines;
  definition.sections!.push({ title: "History", benchmarks: ["suite-total"] });
  answer.data = { ...byVersion, parts: [{ ...byVersion.parts[0]!, rows: [{ ...byVersion.parts[0]!.rows[0]!, label: "" }] }] };
  GET.mockImplementation(async (path: string) =>
    path === "/api/table" ? answer : { status: 200, data: path === "/api/machines" ? { machines: [] } : definition });
  show();
  expect(await screen.findByRole("table")).toBeInTheDocument();
  expect(within(screen.getByRole("region", { name: "History" })).getByText("No results")).toBeInTheDocument();
  expect(rowNames()).toEqual(["Unnamed machine"]);
  expect(screen.getByText("Charts: newest 500 commits")).toBeInTheDocument();
});

it("opens a table of one machine with one that has results for it", async () => {
  delete definition.machines;
  delete definition.machine_labels;
  definition.sections = [{ title: "Releases", benchmarks: ["suite-*"], table: { rows: "benchmark", columns: "run_tags.version" } }];
  GET.mockImplementation(async (path: string, config: { params: { hardware: string[] } }) => {
    if (path === "/api/machines") return { status: 200, data: { machines: ["nightly-only", "release-runner"] } };
    if (path !== "/api/table") return { status: 200, data: definition };
    const released = config.params.hardware.includes("release-runner");
    return { status: 200, data: { ...byVersion, rows: "benchmark", parts: released ? [{ ...byVersion.parts[0]!, benchmark: undefined, machine: "release-runner" }] : [] } };
  });
  show();
  expect(await screen.findByRole("table")).toBeInTheDocument();
  expect(screen.getByRole("heading", { name: "release-runner" })).toBeInTheDocument();
});

it("shows a table for each benchmark, even if two have the same label", async () => {
  answer = { status: 200, data: { ...byVersion, parts: [byVersion.parts[0]!, { ...byVersion.parts[0]! }] } };
  show();
  expect(await screen.findAllByRole("table")).toHaveLength(2);
});
