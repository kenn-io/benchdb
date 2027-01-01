import type { AxiosInstance } from "axios";
import { fireEvent, render, screen, within } from "@testing-library/svelte";
import { beforeEach, expect, it, vi } from "vitest";

import { getBenchDB, type Dashboard, type Table, type TableCell } from "../api/benchdb";
import { matchRoute, type DashboardRoute } from "../router";
import DashboardPage from "./DashboardPage.svelte";

const GET = vi.fn();
const client = getBenchDB({ get: GET } as unknown as AxiosInstance);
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

  const second = screen.getByRole("row", { name: /bench-02/ });
  expect(within(second).getByText("no result")).toBeInTheDocument();
  expect(screen.getByRole("row", { name: /bench-03/ })).toHaveTextContent(/\+50%.*regressed.*50% behind best/);
  expect(screen.getByRole("row", { name: /bench-04/ })).toHaveTextContent("other setup");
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
  answer.data = {
    repository, rows: "tags.format", columns: "machine", older_commits: true, commits,
    parts: ["suite-read", "suite-write"].map((benchmark) => ({
      benchmark, columns: [{ label: "bench-01", commit: null }, { label: "bench-02", commit: null }],
      rows: [{ label: "parquet", commit: null, cells: [cell(0, 9, { from_best_percent: 200 }), cell(1, 3, { best: true, from_best_percent: 0 })] }],
    })),
  } satisfies Table;
  show();
  expect(await screen.findByRole("heading", { name: "read" })).toBeInTheDocument();
  expect(screen.getByRole("heading", { name: "write" })).toBeInTheDocument();
  expect(screen.getAllByText("3× best")).toHaveLength(2);
  expect(GET).toHaveBeenCalledWith("/api/table", expect.objectContaining({ params: expect.objectContaining({ commits: 20 }) }));
  expect(screen.queryByText(/left out/)).toBeNull();
});

it("names the benchmark of a single table, and says that older versions are left out", async () => {
  answer.data = { ...byVersion, older_commits: true };
  show();
  expect(await screen.findByRole("heading", { name: "suite-total" })).toBeInTheDocument();
  expect(screen.getByText("Older versions, and rows without a newer result, are left out")).toBeInTheDocument();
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
  expect(screen.getByText("release-runner")).toBeInTheDocument();
});

it("shows a table for each benchmark, even if two have the same label", async () => {
  answer = { status: 200, data: { ...byVersion, parts: [byVersion.parts[0]!, { ...byVersion.parts[0]! }] } };
  show();
  expect(await screen.findAllByRole("table")).toHaveLength(2);
});
