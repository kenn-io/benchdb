<script lang="ts">
  import { appURL } from "../base-path";
  import { overlayScrollbars, PageHeader } from "@kenn-io/kit-ui";
  import { createBenchDBClient } from "../api/client";
  import { formatMeasurement } from "../format";
  import {
    loadResultsPage,
    type ResultListRow,
    type ResultsPageViewModel,
  } from "../results/loader";
  import {
    formatResultListQuery,
    interceptNavClick,
    navigate,
    type ResultListQuery,
  } from "../router";

  let {
    query,
    baseUrl = "",
  }: {
    query: ResultListQuery;
    baseUrl?: string;
  } = $props();

  const client = $derived(createBenchDBClient(baseUrl));

  let vm = $state<ResultsPageViewModel | null>(null);
  let loading = $state(true);
  let loadingMore = $state(false);
  let errorMsg = $state<string | null>(null);
  let moreErrorMsg = $state<string | null>(null);
  let reqToken = 0;

  let runID = $state("");
  let batchID = $state("");
  let runReason = $state("");
  let earliestTimestamp = $state("");
  let latestTimestamp = $state("");
  let exactFiltersOpen = $state(false);

  $effect(() => {
    runID = query.runID;
    batchID = query.batchID;
    runReason = query.runReason;
    earliestTimestamp = utcToDatetimeLocal(query.earliestTimestamp);
    latestTimestamp = utcToDatetimeLocal(query.latestTimestamp);
    void load(query);
  });

  async function load(q: ResultListQuery) {
    const token = ++reqToken;
    loading = true;
    loadingMore = false;
    errorMsg = null;
    moreErrorMsg = null;
    vm = null;
    try {
      const page = await loadResultsPage(client, { query: q, cursor: null });
      if (token !== reqToken) return;
      vm = page;
    } catch (err) {
      if (token !== reqToken) return;
      errorMsg = err instanceof Error ? err.message : String(err);
    } finally {
      if (token === reqToken) loading = false;
    }
  }

  async function loadMore() {
    if (vm === null || vm.nextCursor === null || loadingMore) return;
    const token = reqToken;
    loadingMore = true;
    moreErrorMsg = null;
    try {
      const page = await loadResultsPage(client, { query, cursor: vm.nextCursor });
      if (token !== reqToken) return;
      vm = summarizeRows([...vm.rows, ...page.rows], page.nextCursor);
    } catch (err) {
      if (token !== reqToken) return;
      moreErrorMsg = err instanceof Error ? err.message : String(err);
    } finally {
      if (token === reqToken) loadingMore = false;
    }
  }

  function summarizeRows(rows: ResultListRow[], nextCursor: string | null): ResultsPageViewModel {
    return {
      rows,
      nextCursor,
      loadedResults: rows.length,
      loadedRuns: new Set(rows.map((row) => row.runId)).size,
      loadedBatches: new Set(rows.map((row) => row.batchId).filter(Boolean)).size,
      loadedErrors: rows.filter((row) => row.hasError).length,
    };
  }

  function submitFilters(e: SubmitEvent) {
    e.preventDefault();
    navigate(`/results${formatResultListQuery(currentFilterQuery())}`);
  }

  function currentFilterQuery(): ResultListQuery {
    return {
      runID: runID.trim(),
      batchID: batchID.trim(),
      runReason: runReason.trim(),
      earliestTimestamp: editedTimestamp(earliestTimestamp, query.earliestTimestamp),
      latestTimestamp: editedTimestamp(latestTimestamp, query.latestTimestamp),
    };
  }

  function clearFilter(patch: Partial<ResultListQuery>) {
    navigate(`/results${formatResultListQuery({ ...query, ...patch })}`);
  }

  function go(e: MouseEvent, href: string) {
    if (!interceptNavClick(e)) return;
    e.preventDefault();
    navigate(href);
  }

  function formatTime(value: string): string {
    return new Intl.DateTimeFormat(undefined, {
      month: "short",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
    }).format(new Date(value));
  }

  function utcToDatetimeLocal(value: string): string {
    if (value.trim() === "") return "";
    const d = new Date(value);
    if (Number.isNaN(d.getTime())) return "";
    // Whole minutes go without seconds.
    return d.toISOString().slice(0, 19).replace(/:00$/, "");
  }

  /** A field that nobody changed keeps the exact time of the URL, which can have fractions of a second. */
  function editedTimestamp(value: string, original: string): string {
    return value === utcToDatetimeLocal(original) ? original : datetimeLocalToUTC(value);
  }

  function datetimeLocalToUTC(value: string): string {
    const trimmed = value.trim();
    if (trimmed === "") return "";
    return `${trimmed.length === 16 ? `${trimmed}:00` : trimmed}Z`;
  }

  function formatTimestampFilter(value: string): string {
    const localValue = utcToDatetimeLocal(value);
    return localValue === "" ? value : `${localValue.replace("T", " ")} UTC`;
  }

  function formatSVS(row: ResultListRow): string {
    return formatMeasurement(row.singleValueSummary, row.unit, "not computed");
  }

  function tagText(tag: { key: string; value: string }): string {
    return `${tag.key} ${tag.value}`;
  }

  function plural(n: number, word: string, pluralWord = `${word}s`): string {
    return `${n.toLocaleString()} ${n === 1 ? word : pluralWord}`;
  }

  let showRun = $derived(query.runID === "");
  let showBatch = $derived(vm !== null && vm.rows.some((row) => row.batchHref !== null));
  let showTrend = $derived(vm !== null && vm.rows.some((row) => row.trendHref !== null));

  let activeFilters = $derived([
    ...(query.runID !== ""
      ? [{ label: "run id", value: query.runID, clear: { runID: "" }, aria: `Remove run id filter ${query.runID}` }]
      : []),
    ...(query.batchID !== ""
      ? [{ label: "batch id", value: query.batchID, clear: { batchID: "" }, aria: `Remove batch id filter ${query.batchID}` }]
      : []),
    ...(query.runReason !== ""
      ? [{
          label: "run reason",
          value: query.runReason,
          clear: { runReason: "" },
          aria: `Remove run reason filter ${query.runReason}`,
        }]
      : []),
    ...(query.earliestTimestamp !== ""
      ? [{
          label: "earliest",
          value: formatTimestampFilter(query.earliestTimestamp),
          clear: { earliestTimestamp: "" },
          aria: `Remove earliest timestamp filter ${query.earliestTimestamp}`,
        }]
      : []),
    ...(query.latestTimestamp !== ""
      ? [{
          label: "latest",
          value: formatTimestampFilter(query.latestTimestamp),
          clear: { latestTimestamp: "" },
          aria: `Remove latest timestamp filter ${query.latestTimestamp}`,
        }]
      : []),
  ]);
