import type { BenchmarkListItem, Trends } from "../api/benchdb";
import type { createBenchDBClient } from "../api/client";
import type { SuiteQuery } from "../router";
import { findSuites, type SuiteGroup } from "./transform";

type Client = ReturnType<typeof createBenchDBClient>;

/** Two machines fit side by side. */
export const MAX_MACHINES = 2;

const PAGE_SIZE = 1000;

function failure(res: { data?: unknown }, fallback: string): Error {
  return new Error((res.data as { detail?: string } | undefined)?.detail ?? fallback);
}

/** loadTrends returns the trends of each machine in the query, in its order. */
export async function loadTrends(client: Client, query: SuiteQuery, machines: readonly string[]): Promise<Trends[]> {
  return Promise.all(
    machines.map(async (hardware) => {
      const res = await client.getTrends({
        repository: query.repository, hardware, name: query.name, commits: query.commits,
      });
      if (res.status >= 400 || !res.data) throw failure(res, "failed to load trends");
      return res.data;
    }),
  );
}

export async function loadMachines(client: Client, repository: string): Promise<string[]> {
  const res = await client.listMachines({ repository });
  if (res.status >= 400 || !res.data) throw failure(res, "failed to list machines");
  return res.data.machines ?? [];
}

/** loadSuites finds the suites among all benchmarks of a project, or of all. */
export async function loadSuites(client: Client, repository: string): Promise<SuiteGroup[]> {
  const benchmarks: BenchmarkListItem[] = [];
  let cursor: string | null = null;
  do {
    const res: Awaited<ReturnType<Client["listBenchmarks"]>> = await client.listBenchmarks({
      page_size: PAGE_SIZE,
      ...(repository !== "" && { repository }),
      ...(cursor !== null && { cursor }),
    });
    if (res.status >= 400 || !res.data) throw failure(res, "failed to list benchmarks");
    benchmarks.push(...(res.data.benchmarks ?? []));
    cursor = res.data.next_page_cursor;
  } while (cursor !== null);
  return findSuites(benchmarks);
}
