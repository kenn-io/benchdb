<script lang="ts">
  import { untrack } from "svelte";

  import type { DashboardSection, Release, Trends } from "../api/benchdb";
  import { appURL } from "../base-path";
  import { percent, plural, type Cursor, type Reading } from "../dashboard/cursor";
  import { loadSection, type Client } from "../dashboard/loader";
  import {
    buildSection,
    githubLink,
    ratioSpan,
    releaseMarks,
    resultAt,
    sectionEvents,
    sortByChange,
    type ChangeStatus,
    type SectionEventChange,
    type SectionMachine,
    type SectionRow,
  } from "../dashboard/transform";
  import { formatMeasurement, relativeTime } from "../format";
  import { machineColors } from "../machine-colors";
  import { interceptNavClick, navigate, type DashboardView } from "../router";
  import { resolvedTheme } from "../theme.svelte";
  import CommitName from "./CommitName.svelte";
  import CommitTitle from "./CommitTitle.svelte";
  import DashboardChart from "./DashboardChart.svelte";

  let {
    client,
    repository,
    section,
    machines,
    labelOf,
    commits,
    releases,
    view,
    cursor,
    onpoint,
    onpick,
  }: {
    client: Client;
    repository: string;
    section: DashboardSection;
    machines: string[];
    /** What the page calls a machine. */
    labelOf: (machine: string) => string;
    commits: number;
    /** What the charts mark. */
    releases: Release[];
    view: DashboardView;
    cursor: Cursor | null;
    onpoint: (cursor: Cursor) => void;
    onpick: (cursor: Cursor) => void;
  } = $props();

  let trends = $state.raw<Trends[]>([]);
  let loading = $state(true);
  let errorMsg = $state<string | null>(null);
  let attempt = $state(0);
  let withEnded = $state(false);

  // Sorting, the y axis, and the baseline work on the loaded data.
  const wanted = $derived(JSON.stringify([repository, section, machines, commits]));
  let token = 0;
  $effect(() => {
    void wanted;
    void attempt;
    untrack(() => void load());
  });
  async function load() {
    const mine = ++token;
    loading = true;
    errorMsg = null;
    try {
      const loaded = await loadSection(client, repository, section, machines, commits);
      if (mine === token) trends = loaded;
    } catch (err) {
      if (mine === token) errorMsg = err instanceof Error ? err.message : String(err);
    } finally {
      if (mine === token) loading = false;
    }
  }

  const data = $derived(buildSection(section, trends, view.base, withEnded));
  const shown = $derived(data.machines.filter((machine) => machine.newestAt !== null));
  const without = $derived(data.machines.filter((machine) => machine.newestAt === null).map((machine) => labelOf(machine.name)));
  const ended = $derived(Math.max(0, ...data.machines.map((machine) => machine.ended)));
  const colors = $derived(machineColors(machines, resolvedTheme()));
  const span = $derived(view.range === "same" ? ratioSpan(shown.flatMap((machine) => machine.rows)) : null);
  const at = $derived.by(() => {
    const found = cursor === null ? -1 : data.commits.findIndex((commit) => commit.sha === cursor.sha);
    return found < 0 ? null : found;
  });

  const marks = $derived(new Map(shown.map((machine) => [machine.name, releaseMarks(releases, data.commits, machine)])));
  const rowsByKey = $derived(shown.map((machine) => new Map(machine.rows.map((row) => [row.key, row]))));
  // Both machines keep the first one's order, so equal benchmarks share a card.
  const cards = $derived.by(() => {
    const first = shown[0]?.rows ?? [];
    const ordered = [...(view.sort === "change" ? sortByChange(first) : first), ...shown.slice(1).flatMap((machine) => machine.rows)];
    return [...new Map(ordered.map((row) => [row.key, row.label]))];
  });
  const hasTotal = $derived(shown.some((machine) => machine.total !== null));

  function cursorAt(where: number, { key, label }: { key: string; label: string }): Cursor {
    const read = (sha: string): Reading[] => {
      const position = data.commits.findIndex((commit) => commit.sha === sha);
      return shown.flatMap((machine) => {
        const row = machine.total?.key === key ? machine.total : machine.rows.find((one) => one.key === key);
        const found = row && resultAt(row, position);
        if (!found) return [];
        const { point: { value, resultId }, previous } = found;
        return [{ machine: machine.name, value, unit: row.unit, resultId, previousId: previous?.resultId ?? null }];
      });
    };
    const marksAt = (sha: string) => shown.map((machine) => ({
      machine: labelOf(machine.name), mark: marks.get(machine.name)!.find((one) => data.commits[one.at]!.sha === sha) ?? null,
    }));
    return { section: section.title, key, label, sha: data.commits[where]!.sha, commits: () => data.commits, read, marks: marksAt };
  }

  /** The value at the cursor, or without one the newest level. This section can lack the cursor's commit. */
  function valueOf(row: SectionRow): string {
    if (cursor === null) return formatMeasurement(row.now, row.unit);
    return formatMeasurement((at === null ? null : resultAt(row, at)?.point.value) ?? null, row.unit);
  }
  function count(changes: SectionEventChange[], status: ChangeStatus): number {
    return changes.filter((one) => one.status === status).length;
  }
  function moved(machine: SectionMachine, status: ChangeStatus): number {
    return machine.rows.filter((row) => row.changeStatus === status).length;
  }
  function go(event: MouseEvent, href: string) {
    if (!interceptNavClick(event)) return;
    event.preventDefault();
    navigate(href);
  }
