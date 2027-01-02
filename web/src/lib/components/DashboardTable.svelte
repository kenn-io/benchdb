<script lang="ts">
  import { untrack } from "svelte";

  import type { DashboardSection, Table, TableCell, TableHeader, TablePart } from "../api/benchdb";
  import { appURL } from "../base-path";
  import { percent } from "../dashboard/cursor";
  import { loadTable, type Client } from "../dashboard/loader";
  import {
    behindBest, cellAt, DEFAULT_SORT, formatTimes, isOrdered, machinesWithoutResults, nextSort, orderOf, propertyLabel, shortNames, sortRows, timesBest, type TableSort,
  } from "../dashboard/table";
  import { githubLink } from "../dashboard/transform";
  import { formatMeasurement, relativeTime } from "../format";
  import { interceptNavClick, navigate } from "../router";

  let {
    client,
    repository,
    section,
    machines,
    labelOf,
  }: {
    client: Client;
    repository: string;
    section: DashboardSection;
    machines: string[];
    /** What the page calls a machine. */
    labelOf: (machine: string) => string;
  } = $props();

  let table = $state.raw<Table | null>(null);
  /** The machines that the table was asked for. */
  let asked = $state.raw<string[]>([]);
  let errorMsg = $state<string | null>(null);
  let loading = $state(true);
  let attempt = $state(0);
  let sorts = $state.raw<Record<number, TableSort>>({});

  const wanted = $derived(JSON.stringify([repository, section, machines]));
  let token = 0;
  $effect(() => {
    void wanted;
    void attempt;
    untrack(() => void load());
  });
  async function load() {
    const mine = ++token;
    const wantedMachines = machines;
    loading = true;
    errorMsg = null;
    try {
      const loaded = await loadTable(client, repository, section, machines);
      if (mine === token) [table, asked, sorts] = [loaded, wantedMachines, {}];
    } catch (err) {
      if (mine === token) errorMsg = err instanceof Error ? err.message : String(err);
    } finally {
      if (mine === token) loading = false;
    }
  }

  const ordered = $derived(isOrdered(section.table!.columns));
  const names = $derived(shortNames((table?.parts ?? []).flatMap((part) => [
    ...(part.benchmark === undefined ? [] : [part.benchmark]),
    ...(table!.rows === "benchmark" ? part.rows : table!.columns === "benchmark" ? part.columns : []).map((header) => header.label),
  ])));

  function headerLabel(header: TableHeader, property: string): string {
    if (property === "machine") return labelOf(header.label);
    return property === "benchmark" ? names.get(header.label)! : header.label || "Empty value";
  }
  /** What all cells of a part share. */
  function partLabel(part: TablePart): string {
    const benchmark = part.benchmark === undefined ? [] : [names.get(part.benchmark)!];
    return [...benchmark, ...(part.machine === undefined ? [] : [labelOf(part.machine)])].join(" on ");
  }
  const ARROWS = { ascending: "↑", descending: "↓", other: "↕", none: "" };
  /** What a pointer or a screen reader learns about a cell beyond what it shows. */
  function about(cell: TableCell, part: TablePart, severalSetups: boolean): string {
    const commit = table!.commits[cell.commit]!;
    const from = cell.from_best_percent === null || cell.best ? "" : `, ${percent(cell.from_best_percent)} from the best ${severalSetups ? "with this setup" : "in this row"}`;
    const before = cell.previous === null || cell.change_percent === null ? "" : `, ${percent(cell.change_percent)} from ${part.columns[cell.previous]!.label}`;
    return `${commit.title || commit.sha.slice(0, 8)}, ${new Date(commit.timestamp).toLocaleDateString()}${before}${from}`;
  }
  function go(event: MouseEvent, href: string) {
    if (!interceptNavClick(event)) return;
    event.preventDefault();
    navigate(href);
  }
  /** A narrow screen opens at the newest column, which is the last one. */
  function newestFirst(node: HTMLElement) {
    if (ordered) node.scrollLeft = node.scrollWidth;
  }
</script>

