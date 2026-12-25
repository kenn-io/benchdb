<script lang="ts">
  import { PageHeader, SelectDropdown, type SelectDropdownOption } from "@kenn-io/kit-ui";

  import type { Trends } from "../api/benchdb";
  import { createBenchDBClient } from "../api/client";
  import { appURL } from "../base-path";
  import { formatMeasurement, relativeTime } from "../format";
  import { machineColors } from "../machine-colors";
  import { repositoryLabel } from "../repository";
  import { formatCompareQuery, formatSuiteQuery, interceptNavClick, navigate, SUITE_COMMITS, type SuiteQuery } from "../router";
  import { loadMachines, loadSuites, loadTrends, MAX_MACHINES } from "../suite/loader";
  import {
    buildSuite,
    githubLink,
    sortByChange,
    splitTitle,
    suiteEvents,
    type ChangeStatus,
    type SuiteEventChange,
    type SuiteGroup,
    type SuiteMachine,
    type SuiteRow,
  } from "../suite/transform";
  import { resolvedTheme } from "../theme.svelte";
  import SuiteTrend from "./SuiteTrend.svelte";

  let { query, baseUrl = "" }: { query: SuiteQuery; baseUrl?: string } = $props();

  const client = $derived(createBenchDBClient(baseUrl));
  const chosen = $derived(query.name !== "" && query.repository !== "");

  let suites = $state<SuiteGroup[]>([]);
  let allMachines = $state<string[]>([]);
  let trends = $state<Trends[]>([]);
  let loading = $state(true);
  let errorMsg = $state<string | null>(null);
  let attempt = $state(0);

  // Sorting, scaling, and the baseline work on the loaded data.
  const loadKey = $derived(formatSuiteQuery({ ...query, base: "", sort: "name", scale: "own" }));
  let token = 0;
  $effect(() => {
    void loadKey;
    void attempt;
    void load(query);
  });

  async function load(q: SuiteQuery) {
    const mine = ++token;
    loading = true;
    errorMsg = null;
    picked = null;
    pointed = null;
    try {
      if (q.name === "" || q.repository === "") {
        const found = await loadSuites(client, q.repository);
        if (mine === token) suites = found;
      } else {
        const machines = await loadMachines(client, q.repository);
        const shown = (q.machines.length > 0 ? q.machines : machines).slice(0, MAX_MACHINES);
        const loaded = await loadTrends(client, q, shown);
        if (mine === token) [allMachines, trends] = [machines, loaded];
      }
    } catch (err) {
      if (mine === token) errorMsg = err instanceof Error ? err.message : String(err);
    } finally {
      if (mine === token) loading = false;
    }
  }

  let withEnded = $state(false);
  const suite = $derived(buildSuite(query.name, trends, query.base, withEnded));
  const ended = $derived(Math.max(0, ...suite.machines.map((machine) => machine.ended)));
  const colors = $derived(machineColors(suite.machines.map((machine) => machine.name), resolvedTheme()));
  const baseAt = $derived.by(() => {
    const at = query.base === "" ? -1 : suite.commits.findIndex((commit) => commit.sha.startsWith(query.base));
    return at < 0 ? null : at;
  });

  // Both machines keep the first one's order, so equal rows stand side by side.
  const labels = $derived.by(() => {
    const first = suite.machines[0]?.rows ?? [];
    const ordered = (query.sort === "change" ? sortByChange(first) : first).map((row) => row.label);
    const others = suite.machines.slice(1).flatMap((machine) => machine.rows.map((row) => row.label));
    return [...new Set([...ordered, ...others])];
  });
  const rowsByLabel = $derived(
    suite.machines.map((machine) => new Map(machine.rows.map((row) => [row.label, row]))),
  );

  // The commit under the pointer, or the one a click or the slider holds.
  let pointed = $state<number | null>(null);
  let picked = $state<number | null>(null);
  const cursor = $derived(picked ?? pointed);
  const commit = $derived(cursor === null ? null : (suite.commits[cursor] ?? null));
  let subject = $state("");

  function point(at: number, label: string) {
    if (picked !== null) return;
    pointed = at;
    subject = label;
  }
  function pick(at: number, label: string) {
    picked = picked === at && subject === label ? null : at;
    pointed = null;
    subject = label;
  }
  function moveCursor(event: KeyboardEvent) {
    const last = suite.commits.length - 1;
    const from = cursor ?? last;
    const to = {
      ArrowLeft: from - 1, ArrowRight: from + 1, PageDown: from - 10, PageUp: from + 10, Home: 0, End: last,
    }[event.key];
    if (to === undefined) return;
    event.preventDefault();
    picked = Math.max(0, Math.min(last, to));
    if (subject === "") subject = "total";
  }

  interface Reading {
    machine: string;
    value: number;
    unit: string | null;
    resultId: string;
    previousId: string | null;
  }
  const readings = $derived.by((): Reading[] => {
    if (cursor === null) return [];
    return suite.machines.flatMap((machine) => {
      const row = machine.total?.label === subject ? machine.total : machine.rows.find((one) => one.label === subject);
      for (const piece of row?.pieces ?? []) {
        const i = piece.points.findIndex((one) => one.at === cursor);
        if (i < 0) continue;
        const { value, resultId } = piece.points[i]!;
        return [{ machine: machine.name, value, unit: row!.unit, resultId, previousId: piece.points[i - 1]?.resultId ?? null }];
      }
      return [];
    });
  });

  const EVENTS_SHOWN = 12;
  let allEvents = $state(false);

  function change(patch: Partial<SuiteQuery>) {
    navigate(`/suites${formatSuiteQuery({ ...query, ...patch })}`);
  }
  function go(event: MouseEvent, href: string) {
    if (!interceptNavClick(event)) return;
    event.preventDefault();
    navigate(href);
  }

  let nameField = $state("");
  $effect(() => {
    nameField = query.name;
  });
  function submitName(event: SubmitEvent) {
    event.preventDefault();
    if (nameField.trim() !== query.name) change({ name: nameField.trim(), base: "" });
  }

  const shownMachines = $derived(suite.machines.map((machine) => machine.name));
  const machineOptions = $derived.by((): SelectDropdownOption[] =>
    [...new Set([...allMachines, ...shownMachines])].sort().map((name) => ({ value: name, label: name })),
  );
  const secondOptions = $derived<SelectDropdownOption[]>([
    { value: "", label: "No second machine" },
    ...machineOptions.filter((option) => option.value !== shownMachines[0]),
  ]);
  const commitOptions: SelectDropdownOption[] = SUITE_COMMITS.map((count) => ({
    value: String(count), label: `Newest ${count.toLocaleString()} commits`,
  }));

  function percent(value: number): string {
    return `${value > 0 ? "+" : value < 0 ? "−" : ""}${Math.abs(value).toFixed(Math.abs(value) < 10 ? 1 : 0)}%`;
  }
  function plural(count: number, word: string): string {
    return `${count.toLocaleString()} ${word}${count === 1 ? "" : "s"}`;
  }
  function moved(machine: SuiteMachine, status: ChangeStatus): number {
    return machine.rows.filter((row) => row.changeStatus === status).length;
  }
  function count(changes: SuiteEventChange[], status: ChangeStatus): number {
    return changes.filter((one) => one.status === status).length;
  }
