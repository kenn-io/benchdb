<script lang="ts">
  import { shellQuote } from "../shell";
  import { appURL } from "../base-path";
  import { copyPlainText } from "../clipboard";
  import {
    DateRangePicker,
    localDateStr,
    PageHeader,
    SelectDropdown,
    type RangeSelection,
    type SelectDropdownOption,
  } from "@kenn-io/kit-ui";
  import { onMount, tick } from "svelte";

  import { createBenchDBClient } from "../api/client";
  import { formatMeasurement } from "../format";
  import { saveSelectedBaseline } from "../series/baseline";
  import { loadTrend, type TrendSource, type TrendViewModel } from "../series/loader";
  import {
    chartTimeExtent,
    deviationText,
    flagsText,
    type SeriesPoint,
    toTableRow,
    type TableRow,
    windowAnchorDate,
    windowPoints,
  } from "../series/transform";
  import {
    formatCompareQuery,
    formatTrendQuery,
    interceptNavClick,
    navigate,
    type TrendQuery,
    type TrendSigma,
  } from "../router";
  import { formatDate, formatDateTime, tagsText } from "../browse/transform";
  import DetailTable from "./DetailTable.svelte";
  import EnvironmentDetails from "./EnvironmentDetails.svelte";
  import FleetSeriesChart from "./FleetSeriesChart.svelte";
  import MeasurementValue from "./MeasurementValue.svelte";
  import SeriesChart from "./SeriesChart.svelte";

  let {
    source,
    query,
    baseUrl = "",
  }: {
    source: TrendSource;
    query: TrendQuery;
    baseUrl?: string;
  } = $props();

  const TREND_TABLE_INITIAL_ROWS = 200;
  const TREND_TABLE_ROW_CHUNK = 200;
  const sigmaOptions: SelectDropdownOption[] = [1, 2, 3, 5].map((sigma) => ({
    value: String(sigma),
    label: `±${sigma}σ`,
  }));
  const yAxisOptions: SelectDropdownOption[] = [
    { value: "zero", label: "Start at zero" },
    { value: "observed", label: "Fit to data" },
  ];
  type TrendFilter = "all" | "outliers" | "steps";
  type ComparePick = {
    id: string;
    sha: string;
    machineName: string;
    fingerprint: string;
    unit: string | null;
  };

  function trackPoints(track: TrendViewModel["tracks"][number]): SeriesPoint[] {
    return track.segments
      .flatMap((segment) => segment.points)
      .sort((a, b) => a.chartMs - b.chartMs || a.resultId.localeCompare(b.resultId));
  }

  let vm = $state<TrendViewModel | null>(null);
  let errorMsg = $state<string | null>(null);
  let selectedResultId = $state<string | null>(null);
  let rowLimit = $state(TREND_TABLE_INITIAL_ROWS);
  let trendFilter = $state<TrendFilter>("all");
  let exportCopy = $state<"copied" | "copying failed" | null>(null);
  let selectedPanel = $state<HTMLElement>();
  let machineFilter = $state("all");
  let refreshing = $state(false);
  let refreshError = $state(false);
  let lastCheckedAt = $state<number | null>(null);
  let newPointCount = $state(0);
  let latestArrival = $state<{ machineName: string; point: SeriesPoint } | null>(null);
  let canWrite = $state(false);

  async function loadWriteCapability() {
    try {
      const res = await createBenchDBClient(baseUrl).authCapabilities();
      canWrite = res.status < 400 && res.data?.can_write_results === true;
    } catch {
      canWrite = false;
    }
  }

  async function selectBaseline(startResultId: string, throughResultId: string): Promise<string | null> {
    const error = await saveSelectedBaseline(createBenchDBClient(baseUrl), startResultId, throughResultId);
    if (error !== null) return error;
    // A refresh already in flight may have read the history before the save.
    await inflightRefresh;
    await refreshTrend();
    return null;
  }

  function addedResults(
    previous: TrendViewModel,
    next: TrendViewModel,
  ): { machineName: string; point: SeriesPoint }[] {
    const previousIDs = new Set(
      previous.tracks.flatMap((track) => trackPoints(track).map((point) => point.resultId)),
    );
    return next.tracks.flatMap((track) =>
      trackPoints(track)
        .filter((point) => !previousIDs.has(point.resultId))
        .map((point) => ({ machineName: track.machineName, point })),
    );
  }

  let inflightRefresh: Promise<void> | null = null;

  function refreshTrend(initial = false): Promise<void> {
    if (refreshing) return inflightRefresh ?? Promise.resolve();
    inflightRefresh = loadAndApplyTrend(initial);
    return inflightRefresh;
  }

  async function loadAndApplyTrend(initial: boolean) {
    refreshing = true;
    try {
      const next = await loadTrend(createBenchDBClient(baseUrl), source);
      if (vm !== null) {
        const arrivals = addedResults(vm, next);
        newPointCount += arrivals.length;
        latestArrival = arrivals[arrivals.length - 1] ?? latestArrival;
      }
      vm = next;
      errorMsg = null;
      lastCheckedAt = Date.now();
      refreshError = false;
    } catch (err) {
      if (initial || vm === null) {
        errorMsg = err instanceof Error ? err.message : String(err);
      } else {
        refreshError = true;
      }
    } finally {
      refreshing = false;
    }
  }

  onMount(() => {
    void loadWriteCapability();
    void refreshTrend(true);
    const interval = window.setInterval(() => void refreshTrend(), 30_000);
    return () => window.clearInterval(interval);
  });

  let tracks = $derived(vm?.tracks ?? []);
  let fleetPoints = $derived(
    tracks.flatMap(trackPoints).sort((a, b) => a.chartMs - b.chartMs),
  );
  let machineSummaries = $derived(
    tracks.map((track) => {
      const points = trackPoints(track);
      return {
        machineName: track.machineName,
        pointCount: points.length,
        latest: points[points.length - 1] ?? null,
      };
    }),
  );
  let fleetCommitCount = $derived(new Set(fleetPoints.map((point) => point.commitHash)).size);
  let machineOptions = $derived.by((): SelectDropdownOption[] => [
    { value: "all", label: `All machines (${fleetPoints.length})`, triggerLabel: "All machines" },
    ...machineSummaries.map((summary) => ({
      value: summary.machineName,
      label: `${summary.machineName} (${summary.pointCount})`,
      triggerLabel: summary.machineName,
    })),
  ]);
  let activeTrack = $derived(
    machineFilter === "all"
      ? (tracks.length === 1 ? tracks[0]! : null)
      : (tracks.find((track) => track.machineName === machineFilter) ?? null),
  );
  let all = $derived(
    activeTrack === null
      ? tracks.flatMap(trackPoints).sort((a, b) => a.chartMs - b.chartMs)
      : trackPoints(activeTrack),
  );
  let rangeAnchor = $derived(windowAnchorDate(all, new Date()));
  let earliestDate = $derived.by(() => {
    const earliest = chartTimeExtent(all)?.min;
    return earliest === undefined ? null : localDateStr(new Date(earliest));
  });
  let latestDate = $derived(localDateStr(rangeAnchor));
  let currentResultId = $derived(source.kind === "result" ? source.resultId : null);
  // The page starts with 90 days, or with more if the result it was opened from is older.
  let startDays = $derived.by(() => {
    const linked = fleetPoints.filter((point) => point.resultId === currentResultId);
    if (linked.length === 0) return 90;
    const anchor = windowAnchorDate(fleetPoints, new Date());
    return [90, 365].find((days) => windowPoints(linked, { mode: "relative", days }, anchor).length > 0) ?? 0;
  });
  let range = $derived<RangeSelection>(query.range ?? { mode: "relative", days: startDays });
  let visible = $derived(windowPoints(all, range, rangeAnchor));
  let visibleDates = $derived(
    visible.length === 0
      ? null
      : `${formatDate(new Date(visible[0]!.chartMs).toISOString())} – ${formatDate(new Date(visible[visible.length - 1]!.chartMs).toISOString())}`,
  );
  let visibleCommitCount = $derived(new Set(visible.map((point) => point.commitHash)).size);
  let visibleTracks = $derived(
    tracks
      .filter((track) => machineFilter === "all" || track.machineName === machineFilter)
      .map((track) => ({
        ...track,
        segments: track.segments
          .map((segment) => ({
            ...segment,
            points: windowPoints(segment.points, range, rangeAnchor),
          }))
          .filter((segment) => segment.points.length > 0),
      }))
      .filter((track) => track.segments.length > 0),
  );
  let visibleSegmentCount = $derived(
    visibleTracks.reduce((count, track) => count + track.segments.length, 0),
  );
  let outlierCount = $derived(visible.filter((p) => p.stats.isOutlier).length);
  let stepCount = $derived(visible.filter((p) => p.stats.isStep || p.stats.beginsChange).length);
  let rows = $derived(filteredTableRows(visibleTracks, trendFilter));
  let displayedRows = $derived(rows.slice(0, rowLimit));
  let hiddenRowCount = $derived(Math.max(0, rows.length - displayedRows.length));
  let selectedIndex = $derived.by(() => {
    if (selectedResultId === null) return null;
    const index = visible.findIndex((point) => point.resultId === selectedResultId);
    return index < 0 ? null : index;
  });
  let selected = $derived(selectedIndex === null ? null : (visible[selectedIndex] ?? null));
  let exportResultID = $derived(
    selected?.resultId ??
      (source.kind === "result" ? source.resultId : (visible[visible.length - 1]?.resultId ?? null)),
  );
  let exportServerURL = $derived(baseUrl !== "" ? baseUrl : browserOrigin());
  let exportCommand = $derived(
    exportResultID === null
      ? null
      : `benchdb history export ${shellQuote(exportResultID)} --server ${shellQuote(exportServerURL)} --output history.csv`,
  );

  // Compare picks are page-local workflow state: the shareable artifact is the
  // /compare URL the bar produces, not the picking session. Picks retain the
  // machine and fingerprint identity required by the compare API.
  let baselinePick = $state<ComparePick | null>(null);
  let contenderPick = $state<ComparePick | null>(null);

  let picksComparable = $derived(
    baselinePick === null || contenderPick === null || (
      baselinePick.machineName === contenderPick.machineName &&
      baselinePick.fingerprint === contenderPick.fingerprint &&
      baselinePick.unit === contenderPick.unit
    ),
  );

  let compareHref = $derived(
    baselinePick !== null && contenderPick !== null && picksComparable
      ? `/compare${formatCompareQuery({
          baseline: baselinePick.id,
          contender: contenderPick.id,
          threshold: null,
          thresholdZ: null,
        })}`
      : null,
  );

  function comparePick(point: SeriesPoint): ComparePick | null {
    for (const track of tracks) {
      for (const segment of track.segments) {
        if (segment.points.some((candidate) => candidate.resultId === point.resultId)) {
          return {
            id: point.resultId,
            sha: point.commitHash,
            machineName: track.machineName,
            fingerprint: segment.fingerprint,
            unit: point.unit,
          };
        }
      }
    }
    return null;
  }

  function clearPicks() {
    baselinePick = null;
    contenderPick = null;
  }

  // Range and table-filter changes intentionally clear the selection because
  // they re-window the selectable row set. Live refreshes do not: the selected
  // result id is remapped to its new position when historical points arrive.
  $effect(() => {
    void range;
    void trendFilter;
    void machineFilter;
    selectedResultId = null;
    rowLimit = TREND_TABLE_INITIAL_ROWS;
    exportCopy = null;
  });

  $effect(() => {
    void exportCommand;
    exportCopy = null;
  });

  function basePath(): string {
    if (source.kind === "benchmark") return `/benchmarks/${source.benchmarkId}`;
    if (source.kind === "fingerprint") return `/series/${source.fingerprint}`;
    return `/benchmarks/history/${source.resultId}`;
  }

  function setControl(patch: Partial<TrendQuery>) {
    navigate(`${basePath()}${formatTrendQuery({ ...query, ...patch })}`);
  }

  function setRange(range: RangeSelection) {
    setControl({ range });
  }

  function select(index: number) {
    selectedResultId = visible[index]?.resultId ?? null;
  }

  async function selectRow(row: TableRow, keyboard: boolean) {
    selectedResultId = row.resultId;
    if (!keyboard) return;
    // The panel is above the table, many tab stops away.
    await tick();
    selectedPanel?.focus();
  }

  function openResult(resultId: string) {
    navigate(`/results/${resultId}`);
  }

  function browserOrigin(): string {
    if (typeof window === "undefined") return "";
    return window.location.origin + appURL("/").replace(/\/$/, "");
  }

  function pointMatchesFilter(point: SeriesPoint, filter: TrendFilter): boolean {
    if (filter === "outliers") return point.stats.isOutlier;
    if (filter === "steps") return point.stats.isStep || point.stats.beginsChange;
    return true;
  }

  function filteredTableRows(sourceTracks: typeof visibleTracks, filter: TrendFilter): TableRow[] {
    return sourceTracks
      .flatMap((track) => track.segments.flatMap((segment) =>
        segment.points.map((point) => ({ point, machineName: track.machineName }))))
      .sort((a, b) => a.point.chartMs - b.point.chartMs)
      .flatMap(({ point, machineName }, index) => pointMatchesFilter(point, filter)
        ? [toTableRow(point, index, vm?.identity.lessIsBetter ?? null, machineName)]
        : [])
      .sort((a, b) => b.chartMs - a.chartMs || b.resultId.localeCompare(a.resultId));
  }

  function rowCountText(): string {
    if (trendFilter === "all") {
      if (displayedRows.length === visible.length) return "";
      return `showing ${displayedRows.length} of ${rows.length} points`;
    }
    return `showing ${displayedRows.length} of ${rows.length} filtered points`;
  }

  function checkedAtText(): string {
    if (lastCheckedAt === null) return "connecting";
    return `checked ${new Intl.DateTimeFormat(undefined, {
      hour: "numeric",
      minute: "2-digit",
      second: "2-digit",
    }).format(new Date(lastCheckedAt))}`;
  }

  function resultCountText(count: number): string {
    return `${count} ${count === 1 ? "result" : "results"}`;
  }

  async function copyExportCommand() {
    const command = exportCommand;
    if (command === null) return;
    const copied = await copyPlainText(command).catch(() => false);
    if (exportCommand === command) exportCopy = copied ? "copied" : "copying failed";
  }

  function orientation(lessIsBetter: boolean | null): string | null {
    if (lessIsBetter === null) return null;
    return lessIsBetter ? "lower is better" : "higher is better";
  }
