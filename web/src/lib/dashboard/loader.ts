import type { BenchmarkListItem, Dashboard, DashboardSection, Release, Table, Trends } from "../api/benchdb";
import type { createBenchDBClient } from "../api/client";
import { findGroups, type BenchmarkGroup } from "./transform";

export type Client = ReturnType<typeof createBenchDBClient>;

/** Two machines fit side by side. */
export const MAX_MACHINES = 2;
export const DEFAULT_COMMITS = 500;

const PAGE_SIZE = 1000;

/** The server reads a repeated parameter as a list. */
const REPEATED = { paramsSerializer: { indexes: null } };

function checked<T>(res: { status: number; data?: T }, fallback: string): T {
  if (res.status < 400 && res.data) return res.data;
  throw new Error((res.data as { detail?: string } | undefined)?.detail ?? fallback);
}

export async function loadDashboards(client: Client): Promise<Dashboard[]> {
  return checked(await client.listDashboards(), "failed to list dashboards").dashboards;
}

export async function loadDashboard(client: Client, name: string): Promise<Dashboard> {
  const res = await client.getDashboard(name);
  if (res.status === 404) throw new Error(`There is no dashboard named ${name}.`);
  return checked(res, "failed to load the dashboard");
}

/** loadSection returns the trends of a section's benchmarks on each machine, in order. */
export async function loadSection(
  client: Client, repository: string, section: DashboardSection, machines: readonly string[], commits: number,
): Promise<Trends[]> {
  const name = [...section.benchmarks, ...(section.total ? [section.total] : [])];
  return Promise.all(
    machines.map(async (hardware) =>
      checked(await client.getTrends({ repository, hardware, name, commits }, REPEATED), "failed to load results")),
  );
}

/** loadTable returns the table of a section. Without hardware, it has every machine with results. */
export async function loadTable(client: Client, repository: string, section: DashboardSection, hardware: string[]): Promise<Table> {
  const { rows, columns, commits } = section.table!;
  const query = { repository, name: section.benchmarks, rows, columns, hardware, ...(commits !== undefined && { commits }) };
  return checked(await client.getTable(query, REPEATED), "failed to load results");
}

export async function loadMachines(client: Client, repository: string): Promise<string[]> {
  return checked(await client.listMachines({ repository }), "failed to list machines").machines ?? [];
}

export async function loadReleases(client: Client, repository: string): Promise<Release[]> {
  return checked(await client.listReleases({ repository }), "failed to list releases").releases;
}

/** loadGroups finds groups of benchmarks with similar names in a project, or in all. */
export async function loadGroups(client: Client, repository: string): Promise<BenchmarkGroup[]> {
  const benchmarks: BenchmarkListItem[] = [];
  let cursor: string | null = null;
  do {
    const res: Awaited<ReturnType<Client["listBenchmarks"]>> = await client.listBenchmarks({
      page_size: PAGE_SIZE,
      ...(repository !== "" && { repository }),
      ...(cursor !== null && { cursor }),
    });
    const page = checked(res, "failed to list benchmarks");
    benchmarks.push(...(page.benchmarks ?? []));
    cursor = page.next_page_cursor;
  } while (cursor !== null);
  return findGroups(benchmarks);
}