</script>

<main class="page results-page">
  <PageHeader title="Benchmark results">
    {#snippet before()}<p class="eyebrow">Result explorer</p>{/snippet}
  </PageHeader>

  <div class="filter-toolbar">
    <button
      type="button"
      class="button-pill secondary"
      aria-expanded={exactFiltersOpen}
      onclick={() => (exactFiltersOpen = !exactFiltersOpen)}
    >
      Exact result filters
    </button>
    {#if activeFilters.length > 0}
      <a class="button-pill secondary" href={appURL("/results")} onclick={(e) => go(e, "/results")}>Clear</a>
    {/if}
  </div>

  {#if exactFiltersOpen}
    <section class="panel filter-disclosure" aria-label="Exact result filters">
      <form class="results-filters" onsubmit={submitFilters}>
        <label class="filter-label">
          Run ID
          <input type="text" bind:value={runID} placeholder="paste run id" autocomplete="off" />
        </label>
        <label class="filter-label">
          Batch ID
          <input type="text" bind:value={batchID} placeholder="paste batch id" autocomplete="off" />
        </label>
        <label class="filter-label">
          Run reason
          <input type="text" bind:value={runReason} placeholder="commit" autocomplete="off" />
        </label>
        <label class="filter-label">
          Earliest result time (UTC)
          <input type="datetime-local" step="1" bind:value={earliestTimestamp} />
        </label>
        <label class="filter-label">
          Latest result time (UTC)
          <input type="datetime-local" step="1" bind:value={latestTimestamp} />
        </label>
        <div class="filter-actions">
          <button type="submit" class="button-pill">Apply exact filters</button>
          <a class="button-pill secondary" href={appURL("/results")} onclick={(e) => go(e, "/results")}>Clear</a>
        </div>
      </form>
    </section>
  {/if}

  {#if activeFilters.length > 0}
    <div class="active-filters" role="group" aria-label="Active result filters">
      {#each activeFilters as filter (filter)}
        <button type="button" class="filter-chip" aria-label={filter.aria} onclick={() => clearFilter(filter.clear)}>
          <span class="chip-label">{filter.label}</span>
          <span class="chip-value">{filter.value}</span>
          <span class="chip-x" aria-hidden="true">&times;</span>
        </button>
      {/each}
    </div>
  {/if}

  {#if errorMsg}
    <section class="panel state-panel error-panel" role="alert">
      <h2>Failed to load results</h2>
      <p>{errorMsg}</p>
    </section>
  {:else if loading || vm === null}
    <section class="panel state-panel loading-panel" aria-live="polite">
      <h2>Loading benchmark results</h2>
      <p>Loading...</p>
    </section>
  {:else if vm.rows.length === 0}
    <section class="panel state-panel empty-panel" aria-label="No matching benchmark results">
      <h2>No benchmark results match the current filters</h2>
      <a class="button-pill" href={appURL("/series")} onclick={(e) => go(e, "/series")}>Browse series</a>
    </section>
  {:else}
    <p class="summary-line" aria-label="Result list summary">
      <span class="summary-item">
        {plural(vm.loadedResults, "result")}{vm.nextCursor === null ? "" : "+"}
      </span>
      {#if showRun}<span class="summary-item">{plural(vm.loadedRuns, "run")}</span>{/if}
      {#if vm.loadedBatches > 0}
        <span class="summary-item">{plural(vm.loadedBatches, "batch", "batches")}</span>
      {/if}
      {#if vm.loadedErrors > 0}
        <span class="summary-item warning">{plural(vm.loadedErrors, "error")}</span>
      {/if}
    </p>

    <section
      class="panel table-panel"
      aria-label="Benchmark results"
      {@attach overlayScrollbars({ axis: "x" })}
    >
      <table class="data-table stacked-table results-table">
        <colgroup>
          <col class="benchmark-col" />
          <col class="svs-col" />
          {#if showRun}<col class="run-col" />{/if}
          {#if showBatch}<col class="batch-col" />{/if}
          <col class="commit-col" />
          <col class="time-col" />
          {#if showTrend}<col class="series-col" />{/if}
        </colgroup>
        <thead>
          <tr>
            <th>Benchmark</th>
            <th>Measurement</th>
            {#if showRun}<th>Run</th>{/if}
            {#if showBatch}<th>Batch</th>{/if}
            <th>Commit</th>
            <th>Time</th>
            {#if showTrend}<th>Trend</th>{/if}
          </tr>
        </thead>
        <tbody>
          {#each vm.rows as row (row.id)}
            <tr class:error-row={row.hasError}>
              <td data-label="Benchmark">
                <a
                  class="row-primary-link"
                  href={appURL(row.resultHref)}
                  aria-label={`Open result ${row.id} for ${row.benchmarkName}`}
                  onclick={(e) => go(e, row.resultHref)}
                >{row.benchmarkName}</a>
                <div class="row-metadata">
                  <span class="muted-detail mono" title={row.id}>result {row.displayResultId}</span>
                  {#each row.primaryTags as tag}
                    <span class="tag-chip">{tagText(tag)}</span>
                  {/each}
                </div>
              </td>
              <td class="numeric" data-label="Measurement">
                {#if row.hasError}
                  <span class="status-badge warning">error</span>
                {:else}
                  <strong>{formatSVS(row)}</strong>
                  <span class="subtle-inline">{row.singleValueSummaryType}</span>
                {/if}
              </td>
              {#if showRun}
                <td data-label="Run">
                  <a
                    class="mono"
                    href={appURL(row.runHref)}
                    aria-label={`Open run ${row.runId}`}
                    title={row.runId}
                    onclick={(e) => go(e, row.runHref)}
                  >{row.displayRunId}</a>
                  {#if row.runReason}
                    <div class="metadata-line">{row.runReason}</div>
                  {/if}
                </td>
              {/if}
              {#if showBatch}
                <td data-label="Batch">
                  {#if row.batchId && row.batchHref}
                    <a
                      class="mono"
                      href={appURL(row.batchHref)}
                      aria-label={`Open batch ${row.batchId}`}
                      title={row.batchId}
                      onclick={(e) => go(e, row.batchHref!)}
                    >{row.displayBatchId}</a>
                  {/if}
                </td>
              {/if}
              <td class="commit-cell" data-label="Commit">
                <span class="identity-stack">
                  {#if row.commitSha !== null}
                    <span class="mono" title={row.commitSha}>{row.shortCommit}</span>
                    {/if}
                  {#if row.repository !== ""}
                    <span class="metadata-line" title={row.repository}>{row.repositoryLabel}</span>
                  {/if}
                </span>
              </td>
              <td class="time-cell" data-label="Time">{formatTime(row.timestamp)}</td>
              {#if showTrend}
                <td data-label="Trend">
                  {#if row.trendHref !== null}
                    {@const trendHref = row.trendHref}
                    <a
                      class="button-pill secondary"
                      href={appURL(trendHref)}
                      aria-label={`trend for ${row.benchmarkName} result ${row.id}`}
                      onclick={(e) => go(e, trendHref)}
                    >
                      Trend
                    </a>
                  {/if}
                </td>
              {/if}
            </tr>
          {/each}
        </tbody>
      </table>
    </section>

    {#if moreErrorMsg}
      <section class="panel state-panel error-panel" role="alert">
        <h2>Failed to load more</h2>
        <p>{moreErrorMsg}</p>
      </section>
    {/if}
    {#if vm.nextCursor !== null}
      <button type="button" class="button-pill more" onclick={loadMore} disabled={loadingMore}>
        {loadingMore ? "Loading…" : "Load more"}
      </button>
    {/if}
  {/if}
</main>

<style>
  .results-page {
    gap: 12px;
  }
  .filter-toolbar {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }

  .filter-disclosure {
    padding: 0;
  }

  .results-filters {
    display: grid;
    grid-template-columns: repeat(5, minmax(130px, 1fr)) auto;
    gap: 10px;
    align-items: end;
    padding: 0 12px 12px;
  }

  .secondary {
    background: var(--c-surface);
    color: var(--c-text-muted);
  }
  .subtle-inline {
    color: var(--c-text-muted);
    font-size: 0.76rem;
  }

  .results-table {
    --stacked-label-width: 82px;
  }

  .benchmark-col {
    width: 30%;
  }

  .run-col {
    width: 16%;
  }

  .batch-col {
    width: 13%;
  }

  .svs-col {
    width: 13%;
  }

  .commit-col {
    width: 12%;
  }

  .time-col {
    width: 10%;
  }

  .series-col {
    width: 86px;
  }

  .identity-stack {
    display: grid;
    gap: 3px;
    min-width: 0;
  }

  .row-metadata {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 4px 8px;
    min-width: 0;
    margin-top: 4px;
  }

  .tag-chip {
    color: var(--c-text-muted);
    background: var(--c-surface-subtle);
    border: 1px solid var(--c-border);
    border-radius: 999px;
    padding: 1px 6px;
    font-size: 0.68rem;
    line-height: 1.35;
  }

  .metadata-line {
    color: var(--c-text-faint);
    font-size: 0.72rem;
    line-height: 1.3;
    overflow-wrap: anywhere;
  }

  .muted-detail {
    color: var(--c-text-faint);
    font-size: 0.72rem;
  }

  .numeric {
    font-variant-numeric: tabular-nums;
  }

  .time-cell {
    white-space: nowrap;
  }

  .error-panel h2 {
    color: var(--c-error);
  }

  @media (max-width: 1120px) {
    .results-filters {
      grid-template-columns: repeat(3, minmax(140px, 1fr));
    }
  }
  @media (max-width: 760px) {
    .results-filters {
      grid-template-columns: 1fr;
    }
    .time-cell {
      white-space: normal;
    }
  }
</style>