</script>

{#if errorMsg}
  <main class="page trend-page">
    <section class="panel state-panel">
      <h1>Trend unavailable</h1>
      <p class="error" role="alert">Failed to load series: {errorMsg}</p>
      {#if source.kind === "result"}
        <a
          class="button-pill"
          href={appURL(`/results/${source.resultId}`)}
          onclick={(e) => {
            if (!interceptNavClick(e)) return;
            e.preventDefault();
            openResult(source.resultId);
          }}
        >Open result details</a>
      {/if}
    </section>
  </main>
{:else if !vm}
  <main class="page trend-page">
    <section class="panel state-panel">
      <h1>Loading trend</h1>
      <p>Loading...</p>
    </section>
  </main>
{:else}
  <!-- @const pins the narrowed view-model for the PageHeader snippets, which are closures. -->
  {@const trend = vm}
  <main class="page trend-page">
    <section class="trend-context panel" aria-label="Trend context">
      <PageHeader>
        {#snippet title()}<span title={trend.identity.benchmarkId}>{trend.identity.benchmarkName}</span>{/snippet}
        {#snippet before()}<p class="eyebrow">Benchmark trend</p>{/snippet}
        {#snippet description()}
          <span class="ident">
            {#if tagsText(trend.identity.caseTags) !== ""}<span>{tagsText(trend.identity.caseTags)}</span>{/if}
            <span>{trend.tracks.length} {trend.tracks.length === 1 ? "machine" : "machines"}</span>
            <span title={trend.identity.repository}>{trend.identity.repositoryLabel}</span>
            {#if orientation(trend.identity.lessIsBetter) !== null}
              <span>{orientation(trend.identity.lessIsBetter)}</span>
            {/if}
          </span>
        {/snippet}
        {#snippet actions()}
          <div class="live-status" class:warning={refreshError} aria-live="polite">
            <span class="live-dot"></span>
            <span>{refreshError ? "refresh failed" : newPointCount > 0 ? `${newPointCount} new ${newPointCount === 1 ? "result" : "results"}` : checkedAtText()}</span>
            {#if latestArrival !== null}
              <span class="arrival-detail">
                {latestArrival.machineName} · {latestArrival.point.commitHash.slice(0, 8)} ·
                {formatDate(new Date(latestArrival.point.chartMs).toISOString())}
              </span>
            {/if}
            <button type="button" class="refresh-button" disabled={refreshing} onclick={() => refreshTrend()}>
              {refreshing ? "Refreshing…" : "Refresh"}
            </button>
          </div>
        {/snippet}
      </PageHeader>
      {#if !vm.unitConsistent}
        <div class="integrity" role="alert">
          data integrity: this series mixes units ({vm.units.map((unit) => unit ?? "unit not set").join(", ")}) — values are
          not directly comparable
        </div>
      {/if}

    {#if all.length > 0}
    <div class="context-toolbar">
      <div class="toolbar controls">
        <label class="filter-label machine-select">
          Machine
          <SelectDropdown
            value={machineFilter}
            options={machineOptions}
            title="Machine"
            onchange={(value) => (machineFilter = value)}
          />
        </label>
        <div class="filter-label range-control">
          <span>Range</span>
          <DateRangePicker
            selection={range}
            onSelect={setRange}
            {earliestDate}
            maxDate={latestDate}
          />
        </div>
        <label class="filter-label">
          Band
          <SelectDropdown
            value={String(query.sigma)}
            options={sigmaOptions}
            title="Band"
            onchange={(value) => setControl({ sigma: Number(value) as TrendSigma })}
          />
        </label>
        <label class="filter-label machine-select">
          Y-axis
          <SelectDropdown
            value={query.yAxis}
            options={yAxisOptions}
            title="Y-axis"
            onchange={(value) => setControl({ yAxis: value === "observed" ? "observed" : "zero" })}
          />
        </label>
      </div>

      <p class="summary-line context-summary" aria-label="Trend summary">
        <span class="summary-item">{visible.length} machine {visible.length === 1 ? "result" : "results"}</span>
        <span class="summary-item">{visibleCommitCount} {visibleCommitCount === 1 ? "commit" : "commits"}</span>
        {#if visibleDates !== null}
          <span
            class="summary-item"
            title="The x-axis uses commit time. Backfilled results appear at the commit's date."
          >{visibleDates}</span>
        {/if}
        {#if outlierCount > 0}
          <span class="summary-item">{outlierCount} {outlierCount === 1 ? "outlier" : "outliers"}</span>
        {/if}
        {#if stepCount > 0}
          <span class="summary-item">{stepCount} {stepCount === 1 ? "step" : "steps"}</span>
        {/if}
      </p>
    </div>

    <!-- The bar lives outside the windowed branch: picks are id-based and
         survive range changes, so switching to an empty window must not
         strand a pending comparison. -->
    {#if baselinePick !== null || contenderPick !== null}
      <div class="compare-bar">
        <span>baseline: {baselinePick?.sha ?? "—"}</span>
        <span>contender: {contenderPick?.sha ?? "—"}</span>
        {#if compareHref !== null}
          {@const href = compareHref}
          <a
            class="button-pill primary"
            href={appURL(href)}
            onclick={(e) => {
              if (!interceptNavClick(e)) return;
              e.preventDefault();
              navigate(href);
            }}
          >Compare</a>
        {:else if baselinePick !== null && contenderPick !== null && !picksComparable}
          <span class="compare-warning" role="alert">Choose results from the same machine, environment, and unit.</span>
        {:else}
          <span class="faint">pick both points to compare</span>
        {/if}
        <button type="button" class="button-pill" onclick={clearPicks}>clear</button>
      </div>
    {/if}

    {/if}
  </section>

  {#if all.length === 0}
    <p class="empty">This series has no default-branch history.</p>
  {:else}
    {#if visible.length === 0}
      <p class="empty">
        No points in the selected range —
        <button
          type="button"
          class="link"
          onclick={() => setRange({ mode: "relative", days: 0 })}
        >
          show all {all.length} points
        </button>
      </p>
    {:else}
      {#if !vm.unitConsistent}
        <p class="empty chart-suppressed">Chart unavailable because this benchmark mixes measurement units.</p>
      {:else if visibleSegmentCount > 1}
        <FleetSeriesChart
          tracks={visibleTracks}
          lessIsBetter={vm.identity.lessIsBetter}
          sigma={query.sigma}
          zeroBased={query.yAxis === "zero"}
          onopen={openResult}
        />
      {:else}
        <SeriesChart
          points={visibleTracks[0]?.segments[0]?.points ?? []}
          lessIsBetter={vm.identity.lessIsBetter}
          sigma={query.sigma}
          zeroBased={query.yAxis === "zero"}
          {selectedIndex}
          {currentResultId}
          onselect={select}
          onopen={openResult}
          onselectbaseline={canWrite ? selectBaseline : undefined}
        />
      {/if}
      {#if selected !== null}
        <!-- @const pins the narrowed point: TS narrowing on the nullable $derived
             does not survive into the onclick closure. -->
        {@const sel = selected}
        <section class="selected-panel panel" aria-label="Selected point" tabindex="-1" bind:this={selectedPanel}>
          <div>
            <span class="eyebrow">selected point</span>
            <strong>{sel.commitHash}</strong>
            <span class="faint numeric-text"><MeasurementValue value={sel.svs} unit={sel.unit} /></span>
          </div>
          <dl class="point-meta">
            <div>
              <dt>result</dt>
              <dd>{sel.resultId}</dd>
            </div>
            <div>
              <dt>measured</dt>
              <dd>{formatDateTime(sel.resultTimestampMs)}</dd>
            </div>
            <div>
              <dt>vs. rolling mean</dt>
              <dd>{deviationText(sel.stats.z, vm.identity.lessIsBetter) ?? "—"}</dd>
            </div>
            <div>
              <dt>flags</dt>
              <dd>{flagsText(sel.stats) || "none"}</dd>
            </div>
          </dl>
          <div class="actions">
            <a
              class="button-pill"
              href={appURL(`/results/${sel.resultId}`)}
              onclick={(e) => {
                if (!interceptNavClick(e)) return;
                e.preventDefault();
                openResult(sel.resultId);
              }}
            >Open result</a>
            <button
              type="button"
              class="button-pill"
              onclick={() => (baselinePick = comparePick(sel))}
            >set baseline</button>
            <button
              type="button"
              class="button-pill"
              onclick={() => (contenderPick = comparePick(sel))}
            >set contender</button>
          </div>
        </section>
      {/if}
      <section class="panel table-panel history-table-panel" aria-label="Trend history">
        <header class="history-heading">
          <div>
            <h2>Results</h2>
            {#if rowCountText() !== ""}<p class="row-count">{rowCountText()}</p>{/if}
          </div>
          <div class="filter-bar" aria-label="Trend point filters">
            <button
              type="button"
              class="button-pill"
              class:active={trendFilter === "all"}
              aria-pressed={trendFilter === "all"}
              onclick={() => (trendFilter = "all")}
            >All {visible.length}</button>
            <button
              type="button"
              class="button-pill"
              class:active={trendFilter === "outliers"}
              aria-pressed={trendFilter === "outliers"}
              onclick={() => (trendFilter = "outliers")}
            >Outliers {outlierCount}</button>
            <button
              type="button"
              class="button-pill"
              class:active={trendFilter === "steps"}
              aria-pressed={trendFilter === "steps"}
              onclick={() => (trendFilter = "steps")}
            >Steps {stepCount}</button>
          </div>
        </header>
        <DetailTable
          rows={displayedRows}
          {selectedResultId}
          onselect={selectRow}
          onopen={(row) => openResult(row.resultId)}
        />
      </section>
      {#if hiddenRowCount > 0}
        <button type="button" class="button-pill more" onclick={() => (rowLimit += TREND_TABLE_ROW_CHUNK)}>
          Show more
        </button>
      {/if}
      <section class="secondary-tools">
        {#if activeTrack !== null && activeTrack.segments.length > 0}
          <EnvironmentDetails context={activeTrack.segments[activeTrack.segments.length - 1]!.context} label="Selected machine environment" />
        {/if}
        {#if exportCommand !== null}
          <details class="export-panel panel" role="region" aria-label="History export">
            <summary>Export history</summary>
            <div class="export-content">
              <code>{exportCommand}</code>
              <button type="button" class="button-pill" onclick={copyExportCommand}>Copy export command</button>
              {#if exportCopy !== null}<span class="copied" class:failed={exportCopy !== "copied"} role="status">{exportCopy}</span>{/if}
            </div>
          </details>
        {/if}
      </section>
    {/if}
  {/if}
  </main>
{/if}

<style>
  .trend-page {
    max-width: 1600px;
  }
  .trend-context {
    display: grid;
    gap: 8px;
    padding: 10px 12px;
    background: var(--c-surface);
  }
  .ident {
    display: flex;
    gap: 10px;
    flex-wrap: wrap;
    overflow-wrap: anywhere;
  }
  .faint { color: var(--c-text-faint); }
  .integrity {
    padding: 7px 9px;
    border-radius: var(--radius-sm);
    background: var(--c-warn-bg);
    border: 1px solid var(--c-warning);
    color: var(--c-warn-text);
    font-size: 0.8rem;
  }
  .error { color: var(--c-error); }
  .empty { color: var(--c-text-muted); }
  .controls {
    align-items: end;
  }
  .controls .filter-label {
    min-width: 120px;
  }
  .context-toolbar {
    display: flex;
    align-items: flex-end;
    justify-content: space-between;
    gap: 8px 20px;
    flex-wrap: wrap;
  }
  .context-summary {
    justify-content: flex-end;
    padding-bottom: 4px;
  }
  .live-status {
    display: flex;
    align-items: center;
    gap: 7px;
    color: var(--c-text-muted);
    font-size: 0.76rem;
    white-space: nowrap;
  }
  .live-dot { width: 7px; height: 7px; border-radius: 50%; background: var(--c-success); }
  .live-status.warning .live-dot { background: var(--c-error); }
  .arrival-detail {
    color: var(--c-text);
    font-variant-numeric: tabular-nums;
  }
  .refresh-button {
    padding: 3px 7px;
    border: 1px solid var(--c-border-muted);
    border-radius: var(--radius-sm);
    background: var(--c-surface);
    color: var(--c-text);
    cursor: pointer;
  }
  .refresh-button:disabled { cursor: wait; opacity: 0.65; }
  .filter-bar { display: flex; gap: 0.45rem; flex-wrap: wrap; }
  .selected-panel {
    margin: 0.65rem 0;
    padding: 0.65rem 0.75rem;
  }
  .selected-panel {
    display: grid;
    grid-template-columns: minmax(10rem, 1.2fr) minmax(12rem, 2fr) auto;
    gap: 0.9rem;
    align-items: center;
  }
  .selected-panel strong, .selected-panel .faint { display: block; overflow-wrap: anywhere; }
  .eyebrow {
    display: block;
    color: var(--c-text-muted);
    font-size: 0.68rem;
    text-transform: uppercase;
    letter-spacing: 0;
    margin-bottom: 0.15rem;
  }
  .point-meta {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 0.6rem;
    margin: 0;
  }
  .point-meta div { min-width: 0; }
  .point-meta dt {
    color: var(--c-text-muted);
    font-size: 0.68rem;
    text-transform: uppercase;
    letter-spacing: 0;
  }
  .point-meta dd { margin: 0.08rem 0 0; overflow-wrap: anywhere; font-variant-numeric: tabular-nums; }
  .actions { display: flex; gap: 0.65rem; align-items: center; flex-wrap: wrap; justify-content: flex-end; }
  .secondary-tools { display: grid; gap: 8px; }
  .export-panel { padding: 0.65rem 0.75rem; }
  .export-panel summary { cursor: pointer; color: var(--c-text-muted); font-weight: 650; }
  .export-content { display: flex; gap: 0.55rem; align-items: center; flex-wrap: wrap; margin-top: 0.6rem; }
  .export-panel code {
    overflow-wrap: anywhere;
    font-size: 0.78rem;
    padding: 0.16rem 0.28rem;
    background: var(--c-bg-inset);
    border-radius: 4px;
  }
  .copied { color: var(--c-success); font-size: 0.78rem; }
  .copied.failed { color: var(--c-error); }
  .compare-bar {
    display: flex;
    gap: 8px;
    align-items: center;
    flex-wrap: wrap;
    padding: 8px;
    border: 1px solid var(--c-border-muted);
    border-radius: var(--radius-sm);
    background: var(--c-bg-inset);
    font-size: 0.8rem;
    color: var(--c-text-muted);
  }
  .history-table-panel {
    overflow: hidden;
  }
  .history-heading { display: flex; justify-content: space-between; align-items: center; gap: 12px; padding: 10px; border-bottom: 1px solid var(--c-border-muted); }
  .history-heading h2 { margin: 0; font-size: 0.95rem; }
  .row-count { color: var(--c-text-muted); font-size: 0.76rem; margin: 2px 0 0; }
  .more {
    margin-top: 0.6rem;
  }
  .link { background: none; border: none; padding: 0; font: inherit;
          color: var(--c-accent); cursor: pointer; text-decoration: underline; }
  @media (max-width: 760px) {
    .live-status { flex-wrap: wrap; white-space: normal; }
    .history-heading { align-items: flex-start; flex-direction: column; }
    .context-summary { justify-content: flex-start; padding-bottom: 0; }
    .selected-panel { grid-template-columns: 1fr; align-items: start; }
    .point-meta { grid-template-columns: 1fr; }
    .actions { justify-content: flex-start; }
  }
</style>