{#snippet sortable(label: string, sort: TableSort, column: number | null, i: number)}
  {@const order = orderOf(table!.parts[i]!.rows, sort, column)}
  <button type="button" class="sort" title={order === undefined || column === null ? undefined : sort.reversed ? "Worst first" : "Best first"}
    onclick={() => (sorts = { ...sorts, [i]: nextSort(sort, column) })}>
    {label}<span class="arrow" aria-hidden="true">{ARROWS[order ?? "none"]}</span>
  </button>
{/snippet}

{#snippet withoutResults(missing: string[])}
  {#if missing.length > 0}<p class="older">No results here from {missing.map(labelOf).join(", ")}</p>{/if}
{/snippet}

<section class="table-section" aria-label={section.title} aria-busy={loading}>
  <h2>{section.title}</h2>
  {#if errorMsg !== null}
    <div class="panel state-panel error-panel" role="alert">
      <p>{errorMsg}</p>
      <button type="button" class="button-pill" onclick={() => (attempt += 1)}>Retry</button>
    </div>
  {:else if table === null}
    <div class="panel state-panel loading-panel" aria-live="polite"><p>Loading…</p></div>
  {:else if table.parts.length === 0}
    <div class="panel state-panel empty-panel"><p>No results</p></div>
  {:else}
    <div class="parts" class:stale={loading}>
    {#each table.parts as part, i (part)}
      {@const sort = sorts[i] ?? DEFAULT_SORT}
      {@const name = partLabel(part)}
      <div class="part">
        {#if name !== "" && name !== section.title}<h3>{name}</h3>{/if}
        <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
        <div class="panel scroller" role="region" tabindex="0" aria-label={name === "" ? section.title : name} {@attach newestFirst}>
          <table>
            <thead>
              {#if /^(run_)?tags\./.test(table.columns)}
                <tr><td></td><th scope="colgroup" colspan={part.columns.length} class="group" class:ordered>{propertyLabel(table.columns)}</th></tr>
              {/if}
              <tr>
                <th scope="col" aria-sort={orderOf(part.rows, sort, null)}>{@render sortable(propertyLabel(table.rows), sort, null, i)}</th>
                {#each part.columns as column, at (at)}
                  {@const commit = column.commit === null ? null : table.commits[column.commit]!}
                  {@const href = commit === null ? null : githubLink(repository, "commit", commit.sha)}
                  <th scope="col" class="number" aria-sort={orderOf(part.rows, sort, at)} title={commit?.title}>
                    {@render sortable(headerLabel(column, table.columns), sort, at, i)}
                    {#if commit !== null}
                      <span class="when">
                        {#if href !== null}<a {href} target="_blank" rel="noreferrer">{relativeTime(commit.timestamp)}</a>{:else}{relativeTime(commit.timestamp)}{/if}
                      </span>
                    {/if}
                  </th>
                {/each}
              </tr>
            </thead>
            <tbody>
              {#each sortRows(part.rows, sort) as row (row)}
                {@const severalSetups = row.cells.some((cell) => cell.status === "setup_changed")}
                {@const best = severalSetups ? "best with this setup" : "best"}
                <tr>
                  <th scope="row" title={row.label}>{headerLabel(row, table.rows)}</th>
                  {#each part.columns as _, at (at)}
                    {@const cell = cellAt(row, at)}
                    {#if cell === undefined}
                      <td class="number missing"><span aria-hidden="true">–</span><span class="sr-only">no result</span></td>
                    {:else}
                      {@const href = `/results/${cell.result_id}`}
                      {@const behind = ordered && at === part.columns.length - 1 ? behindBest(cell) : null}
                      {@const times = ordered ? null : timesBest(cell)}
                      <td class="number {cell.status}">
                        <a href={appURL(href)} title={about(cell, part, severalSetups)} class:strong={cell.best} onclick={(event) => go(event, href)}>{formatMeasurement(cell.value, cell.unit)}</a>
                        <span class="notes">
                          {#if cell.best}<span class="best">{best}</span>{/if}
                          {#if cell.status === "setup_changed"}<span class="change">{ordered ? "new setup" : "other setup"}</span>
                          {:else if cell.previous !== null}
                            <!-- A change from 0 has no percentage. -->
                            <span class="change {cell.status}">
                              {#if cell.status !== "unchanged"}<span aria-hidden="true">{(cell.change_percent ?? cell.value) < 0 ? "▼" : "▲"}</span>{/if}
                              {cell.change_percent === null ? "from 0" : percent(cell.change_percent)}{#if cell.status !== "unchanged"}<span class="sr-only">{` ${cell.status}`}</span>{/if}
                            </span>
                          {/if}
                          {#if times !== null}<span class="change">{formatTimes(times)} {best}</span>{/if}
                          {#if behind !== null}<span class="behind">{percent(behind).slice(1)} behind {best}</span>{/if}
                        </span>
                      </td>
                    {/if}
                  {/each}
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
        {@render withoutResults(machinesWithoutResults(table, asked, part))}
      </div>
    {/each}
    </div>
    {@render withoutResults(machinesWithoutResults(table, asked))}
    {#if table.older_commits && ordered}
      <p class="older">Older {propertyLabel(table.columns).toLowerCase()}s, and rows without a newer result, are left out</p>
    {:else if table.older_commits && isOrdered(table.rows)}
      <p class="older">Older {propertyLabel(table.rows).toLowerCase()}s are left out</p>
    {:else if table.older_commits}
      <p class="older">Results from before the newest {table.commits.length === 1 ? "commit" : `${table.commits.length} commits`} are left out</p>
    {/if}
  {/if}
</section>

<style>
  .table-section { display: grid; gap: 10px; min-width: 0; scroll-margin-top: 64px; }
  h2 { margin: 10px 0 0; font-size: 1.1rem; }
  h3 { margin: 0 0 6px; font-size: 0.9rem; font-weight: 650; overflow-wrap: anywhere; }
  .parts { display: flex; flex-wrap: wrap; align-items: flex-start; gap: 14px 18px; min-width: 0; }
  .parts.stale { opacity: 0.5; }
  .part { min-width: 0; max-width: 100%; }
  .scroller { width: fit-content; max-width: 100%; padding: 0; overflow-x: auto; }
  .scroller:focus-visible { outline: 2px solid var(--c-accent); outline-offset: 1px; }
  table { border-collapse: separate; border-spacing: 0; font-size: 0.85rem; }
  th, td { padding: 6px 12px; border-top: 1px solid var(--c-border-muted); text-align: left; vertical-align: top; }
  thead th { border-top: 0; color: var(--c-text-muted); font-weight: 600; white-space: nowrap; }
  thead td { border-top: 0; }
  .group { border-bottom: 1px solid var(--c-border-muted); }
  .group.ordered { text-align: right; }
  tbody th { max-width: 320px; font-weight: 550; overflow-wrap: anywhere; }
  tr > :first-child { position: sticky; left: 0; z-index: 1; border-right: 1px solid var(--c-border-muted); background: var(--c-surface); }
  .number { min-width: 92px; color: var(--c-text); text-align: right; font-variant-numeric: tabular-nums; white-space: nowrap; }
  td a { color: inherit; text-decoration: none; }
  td a:hover { color: var(--c-accent); text-decoration: underline; }
  td a.strong { font-weight: 700; }
  td.improved { background: var(--c-success-soft); }
  td.regressed { background: var(--c-error-soft); }
  thead .number, .missing, .change, .behind, .when, .older { color: var(--c-text-muted); }
  .notes { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 0 6px; font-size: 0.75rem; }
  .change.improved { color: var(--c-success); font-weight: 600; }
  .change.regressed { color: var(--c-error); font-weight: 600; }
  .best { color: var(--c-text); font-weight: 600; }
  .behind { flex-basis: 100%; }
  .sort { padding: 0; border: 0; background: none; color: inherit; font: inherit; cursor: pointer; }
  .sort:hover { color: var(--c-text); }
  .arrow:not(:empty) { margin-left: 3px; }
  .when { display: block; font-size: 0.72rem; font-weight: 400; }
  .when a { color: inherit; }
  .older { margin: 0; font-size: 0.8rem; overflow-wrap: anywhere; }
  .part .older { margin-top: 6px; }
  @media (max-width: 640px) {
    th, td { padding: 6px 9px; }
    tbody th { max-width: 38vw; }
  }
</style>
