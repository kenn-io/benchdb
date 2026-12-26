<script lang="ts">
  import { PageHeader } from "@kenn-io/kit-ui";

  import type { Dashboard } from "../api/benchdb";
  import { createBenchDBClient } from "../api/client";
  import { appURL } from "../base-path";
  import { loadDashboards, loadGroups } from "../dashboard/loader";
  import type { BenchmarkGroup } from "../dashboard/transform";
  import { relativeTime } from "../format";
  import { repositoryLabel } from "../repository";
  import { dashboardHref, interceptNavClick, navigate } from "../router";

  let { repository, baseUrl = "" }: { repository: string; baseUrl?: string } = $props();

  const client = $derived(createBenchDBClient(baseUrl));
  let dashboards = $state.raw<Dashboard[] | null>(null);
  let groups = $state.raw<BenchmarkGroup[] | null>(null);
  let errorMsg = $state<string | null>(null);
  let attempt = $state(0);

  let token = 0;
  $effect(() => {
    void attempt;
    void load(repository);
  });
  async function load(project: string) {
    const mine = ++token;
    errorMsg = null;
    [dashboards, groups] = [null, null];
    try {
      const all = await loadDashboards(client);
      if (mine === token) dashboards = all.filter((one) => project === "" || one.repository === project);
      const found = await loadGroups(client, project);
      if (mine === token) groups = found;
    } catch (err) {
      if (mine === token) errorMsg = err instanceof Error ? err.message : String(err);
    }
  }
  const GUIDE = "https://benchdb.io/docs/dashboards/";

  function go(event: MouseEvent, href: string) {
    if (!interceptNavClick(event)) return;
    event.preventDefault();
    navigate(href);
  }
</script>

<main class="page">
  <PageHeader title="Dashboards">
    {#snippet before()}<p class="eyebrow">{repository === "" ? "All projects" : repositoryLabel(repository)}</p>{/snippet}
  </PageHeader>

  {#if errorMsg !== null}
    <section class="panel state-panel error-panel" role="alert">
      <h2>Failed to load dashboards</h2>
      <p>{errorMsg}</p>
      <button type="button" class="button-pill" onclick={() => (attempt += 1)}>Retry</button>
    </section>
  {/if}
  {#if dashboards !== null}
    {#if dashboards.length === 0}
      <section class="panel state-panel empty-panel">
        <h2>No dashboards</h2>
        <p><a href={GUIDE} target="_blank" rel="noreferrer">Define one in a YAML file</a></p>
      </section>
    {:else}
      <div class="dashboards">
        {#each dashboards as dashboard (dashboard.name)}
          {@const href = dashboardHref({ dashboard: dashboard.name, group: null })}
          <a class="panel dashboard" href={appURL(href)} onclick={(event) => go(event, href)}>
            <h2>{dashboard.title}</h2>
            {#if repository === ""}<p class="quiet">{repositoryLabel(dashboard.repository)}</p>{/if}
            {#if dashboard.description}<p>{dashboard.description}</p>{/if}
            <p class="quiet">{dashboard.sections.map((section) => section.title).join(" · ")}</p>
          </a>
        {/each}
      </div>
    {/if}
  {:else if errorMsg === null}
    <section class="panel state-panel loading-panel" aria-live="polite"><p>Loading…</p></section>
  {/if}

  {#if groups !== null && groups.length > 0}
    <h2 class="groups">Benchmarks with similar names</h2>
    <div class="panel table">
      <table class="data-table">
        <thead><tr><th>Benchmarks</th>{#if repository === ""}<th>Project</th>{/if}<th>Machines</th><th>Count</th>{#if groups.some((group) => group.regressed + group.improved > 0)}<th>Status</th>{/if}<th>Newest commit</th></tr></thead>
        <tbody>
          {#each groups as group (group.repository + group.pattern)}
            {@const href = dashboardHref({ dashboard: null, group: { repository: group.repository, benchmarks: [group.pattern] } })}
            <tr>
              <td data-label="Benchmarks"><a href={appURL(href)} onclick={(event) => go(event, href)}>{group.pattern}</a></td>
              {#if repository === ""}<td data-label="Project">{repositoryLabel(group.repository)}</td>{/if}
              <td data-label="Machines">{group.machines.join(", ")}</td>
              <td data-label="Count"><span class="numeric">{group.benchmarks}</span></td>
              {#if groups.some((one) => one.regressed + one.improved > 0)}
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
</main>

<style>
  .dashboards { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(100%, 320px), 1fr)); gap: 12px; }
  .dashboard { display: block; padding: 14px; color: inherit; text-decoration: none; }
  .dashboard:hover { border-color: var(--c-accent); }
  .dashboard h2 { margin: 0; color: var(--c-accent); font-size: 1rem; }
  .dashboard p { margin: 4px 0 0; }
  .groups { margin: 10px 0 0; font-size: 1rem; }
  .table { padding: 0; overflow: hidden; }
  .quiet { color: var(--c-text-muted); font-size: 0.85rem; }
  .improved { color: var(--c-success); }
  .regressed { color: var(--c-error); }
</style>
