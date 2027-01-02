<script lang="ts">
  import { tick, untrack } from "svelte";
  import { PageHeader, SelectDropdown, type SelectDropdownOption } from "@kenn-io/kit-ui";

  import type { Dashboard, DashboardSection as DashboardSectionDefinition, Release } from "../api/benchdb";
  import { createBenchDBClient } from "../api/client";
  import { appURL } from "../base-path";
  import type { Cursor } from "../dashboard/cursor";
  import { DEFAULT_COMMITS, loadDashboard, loadMachines, loadReleases, loadSection, loadTable, MAX_MACHINES } from "../dashboard/loader";
  import { githubLink, releaseNotes } from "../dashboard/transform";
  import { formatMeasurement } from "../format";
  import { repositoryLabel } from "../repository";
  import {
    DASHBOARD_COMMITS, dashboardHref, formatCompareQuery, interceptNavClick, navigate, type DashboardRoute, type DashboardView,
  } from "../router";
  import CommitTitle from "./CommitTitle.svelte";
  import DashboardSection from "./DashboardSection.svelte";
  import DashboardTable from "./DashboardTable.svelte";

  let { route, baseUrl = "" }: { route: DashboardRoute; baseUrl?: string } = $props();

  const client = $derived(createBenchDBClient(baseUrl));
  const view = $derived(route.view);

  let dashboard = $state.raw<Dashboard | null>(null);
  let offered = $state.raw<string[]>([]);
  let releases = $state.raw<Release[]>([]);
  let errorMsg = $state<string | null>(null);
  let attempt = $state(0);

  const subject = $derived(JSON.stringify([route.dashboard, route.group]));
  let token = 0;
  $effect(() => {
    void subject;
    void attempt;
    // The rest of the route only changes how loaded sections look.
    untrack(() => void load(route));
  });

  async function load({ dashboard: name, group }: DashboardRoute) {
    const mine = ++token;
    errorMsg = null;
    dashboard = null;
    releases = [];
    cursor = null;
    held = false;
    try {
      const loaded = name !== null
        ? await loadDashboard(client, name)
        : { name: "", title: group!.benchmarks.join(", "), repository: group!.repository, sections: [{ title: "Benchmarks", benchmarks: group!.benchmarks }] };
      const machines = loaded.machines?.length ? loaded.machines : loaded.sections.every(comparesMachines) ? [] : await withResults(loaded);
      if (mine !== token) return;
      [dashboard, offered] = [loaded, machines];
      if (loaded.sections.every((section) => section.table !== undefined)) return;
      // The charts do not wait for the marks, and are complete without them.
      const found = await loadReleases(client, loaded.repository).catch(() => []);
      if (mine === token) releases = found;
    } catch (err) {
      if (mine === token) errorMsg = err instanceof Error ? err.message : String(err);
    }
  }

  /** A table with machines on one side compares all of them, whatever the page has selected. */
  const comparesMachines = ({ table }: DashboardSectionDefinition) => table?.rows === "machine" || table?.columns === "machine";

  /** Without machines in the definition, the first one that has results comes first. */
  async function withResults(loaded: Dashboard): Promise<string[]> {
    const machines = await loadMachines(client, loaded.repository);
    for (const machine of view.machines.length > 0 ? [] : machines) {
      // A section that fails here shows its error and a way to try again on the page.
      const sections = await Promise.allSettled(loaded.sections.filter((section) => !comparesMachines(section)).map(async (section) =>
        section.table !== undefined
          ? (await loadTable(client, loaded.repository, section, [machine])).parts.length > 0
          : (await loadSection(client, loaded.repository, section, [machine], 1))[0]!.series.length > 0));
      if (sections.some((one) => one.status === "rejected" || one.value)) return [machine, ...machines.filter((other) => other !== machine)];
    }
    return machines;
  }

  const machines = $derived((view.machines.length > 0 ? view.machines : offered.slice(0, 1)).slice(0, MAX_MACHINES));
  const hasCharts = $derived(dashboard?.sections.some((section) => section.table === undefined) ?? false);
  const hasTables = $derived(dashboard?.sections.some((section) => section.table !== undefined) ?? false);
  const usesMachine = $derived(dashboard?.sections.some((section) => !comparesMachines(section)) ?? false);
  const commits = $derived(view.commits ?? dashboard?.commits ?? DEFAULT_COMMITS);

  // The commit under the pointer, or the one that a click holds in every chart.
  let cursor = $state.raw<Cursor | null>(null);
  let held = $state(false);
  let slider = $state<HTMLElement>();
  const sectionCommits = $derived(cursor?.commits() ?? []);
  const at = $derived(sectionCommits.findIndex((one) => one.sha === cursor!.sha));
  // Null too when the section no longer shows the held commit.
  const commit = $derived(sectionCommits[at] ?? null);
  const readings = $derived(commit === null ? [] : cursor!.read(commit.sha));
  const notes = $derived(commit === null ? [] : releaseNotes(cursor!.marks(commit.sha)));

  function point(next: Cursor) {
    if (held && commit !== null) return;
    held = false;
    cursor = next;
  }
  function pick(next: Cursor) {
    held = !(held && cursor?.section === next.section && cursor.key === next.key && cursor.sha === next.sha);
    cursor = next;
    // The arrow keys go on from the commit that a click holds.
    if (held) void tick().then(() => slider?.focus({ preventScroll: true }));
  }
  function release() {
    held = false;
    cursor = null;
  }
  function moveCursor(event: KeyboardEvent) {
    if (cursor === null) return;
    const last = sectionCommits.length - 1;
    const to = { ArrowLeft: at - 1, ArrowRight: at + 1, PageDown: at - 10, PageUp: at + 10, Home: 0, End: last }[event.key];
    if (event.key === "Escape") release();
    if (to === undefined) return;
    event.preventDefault();
    cursor = { ...cursor, sha: sectionCommits[Math.max(0, Math.min(last, to))]!.sha };
  }

  function change(patch: Partial<DashboardView>) {
    navigate(dashboardHref(route, { ...view, ...patch }));
  }
  function go(event: MouseEvent, href: string) {
    if (!interceptNavClick(event)) return;
    event.preventDefault();
    navigate(href);
  }

  const labels = $derived(dashboard?.machine_labels ?? {});
  // The definition gives each machine that it lists its own name. The address can add another machine.
  const labelOf = $derived((machine: string) =>
    labels[machine] ?? (Object.values(labels).includes(machine) ? `${machine} (unlisted)` : machine || "Unnamed machine"));
  const machineOptions = $derived<SelectDropdownOption[]>(
    [...new Set([...offered, ...machines])].map((name) => ({ value: name, label: labelOf(name) })),
  );
  const secondOptions = $derived<SelectDropdownOption[]>([
    { value: "", label: "No second machine" },
    ...machineOptions.filter((option) => option.value !== machines[0]),
  ]);
  const commitOptions = $derived<SelectDropdownOption[]>(
    [...new Set([...DASHBOARD_COMMITS, commits])].sort((a, b) => a - b)
      // A table has its own number of commits.
      .map((count) => ({ value: String(count), label: `${hasTables ? "Charts: newest" : "Newest"} ${count.toLocaleString()} commits` })),
  );
  let sections = $state<HTMLElement>();
