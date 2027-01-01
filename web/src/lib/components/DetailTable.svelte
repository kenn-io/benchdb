<script lang="ts">
  import { appURL } from "../base-path";
  import { formatDateTime } from "../browse/transform";
  import { interceptNavClick } from "../router";
  import type { TableRow } from "../series/transform";
  import MeasurementValue from "./MeasurementValue.svelte";

  let {
    rows,
    selectedResultId = null,
    onselect,
    onopen,
  }: {
    rows: TableRow[];
    selectedResultId?: string | null;
    onselect?: (row: TableRow, keyboard: boolean) => void;
    onopen?: (row: TableRow) => void;
  } = $props();
</script>

<div class="detail-list">
  <table class="detail">
    <thead>
      <tr>
        <th>committed</th>
        <th>commit</th>
        {#if rows.some((row) => row.machineName)}<th>machine</th>{/if}
        <th>result value</th>
        <th>vs. rolling mean</th>
        <th>flags</th>
      </tr>
    </thead>
    <tbody>
      {#each rows as row (row.index)}
        <!-- A click anywhere in the row reaches the button's handler. A key
             press on the button is a click too, with no pointer clicks counted. -->
        <tr class:selected={row.resultId === selectedResultId} onclick={(e) => onselect?.(row, e.detail === 0)}>
          <td class="committed" data-label="committed">
            <button type="button" aria-pressed={row.resultId === selectedResultId}>{formatDateTime(row.chartMs)}</button>
          </td>
          <td class="commit" data-label="commit">
            <span class="cell-value">
              <a
                href={appURL(`/results/${row.resultId}`)}
                onclick={(e) => {
                  if (!onopen || !interceptNavClick(e)) return;
                  e.preventDefault();
                  e.stopPropagation();
                  onopen(row);
                }}
              ><span title={row.commitHash}>{row.commitHash.slice(0, 8)}</span></a>
              <span class="msg">{row.commitMessage}</span>
            </span>
          </td>
          {#if rows.some((candidate) => candidate.machineName)}
            <td data-label="machine">{row.machineName}</td>
          {/if}
          <td class="num" data-label="result value"><MeasurementValue value={row.svs} unit={row.unit} /></td>
          <td class="num" data-label="vs. rolling mean">{row.deviation ?? "—"}</td>
          <td class="flags" data-label="flags">{row.flags}</td>
        </tr>
      {/each}
    </tbody>
  </table>
</div>

<style>
  .detail-list { max-width: 100%; }
  .detail { border-collapse: collapse; width: 100%; font-size: 0.85rem; }
  .detail th, .detail td { text-align: left; padding: 0.3rem 0.6rem; border-bottom: 1px solid var(--c-border); overflow-wrap: anywhere; }
  /* The surrounding panel's bottom border closes the table. */
  .detail tbody tr:last-child td { border-bottom: 0; }
  .detail th { color: var(--c-text-muted); font-size: 0.72rem; text-transform: uppercase; letter-spacing: 0; }
  .detail tbody tr { cursor: pointer; }
  .detail tbody tr.selected { background: var(--c-row-hover); }
  .commit a { color: inherit; font-weight: 600; text-decoration: none; }
  .commit a:hover { color: var(--c-accent); }
  .cell-value {
    display: block;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .commit a, .msg { overflow-wrap: anywhere; }
  .msg { display: block; color: var(--c-text-faint); font-size: 0.72rem; }
  .num { font-variant-numeric: tabular-nums; }
  .committed { white-space: nowrap; color: var(--c-text-muted); font-variant-numeric: tabular-nums; }
  .committed button { padding: 0; border: 0; background: none; color: inherit; font: inherit; text-align: left; cursor: pointer; }
  .flags { color: var(--c-text-muted); font-size: 0.78rem; }
  @media (max-width: 760px) {
    .detail, .detail thead, .detail tbody, .detail tr, .detail td {
      display: block;
    }
    .detail thead {
      display: none;
    }
    .detail tr {
      padding: 0.55rem 0;
      border-bottom: 1px solid var(--c-border);
    }
    .detail tbody tr:last-child {
      border-bottom: 0;
    }
    .detail td {
      display: grid;
      grid-template-columns: minmax(4.5rem, 28%) 1fr;
      gap: 0.65rem;
      border-bottom: 0;
      padding: 0.16rem 0;
    }
    .detail td::before {
      content: attr(data-label);
      color: var(--c-text-muted);
      font-size: 0.72rem;
      text-transform: uppercase;
      letter-spacing: 0;
    }
  }
</style>