</script>

{#snippet chart(row: SectionRow, machine: SectionMachine, height: number)}
  <div class="reading">
    {#if shown.length > 1}<span class="machine"><span class="swatch" style:background={colors.get(machine.name)}></span>{labelOf(machine.name)}</span>{/if}
    <span class="value numeric" class:at-cursor={cursor !== null}>{valueOf(row)}</span>
    {#if cursor === null && row.changePercent !== null}
      <span class="change numeric {row.changeStatus}">{percent(row.changePercent)}{#if row.changeStatus !== ""}<span class="sr-only"> {row.changeStatus}</span>{/if}</span>
    {/if}
  </div>
  <DashboardChart {row} commits={data.commits} color={colors.get(machine.name)!} {height} span={row === machine.total ? null : span}
    cursor={at} baseAt={data.baseAt} releases={marks.get(machine.name)!} onpoint={(where) => onpoint(cursorAt(where, row))} onpick={(where) => onpick(cursorAt(where, row))} />
{/snippet}

{#snippet link(row: SectionRow, label: string)}
  {@const href = `/series/${row.pieces.at(-1)!.fingerprint}`}
  <a href={appURL(href)} title={row.name} onclick={(event) => go(event, href)}>{label}</a>
{/snippet}

<section class="dashboard-section" aria-label={section.title} aria-busy={loading}>
  <header>
    <h2>{section.title}</h2>
    {#each shown as machine (machine.name)}
      {@const newest = data.commits[machine.newestAt!]!}
      <p class="summary">
        <span class="swatch" style:background={colors.get(machine.name)}></span>{labelOf(machine.name)}
        · newest result <time datetime={newest.timestamp} title={newest.timestamp}>{relativeTime(newest.timestamp)}</time>
        · {plural(machine.measured.length, "commit")}{machine.olderCommits ? ", older ones left out" : ""}
        {#if moved(machine, "regressed") > 0}· <span class="regressed">{moved(machine, "regressed")} regressed</span>{/if}
        {#if moved(machine, "improved") > 0}· <span class="improved">{moved(machine, "improved")} improved</span>{/if}
      </p>
    {/each}
    {#if shown.length > 0 && view.base !== "" && data.baseAt === null}<p class="summary">Baseline is not in this range</p>{/if}
    {#if shown.length > 0 && without.length > 0}<p class="summary">No results on {without.join(", ")}</p>{/if}
  </header>

  {#if errorMsg !== null}
    <div class="panel state-panel error-panel" role="alert">
      <p>{errorMsg}</p>
      <button type="button" class="button-pill" onclick={() => (attempt += 1)}>Retry</button>
    </div>
  {:else if loading && trends.length === 0}
    <div class="panel state-panel loading-panel" aria-live="polite"><p>Loading…</p></div>
  {:else if shown.length === 0}
    <div class="panel state-panel empty-panel"><p>No results on {machines.map(labelOf).join(" or ")}</p></div>
  {:else}
    <div class="lead" class:without-total={!hasTotal}>
      {#if hasTotal}
        <article class="panel card total">
          {#each shown as machine (machine.name)}
            {#if machine.total !== null}
              <div>
                <h3>{@render link(machine.total, machine.total.label)}</h3>
                {@render chart(machine.total, machine, 240)}
              </div>
            {/if}
          {/each}
        </article>
      {/if}
      {#each shown as machine (machine.name)}
        {@const events = sectionEvents(machine)}
        <div class="panel events" role="region" aria-label="Changes on {labelOf(machine.name)}">
          <h3>Changes{shown.length > 1 ? ` on ${labelOf(machine.name)}` : ""}</h3>
          {#if events.length === 0}<p class="quiet">None</p>{/if}
          <ol>
            {#each events as event (`${event.previousAt} ${event.at}`)}
              {@const commit = data.commits[event.at]!}
              {@const before = data.commits[event.previousAt]!}
              {@const range = event.previousAt < event.at ? githubLink(repository, "compare", `${before.sha}...${commit.sha}`) : null}
              {@const hasStep = event.total !== null || event.changes.length > 0}
              {@const about = event.total !== null || event.changes.length === 0 ? (machine.total ?? machine.rows[0]!) : event.changes[0]!}
              <li>
                <p class="title">
                  {#if event.candidates === 1}
                    <CommitTitle {repository} title={commit.title} />
                  {:else if hasStep}
                    Between <CommitName {repository} commit={before} /> and <CommitName {repository} {commit} />
                  {:else}
                    From <CommitName {repository} {commit} /> on
                  {/if}
                </p>
                <p>
                  {#if event.total !== null}<span class={event.total.status}>total {percent(event.total.changePercent)}</span>{/if}
                  {#if count(event.changes, "regressed") > 0}<span class="regressed">{count(event.changes, "regressed")} regressed</span>{/if}
                  {#if count(event.changes, "improved") > 0}<span class="improved">{count(event.changes, "improved")} improved</span>{/if}
                  <span class="quiet">{event.changes.slice(0, 3).map((one) => `${one.label} ${percent(one.changePercent)}`).join(", ")}</span>
                </p>
                {#if event.newSeries > 0}<p class="new-series">New history: {event.changedContext.join(", ")}</p>{/if}
                <p class="links">
                  <button type="button" class="link" onclick={() => onpick(cursorAt(event.at, about))}>Show</button>
                  {#if hasStep && event.candidates !== 1 && range !== null}
                    <a href={range} target="_blank" rel="noreferrer">{event.candidates === null ? "Commits in this range" : plural(event.candidates, "commit")}</a>
                  {:else if hasStep && event.candidates !== null && event.candidates > 1}
                    <span class="quiet">{plural(event.candidates, "commit")}</span>
                  {/if}
                </p>
              </li>
            {/each}
          </ol>
        </div>
      {/each}
    </div>

    <div class="cards" class:two={shown.length > 1}>
      {#each cards as [key, label] (key)}
        {@const rows = rowsByKey.map((byKey) => byKey.get(key))}
        <article class="panel card" aria-label={label}>
          <h3>{@render link(rows.find((row) => row !== undefined)!, label)}</h3>
          <div class="charts">
            {#each shown as machine, i (machine.name)}
              <div>{#if rows[i] !== undefined}{@render chart(rows[i], machine, 140)}{:else}<p class="quiet">No results on {labelOf(machine.name)}</p>{/if}</div>
            {/each}
          </div>
        </article>
      {/each}
    </div>
    {#if ended > 0}
      <button type="button" class="button-pill ended" aria-pressed={withEnded} onclick={() => (withEnded = !withEnded)}>
        {withEnded ? "Hide" : "Show"} {plural(ended, "benchmark")} without recent results
      </button>
    {/if}
  {/if}
</section>

<style>
  .dashboard-section { display: grid; gap: 10px; scroll-margin-top: 64px; }
  header { display: flex; flex-wrap: wrap; align-items: baseline; gap: 2px 14px; margin-top: 10px; }
  h2 { margin: 0; font-size: 1.1rem; }
  h3 { margin: 0; font-size: 0.85rem; font-weight: 650; overflow-wrap: anywhere; }
  h3 a { color: inherit; text-decoration: none; }
  h3 a:hover { color: var(--c-accent); text-decoration: underline; }
  .summary { margin: 0; color: var(--c-text-muted); font-size: 0.8rem; }
  .swatch { display: inline-block; width: 9px; height: 9px; margin-right: 5px; border-radius: 2px; }
  .lead { display: grid; grid-template-columns: minmax(0, 1fr) 320px; gap: 10px; }
  .lead.without-total { grid-template-columns: minmax(0, 1fr); }
  .card { min-width: 0; padding: 10px 12px 6px; }
  .total { display: grid; gap: 12px; }
  .total h3 { font-size: 0.95rem; }
  .cards { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(100%, 300px), 1fr)); gap: 10px; }
  .cards.two { grid-template-columns: repeat(auto-fill, minmax(min(100%, 560px), 1fr)); }
  .cards.two .charts { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
  .reading { display: flex; flex-wrap: wrap; align-items: baseline; gap: 0 8px; min-height: 1.6em; font-size: 0.8rem; }
  .machine { color: var(--c-text-muted); }
  .value { font-weight: 650; }
  .value.at-cursor { color: var(--c-accent); }
  .change { color: var(--c-text-muted); }
  .improved, .change.improved { color: var(--c-success); }
  .regressed, .change.regressed { color: var(--c-error); }
  .quiet { color: var(--c-text-muted); }
  .events { min-width: 0; max-height: 300px; padding: 10px 12px; overflow-y: auto; font-size: 0.82rem; }
  .events p { margin: 2px 0 0; }
  ol { margin: 4px 0 0; padding: 0; list-style: none; }
  li { padding: 7px 0; border-top: 1px solid var(--c-border-muted); }
  li:first-child { border-top: 0; }
  .title { overflow-wrap: anywhere; }
  .new-series { color: var(--c-warn-text); overflow-wrap: anywhere; }
  .links { display: flex; gap: 10px; }
  .link { padding: 0; border: 0; background: none; color: var(--c-accent); font: inherit; cursor: pointer; text-decoration: underline; }
  .ended { justify-self: start; }
  @media (max-width: 1000px) {
    .lead { grid-template-columns: minmax(0, 1fr); }
  }
  @media (max-width: 640px) {
    .cards.two .charts { grid-template-columns: minmax(0, 1fr); }
  }
</style>