</script>

<main class="page dashboard-page">
  <PageHeader title={dashboard?.title ?? route.dashboard ?? route.group!.benchmarks.join(", ")}>
    {#snippet before()}
      <p class="eyebrow">{dashboard === null ? "Dashboard" : repositoryLabel(dashboard.repository)}</p>
    {/snippet}
  </PageHeader>
  {#if dashboard?.description}<p class="description">{dashboard.description}</p>{/if}

  {#if errorMsg !== null}
    <section class="panel state-panel error-panel" role="alert">
      <h2>Failed to load the dashboard</h2>
      <p>{errorMsg}</p>
      <button type="button" class="button-pill" onclick={() => (attempt += 1)}>Retry</button>
    </section>
  {:else if dashboard === null}
    <section class="panel state-panel loading-panel" aria-live="polite"><p>Loading…</p></section>
  {:else if machines.length === 0 && !dashboard.sections.some(comparesMachines)}
    <section class="panel state-panel empty-panel"><h2>No results in {repositoryLabel(dashboard.repository)}</h2></section>
  {:else}
    {#if dashboard.sections.length > 1 || usesMachine || hasCharts}<div class="panel controls">
      {#if dashboard.sections.length > 1}
        <nav aria-label="Sections">
          {#each dashboard.sections as section, i (section.title)}
            <button type="button" class="link" onclick={() => sections?.children[i]?.scrollIntoView({ behavior: "smooth" })}>{section.title}</button>
          {/each}
        </nav>
      {/if}
      {#if usesMachine && machines.length > 0}
        <SelectDropdown value={machines[0]!} options={machineOptions} title="Machine"
          onchange={(name) => change({ machines: [name, ...machines.slice(1).filter((other) => other !== name)] })} />
        {#if machineOptions.length > 1}
          <SelectDropdown value={machines[1] ?? ""} options={secondOptions} title="Second machine"
            onchange={(name) => change({ machines: [machines[0]!, name].filter((one) => one !== "") })} />
        {/if}
      {/if}
      {#if hasCharts}
        <SelectDropdown value={String(commits)} options={commitOptions} title="Range" onchange={(value) => change({ commits: Number(value) })} />
        <div class="segmented-control" role="group" aria-label="Sort">
          <button type="button" class:active={view.sort === "name"} aria-pressed={view.sort === "name"} onclick={() => change({ sort: "name" })}>Name</button>
          <button type="button" class:active={view.sort === "change"} aria-pressed={view.sort === "change"} onclick={() => change({ sort: "change" })}>Largest change</button>
        </div>
        <div class="segmented-control" role="group" aria-label="Y axis">
          <button type="button" class:active={view.range === "own"} aria-pressed={view.range === "own"} onclick={() => change({ range: "own" })}>Fit each chart</button>
          <button type="button" class:active={view.range === "same"} aria-pressed={view.range === "same"} onclick={() => change({ range: "same" })}>Same range</button>
        </div>
        {#if releases.length > 0}
          <div class="segmented-control">
            <button type="button" class:active={view.releases} aria-pressed={view.releases} onclick={() => change({ releases: !view.releases })}>Releases</button>
          </div>
        {/if}
        {#if view.base !== ""}
          <button type="button" class="filter-chip" onclick={() => change({ base: "" })} aria-label="Remove baseline">
            <strong>Baseline</strong> <code>{view.base.slice(0, 8)}</code> ×
          </button>
        {/if}
      {/if}
    </div>{/if}

    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div class="sections" bind:this={sections} onpointerleave={() => !held && (cursor = null)}>
      {#each dashboard.sections as section (section.title)}
        {#if comparesMachines(section)}
          <DashboardTable {client} repository={dashboard.repository} {section} machines={dashboard.machines ?? []} {labelOf} />
        {:else if machines.length === 0}
          <section class="without-machine" aria-label={section.title}><h2>{section.title}</h2><div class="panel state-panel empty-panel"><p>No results</p></div></section>
        {:else if section.table !== undefined}
          <DashboardTable {client} repository={dashboard.repository} {section} {machines} {labelOf} />
        {:else}
          <DashboardSection {client} repository={dashboard.repository} {section} {machines} {labelOf} {commits} releases={view.releases ? releases : []} {view} cursor={commit === null ? null : cursor} onpoint={point} onpick={pick} />
        {/if}
      {/each}
    </div>

    {#if commit !== null && cursor !== null}
      <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
      <div class="panel commit" class:held role="region" aria-label="Commit">
        <div class="slider" bind:this={slider} role="slider" tabindex="0" aria-label="Commit" aria-valuemin={1} aria-valuemax={sectionCommits.length}
          aria-valuenow={at + 1} aria-valuetext={[commit.title, commit.sha.slice(0, 8), ...notes].join(", ")} onkeydown={moveCursor}>
          <strong class="title"><CommitTitle repository={dashboard.repository} title={commit.title} /></strong>
          <span class="quiet">
            {#if githubLink(dashboard.repository, "commit", commit.sha) !== null}
              <a href={githubLink(dashboard.repository, "commit", commit.sha)} target="_blank" rel="noreferrer"><code>{commit.sha.slice(0, 8)}</code></a>
            {:else}<code>{commit.sha.slice(0, 8)}</code>{/if}
            <time datetime={commit.timestamp}>{new Date(commit.timestamp).toLocaleString()}</time>
          </span>
          {#each notes as note (note)}<span class="quiet">{note}</span>{/each}
        </div>
        {#each readings as reading (reading.machine)}
          <span>
            {cursor.label}{machines.length > 1 ? ` on ${labelOf(reading.machine)}` : ""}
            <strong class="numeric">{formatMeasurement(reading.value, reading.unit)}</strong>
            {#if held}
              · <a href={appURL(`/results/${reading.resultId}`)} onclick={(event) => go(event, `/results/${reading.resultId}`)}>Result</a>
              {#if reading.previousId !== null}
                {@const href = `/compare${formatCompareQuery({ baseline: reading.previousId, contender: reading.resultId, threshold: null, thresholdZ: null })}`}
                · <a href={appURL(href)} onclick={(event) => go(event, href)}>Compare with the result before</a>
              {/if}
            {/if}
          </span>
        {:else}<span class="quiet">{cursor.label}: no result</span>{/each}
        {#if held}
          <button type="button" class="button-pill" onclick={() => change({ base: commit.sha })}>Measure change from here</button>
          <button type="button" class="button-pill secondary" onclick={release}>Close</button>
        {/if}
      </div>
    {/if}
  {/if}
</main>

<style>
  .without-machine h2 { margin: 10px 0; font-size: 1.1rem; }
  .dashboard-page { gap: 12px; }
  .description { max-width: 80ch; margin: -4px 0 0; color: var(--c-text-muted); }
  .controls { position: sticky; top: 0; z-index: 4; display: flex; flex-wrap: wrap; align-items: center; gap: 8px; padding: 8px 12px; }
  nav { display: flex; flex-wrap: wrap; gap: 4px 14px; margin-right: auto; }
  .link { padding: 0; border: 0; background: none; color: var(--c-accent); font: inherit; font-size: 0.85rem; cursor: pointer; }
  .link:hover { text-decoration: underline; }
  .filter-chip {
    height: 28px; padding: 0 8px; border: 1px solid var(--c-accent); border-radius: var(--radius-sm);
    background: var(--c-accent-soft); color: var(--c-text); cursor: pointer;
  }
  .segmented-control {
    display: inline-flex; gap: 4px; padding: 2px; border: 1px solid var(--c-border-muted); border-radius: var(--radius-md); background: var(--c-bg-inset);
  }
  .segmented-control button {
    min-height: 26px; padding: 0 9px; border: 0; border-radius: var(--radius-sm); background: transparent; color: var(--c-text-muted); cursor: pointer;
  }
  .segmented-control button:hover { background: var(--c-surface-hover); color: var(--c-text); }
  .segmented-control button.active { background: var(--c-accent); color: var(--c-on-accent); }
  .sections { display: grid; gap: 18px; min-width: 0; }
  .commit {
    position: sticky; bottom: 8px; z-index: 5; display: flex; flex-wrap: wrap; align-items: center; gap: 4px 18px;
    padding: 8px 12px; box-shadow: 0 4px 18px rgba(16, 24, 40, 0.18); font-size: 0.85rem; pointer-events: none;
  }
  .commit.held { border-color: var(--c-accent); pointer-events: auto; }
  .slider { display: flex; flex-wrap: wrap; gap: 0 12px; min-width: 0; border-radius: var(--radius-sm); }
  .slider:focus-visible { outline: 2px solid var(--c-accent); outline-offset: 3px; }
  .title { font-weight: 650; overflow-wrap: anywhere; }
  .quiet { color: var(--c-text-muted); }
  @media (max-width: 1000px) {
    .controls { position: static; }
  }
</style>