</script>

{#snippet commitLink(sha: string)}
  {@const href = githubLink(query.repository, "commit", sha)}
  {#if href === null}<code>{sha.slice(0, 8)}</code>{:else}<a {href} target="_blank" rel="noreferrer"><code>{sha.slice(0, 8)}</code></a>{/if}
{/snippet}

{#snippet commitTitle(title: string)}
  {@const { text, pullRequest } = splitTitle(title)}
  {@const href = pullRequest === null ? null : githubLink(query.repository, "pull", pullRequest)}
  {#if href !== null}<a class="numeric" {href} target="_blank" rel="noreferrer">#{pullRequest}</a>{:else if pullRequest !== null}<span class="numeric">#{pullRequest}</span>{/if}
  {text}
{/snippet}

{#snippet changeValue(row: SuiteRow | undefined)}
  {#if row === undefined || row.changePercent === null}—{:else}
    <span class={row.changeStatus}>{percent(row.changePercent)}</span>
    {#if row.changeStatus !== ""}<span class="sr-only">{row.changeStatus}</span>{/if}
  {/if}
{/snippet}

{#snippet rowCells(row: SuiteRow | undefined, label: string, machine: SuiteMachine, total: boolean)}
  <div class="row" class:total>
    <span class="label">
      {#if row === undefined}{label}{:else}
        {@const href = `/series/${row.pieces.at(-1)!.fingerprint}`}
        <a href={appURL(href)} title={row.name} onclick={(event) => go(event, href)}>{label}</a>
      {/if}
    </span>
    {#if row === undefined}<span></span>{:else}
      <SuiteTrend {row} commits={suite.commits} color={colors.get(machine.name)!} scale={query.scale} height={total ? 190 : 34}
        detailed={total} {cursor} {baseAt} onpoint={(at) => point(at, label)} onpick={(at) => pick(at, label)} />
    {/if}
    <span class="value numeric">{row === undefined ? "—" : formatMeasurement(row.now, row.unit)}</span>
    <span class="value numeric">{@render changeValue(row)}</span>
  </div>
{/snippet}

<main class="page suite-page">
  <PageHeader title={chosen ? query.name : "Suites"}>
    {#snippet before()}
      <p class="eyebrow">{query.repository === "" ? "All projects" : repositoryLabel(query.repository)}</p>
    {/snippet}
  </PageHeader>

  {#if chosen}
    <div class="panel controls">
      <form onsubmit={submitName}>
        <label>Benchmarks <input type="text" bind:value={nameField} spellcheck="false" autocomplete="off" /></label>
      </form>
      <SelectDropdown value={shownMachines[0] ?? ""} options={machineOptions} title="Machine"
        onchange={(name) => change({ machines: [name, ...shownMachines.slice(1).filter((other) => other !== name)] })} />
      {#if machineOptions.length > 1}
        <SelectDropdown value={shownMachines[1] ?? ""} options={secondOptions} title="Second machine"
          onchange={(name) => change({ machines: [shownMachines[0]!, name].filter((one) => one !== "") })} />
      {/if}
      <SelectDropdown value={String(query.commits)} options={commitOptions} title="Range"
        onchange={(value) => change({ commits: Number(value) })} />
      <div class="segmented-control" role="group" aria-label="Sort">
        <button type="button" class:active={query.sort === "name"} aria-pressed={query.sort === "name"} onclick={() => change({ sort: "name" })}>Name</button>
        <button type="button" class:active={query.sort === "change"} aria-pressed={query.sort === "change"} onclick={() => change({ sort: "change" })}>Largest change</button>
      </div>
      <div class="segmented-control" role="group" aria-label="Row scale">
        <button type="button" class:active={query.scale === "own"} aria-pressed={query.scale === "own"} onclick={() => change({ scale: "own" })}>Own scale</button>
        <button type="button" class:active={query.scale === "same"} aria-pressed={query.scale === "same"} onclick={() => change({ scale: "same" })}>Same scale</button>
      </div>
      {#if baseAt !== null}
        <button type="button" class="filter-chip" onclick={() => change({ base: "" })} aria-label="Remove baseline">
          <strong>Baseline</strong> <code>{suite.commits[baseAt]!.sha.slice(0, 8)}</code> ×
        </button>
      {/if}
    </div>
  {/if}

  {#if errorMsg !== null}
    <section class="panel state-panel error-panel" role="alert">
      <h2>Failed to load {chosen ? "the suite" : "suites"}</h2>
      <p>{errorMsg}</p>
      <button type="button" class="button-pill" onclick={() => (attempt += 1)}>Retry</button>
    </section>
  {:else if loading}
    <section class="panel state-panel loading-panel" aria-live="polite"><p>Loading…</p></section>
  {:else if !chosen}
    {#if suites.length === 0}
      <section class="panel state-panel empty-panel">
        <h2>No suites</h2>
        <p>A suite is five or more benchmarks with the same name up to the last <code>-</code>, <code>_</code>, <code>/</code>, <code>.</code> or <code>:</code>.</p>
      </section>
    {:else}
      <div class="panel suites">
        <table class="data-table">
          <thead><tr><th>Suite</th>{#if query.repository === ""}<th>Project</th>{/if}<th>Machines</th><th>Benchmarks</th>{#if suites.some((group) => group.regressed + group.improved > 0)}<th>Status</th>{/if}<th>Newest commit</th></tr></thead>
          <tbody>
            {#each suites as group (group.repository + group.pattern)}
              {@const href = `/suites${formatSuiteQuery({ repository: group.repository, name: group.pattern, machines: group.machines.slice(0, MAX_MACHINES) })}`}
              <tr>
                <td data-label="Suite"><a href={appURL(href)} onclick={(event) => go(event, href)}>{group.pattern}</a></td>
                {#if query.repository === ""}<td data-label="Project">{repositoryLabel(group.repository)}</td>{/if}
                <td data-label="Machines">{group.machines.join(", ")}</td>
                <td data-label="Benchmarks"><span class="numeric">{group.benchmarks}</span></td>
                {#if suites.some((one) => one.regressed + one.improved > 0)}
                  <td data-label="Status">
                    {#if group.regressed > 0}<span class="regressed">{group.regressed} regressed</span>{/if}
                    {#if group.improved > 0}<span class="improved">{group.improved} improved</span>{/if}
                  </td>
                {/if}
                <td data-label="Newest commit"><time datetime={group.latestCommit} title={group.latestCommit}>{relativeTime(group.latestCommit)}</time></td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  {:else if suite.commits.length === 0}
    <section class="panel state-panel empty-panel"><h2>No results match</h2></section>
  {:else}
    <div class="layout">
      <!-- svelte-ignore a11y_no_static_element_interactions -->
      <div class="machines" class:two={suite.machines.length > 1} onpointerleave={() => (pointed = null)}>
        {#each suite.machines as machine, i (machine.name)}
          <section class="panel machine" aria-label={machine.name}>
            <header>
              <h2><span class="swatch" style:background={colors.get(machine.name)}></span>{machine.name}</h2>
              <p class="summary">
                {#if machine.newestAt === null}No results{:else}
                  {@const newest = suite.commits[machine.newestAt]!}
                  Newest result {@render commitLink(newest.sha)}
                  <time datetime={newest.timestamp} title={newest.timestamp}>{relativeTime(newest.timestamp)}</time>
                  · {plural(machine.measuredCommits, "commit")}{machine.olderCommits ? ", older ones left out" : ""}
                  {#if moved(machine, "regressed") > 0}· <span class="regressed">{moved(machine, "regressed")} regressed</span>{/if}
                  {#if moved(machine, "improved") > 0}· <span class="improved">{moved(machine, "improved")} improved</span>{/if}
                {/if}
              </p>
            </header>
            <div class="row head"><span></span><span></span><span class="value" title="Median of the newest 4 results">Now</span><span class="value">Change</span></div>
            {#if suite.machines.some((one) => one.total !== null)}
              {@render rowCells(machine.total ?? undefined, machine.total?.label ?? "total", machine, true)}
            {/if}
            {#each labels as label (label)}{@render rowCells(rowsByLabel[i]!.get(label), label, machine, false)}{/each}
            {#if i === 0 && ended > 0}
              <button type="button" class="button-pill ended" aria-pressed={withEnded} onclick={() => (withEnded = !withEnded)}>
                {withEnded ? "Hide" : "Show"} {plural(ended, "benchmark")} without recent results
              </button>
            {/if}
          </section>
        {/each}
      </div>

      <aside>
        <section class="panel commit" class:held={picked !== null} aria-label="Commit">
          <div class="slider" role="slider" tabindex="0" aria-label="Commit" aria-valuemin={1} aria-valuemax={suite.commits.length}
            aria-valuenow={(cursor ?? suite.commits.length - 1) + 1}
            aria-valuetext={commit === null ? "none" : `${commit.title}, ${commit.sha.slice(0, 8)}`} onkeydown={moveCursor}>
            {#if commit === null}
              <h2>Commit</h2>
              <p class="quiet">Pick one in a chart, or here with the arrow keys.</p>
            {:else}
              <h2>{@render commitTitle(commit.title)}</h2>
              <p class="quiet">{@render commitLink(commit.sha)} <time datetime={commit.timestamp}>{new Date(commit.timestamp).toLocaleString()}</time></p>
              {#each readings as reading (reading.machine)}
                <p>
                  {subject}{suite.machines.length > 1 ? ` on ${reading.machine}` : ""}:
                  <strong class="numeric">{formatMeasurement(reading.value, reading.unit)}</strong>
                  · <a href={appURL(`/results/${reading.resultId}`)} onclick={(event) => go(event, `/results/${reading.resultId}`)}>Result</a>
                  {#if reading.previousId !== null}
                    {@const href = `/compare${formatCompareQuery({ baseline: reading.previousId, contender: reading.resultId, threshold: null, thresholdZ: null })}`}
                    · <a href={appURL(href)} onclick={(event) => go(event, href)}>Compare with the result before</a>
                  {/if}
                </p>
              {:else}
                <p>{subject}: no result</p>
              {/each}
              {#if picked !== null}
                <p class="actions">
                  <button type="button" class="button-pill" onclick={() => change({ base: commit.sha })}>Measure change from here</button>
                  <button type="button" class="button-pill secondary" onclick={() => (picked = null)}>Release</button>
                </p>
              {/if}
            {/if}
          </div>
        </section>

        {#each suite.machines as machine (machine.name)}
          {@const events = suiteEvents(machine)}
          <section class="panel events" aria-label="Changes on {machine.name}">
            <h2>Changes{suite.machines.length > 1 ? ` on ${machine.name}` : ""}</h2>
            {#if events.length === 0}<p class="quiet">None</p>{/if}
            <ol>
              {#each allEvents ? events : events.slice(0, EVENTS_SHOWN) as event (event.at)}
                {@const at = suite.commits[event.at]!}
                {@const before = suite.commits[event.previousAt]!}
                {@const between = event.previousAt < event.at ? githubLink(query.repository, "compare", `${before.sha}...${at.sha}`) : null}
                <li>
                  <p class="title">{@render commitTitle(at.title)}</p>
                  {#if event.total !== null}
                    <p><span class={event.total.status}>total {percent(event.total.changePercent)}</span></p>
                  {/if}
                  {#if event.changes.length > 0}
                    <p>
                      {#if count(event.changes, "regressed") > 0}<span class="regressed">{count(event.changes, "regressed")} regressed</span>{/if}
                      {#if count(event.changes, "improved") > 0}<span class="improved">{count(event.changes, "improved")} improved</span>{/if}
                      <span class="quiet">{event.changes.slice(0, 3).map((one) => `${one.label} ${percent(one.changePercent)}`).join(", ")}</span>
                    </p>
                  {/if}
                  {#if event.newSeries > 0}
                    <p class="new-series">{plural(event.newSeries, "new series").replace(/s$/, "")}: {event.changedContext.join(", ")}</p>
                  {/if}
                  <p class="links">
                    <button type="button" class="link" onclick={() => pick(event.at, event.total !== null || event.changes.length === 0 ? (machine.total?.label ?? "total") : event.changes[0]!.label)}>Show</button>
                    {#if between !== null}<a href={between} target="_blank" rel="noreferrer">Commits since the last result</a>{/if}
                  </p>
                </li>
              {/each}
            </ol>
            {#if events.length > EVENTS_SHOWN}
              <button type="button" class="button-pill" onclick={() => (allEvents = !allEvents)}>{allEvents ? "Show fewer" : `Show all ${events.length}`}</button>
            {/if}
          </section>
        {/each}
      </aside>
    </div>
  {/if}
</main>

<style>
  .suite-page { gap: 12px; }
  .controls { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; padding: 10px 12px; }
  .controls form { flex: 0 1 280px; }
  .controls label { display: flex; align-items: center; gap: 6px; color: var(--c-text-muted); font-size: 0.74rem; font-weight: 700; }
  .controls input {
    flex: 1; min-width: 0; height: 30px; padding: 0 9px; border: 1px solid var(--c-control-border); border-radius: var(--radius-sm);
    background: var(--c-surface); color: var(--c-text);
  }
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
  .suites { padding: 0; overflow: hidden; }
  .layout { display: grid; grid-template-columns: minmax(0, 1fr) 320px; gap: 12px; align-items: start; }
  .machines { display: grid; gap: 12px; min-width: 0; }
  .machines.two { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .machine { min-width: 0; padding: 12px; }
  h2 { margin: 0; font-size: 0.95rem; line-height: 1.3; overflow-wrap: anywhere; }
  .swatch { display: inline-block; width: 10px; height: 10px; margin-right: 6px; border-radius: 2px; }
  .summary, aside p { margin: 4px 0 0; }
  .summary { min-height: 2.9em; color: var(--c-text-muted); }
  .row {
    display: grid; grid-template-columns: minmax(38px, max-content) minmax(0, 1fr) 68px 52px; gap: 8px; align-items: center;
    border-top: 1px solid var(--c-border-muted);
  }
  .machine .row { grid-template-columns: 52px minmax(0, 1fr) 68px 52px; }
  .row:hover { background: var(--c-row-hover); }
  .row.head, .row.total { border-top: 0; }
  .row.head { color: var(--c-text-muted); font-size: 0.68rem; font-weight: 750; letter-spacing: 0.04em; text-transform: uppercase; }
  .row.head:hover { background: none; }
  .row.total .value { font-weight: 700; }
  .label { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 0.8rem; }
  .label a { color: inherit; text-decoration: none; }
  .label a:hover { color: var(--c-accent); text-decoration: underline; }
  .value { text-align: right; font-size: 0.8rem; white-space: nowrap; }
  .row.head .value { font-size: inherit; }
  .improved { color: var(--c-success); }
  .regressed { color: var(--c-error); }
  .quiet { color: var(--c-text-muted); }
  aside { display: grid; gap: 12px; min-width: 0; }
  aside .panel { padding: 12px; }
  .commit { position: sticky; top: 0; z-index: 1; }
  .slider { min-height: 118px; border-radius: var(--radius-sm); }
  .slider:focus-visible { outline: 2px solid var(--c-accent); outline-offset: 4px; }
  .actions { display: flex; gap: 6px; }
  .ended { margin-top: 10px; }
  ol { margin: 6px 0; padding: 0; list-style: none; }
  li { padding: 8px 0; border-top: 1px solid var(--c-border-muted); }
  li:first-child { border-top: 0; }
  li p { margin: 2px 0 0; }
  .title { overflow-wrap: anywhere; }
  .new-series { color: var(--c-warn-text); overflow-wrap: anywhere; }
  .links { display: flex; gap: 10px; }
  .link { padding: 0; border: 0; background: none; color: var(--c-accent); cursor: pointer; text-decoration: underline; }
  @media (max-width: 1280px) {
    .machines.two { grid-template-columns: minmax(0, 1fr); }
  }
  @media (max-width: 1000px) {
    .layout { grid-template-columns: minmax(0, 1fr); }
    .commit { position: static; }
    /* The commit that a tap on a chart holds has to show beside that chart. */
    .commit.held { position: fixed; z-index: 5; inset: auto 8px 8px; box-shadow: 0 4px 18px rgba(16, 24, 40, 0.22); }
    .slider { min-height: 0; }
  }
</style>
