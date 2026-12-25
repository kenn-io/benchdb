<script lang="ts">
  import { formatMeasurement } from "../format";
  import type { TrendCommit } from "../api/benchdb";
  import type { SuiteScale } from "../router";
  import type { SuitePiece, SuiteRow } from "../suite/transform";

  let {
    row,
    commits,
    color,
    scale,
    height,
    detailed = false,
    cursor,
    baseAt,
    onpoint,
    onpick,
  }: {
    row: SuiteRow;
    commits: TrendCommit[];
    color: string;
    scale: SuiteScale;
    height: number;
    /** Adds the value and date axes and a tick for each measured commit. */
    detailed?: boolean;
    cursor: number | null;
    baseAt: number | null;
    onpoint: (at: number) => void;
    onpick: (at: number) => void;
  } = $props();

  let width = $state(600);

  // A small wobble must not look like a cliff, so a row spans at least this much.
  const MIN_SPAN = 0.2;
  // "Same" gives every row this much above and below its middle, so that rows compare.
  const SAME_SPAN = 0.7;
  const MARK = 4.5;
  const DATE_WIDTH = 48;

  const top = $derived(detailed ? 16 : 6);
  const bottom = $derived(detailed ? 34 : 6);
  const values = $derived(row.pieces.flatMap((piece) => piece.points.map((point) => point.value)));
  // Equal ratios get equal heights, which needs positive values.
  const ratio = $derived(values.length > 0 && values.every((value) => value > 0));
  const toScale = (value: number) => (ratio ? Math.log(value) : value);
  const fromScale = (value: number) => (ratio ? Math.exp(value) : value);

  const domain = $derived.by((): [number, number] => {
    if (values.length === 0) return [0, 1];
    const scaled = values.map(toScale);
    const low = Math.min(...scaled);
    const high = Math.max(...scaled);
    const middle = (low + high) / 2;
    if (scale === "same" && !detailed && ratio) return [middle - SAME_SPAN / 2, middle + SAME_SPAN / 2];
    const least = ratio ? MIN_SPAN : Math.abs(middle) * MIN_SPAN || 1;
    const half = Math.max(high - low, detailed ? least / 4 : least) / 2;
    return [middle - half * 1.08, middle + half * 1.08];
  });

  const step = $derived(width / Math.max(1, commits.length));
  const x = (at: number) => (at + 0.5) * step;
  const y = (value: number) => {
    const [low, high] = domain;
    const clipped = Math.max(low, Math.min(high, toScale(value)));
    return top + ((high - clipped) / (high - low)) * (height - top - bottom);
  };

  function lines(piece: SuitePiece): { solid: string; dotted: string } {
    let solid = "";
    let dotted = "";
    piece.points.forEach((point, i) => {
      const place = `${x(point.at).toFixed(1)} ${y(point.value).toFixed(1)}`;
      const previous = piece.points[i - 1];
      if (previous !== undefined && point.at - previous.at === 1) {
        solid += `L${place}`;
        return;
      }
      // A round cap turns the tiny line into a dot, so a lone result shows.
      solid += `M${place}h0.01`;
      if (previous !== undefined) {
        dotted += `M${x(previous.at).toFixed(1)} ${y(previous.value).toFixed(1)}L${place}`;
      }
    });
    return { solid, dotted };
  }

  // Older pieces stay visible behind the current one, but their values do not compare with it.
  const current = $derived(row.pieces.at(-1));
  const breakAt = $derived(row.pieces.length > 1 ? (current?.points[0]?.at ?? null) : null);
  const marks = $derived(
    (current === undefined ? [] : [current]).flatMap((piece) =>
      piece.steps.map((change) => {
        const value = piece.points.find((point) => point.at === change.at)!.value;
        const up = change.changePercent > 0;
        const centre = Math.max(MARK + 1, Math.min(height - bottom - MARK, y(value) - MARK - 4));
        const left = x(change.at);
        const tip = up ? -MARK : MARK;
        return {
          status: change.status,
          path: `M${left - MARK} ${centre - tip}L${left + MARK} ${centre - tip}L${left} ${centre + tip}Z`,
        };
      }),
    ),
  );

  const grid = $derived.by(() => {
    if (!detailed || values.length === 0) return [];
    const [low, high] = [fromScale(domain[0]), fromScale(domain[1])];
    const rough = (high - low) / 3;
    const power = 10 ** Math.floor(Math.log10(rough));
    const gap = [1, 2, 5, 10].map((factor) => factor * power).find((size) => size >= rough)!;
    const out: number[] = [];
    for (let i = Math.ceil(low / gap); i * gap < high; i += 1) out.push(i * gap);
    return out;
  });
  const dates = $derived.by(() => {
    if (!detailed) return [];
    const out: { left: number; label: string }[] = [];
    let last = "";
    commits.forEach((commit, at) => {
      const label = new Date(commit.timestamp).toLocaleDateString(undefined, { day: "numeric", month: "short", timeZone: "UTC" });
      const left = x(at) - step / 2;
      if (label === last) return;
      last = label;
      if (left - (out.at(-1)?.left ?? -DATE_WIDTH) >= DATE_WIDTH && left + DATE_WIDTH <= width) out.push({ left, label });
    });
    return out;
  });
  const measured = $derived(new Set(row.pieces.flatMap((piece) => piece.points.map((point) => point.at))));

  function commitAt(event: MouseEvent): number {
    const box = (event.currentTarget as SVGElement).getBoundingClientRect();
    const at = Math.floor(((event.clientX - box.left) / box.width) * commits.length);
    return Math.max(0, Math.min(commits.length - 1, at));
  }
</script>

<div class="trend" bind:clientWidth={width}>
  <!-- The page offers the same commits to the keyboard through its commit slider. -->
  <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
  <svg
    {height}
    viewBox="0 0 {width} {height}"
    role="img"
    aria-label="{row.name}: {row.pieces.reduce((sum, piece) => sum + piece.steps.length, 0)} lasting changes"
    style:--line={color}
    onpointermove={(event) => event.pointerType !== "touch" && onpoint(commitAt(event))}
    onclick={(event) => onpick(commitAt(event))}
  >
    {#each grid as value (value)}
      <line class="grid" x1="0" x2={width} y1={y(value)} y2={y(value)} />
    {/each}
    {#if detailed}
      {#each commits as commit, at (commit.sha)}
        <rect class="tick" class:measured={measured.has(at)} x={x(at) - step * 0.32} y={height - 28} width={Math.max(1, step * 0.64)} height="7" />
      {/each}
      {#each dates as date (date.left)}
        <text class="axis" x={date.left} y={height - 6}>{date.label}</text>
      {/each}
    {/if}
    {#if baseAt !== null}<line class="base" x1={x(baseAt)} x2={x(baseAt)} y1="0" y2={height - (detailed ? 28 : 0)} />{/if}
    {#if breakAt !== null}
      <line class="break" x1={x(breakAt) - step / 2} x2={x(breakAt) - step / 2} y1="0" y2={height - (detailed ? 28 : 0)} />
    {/if}
    {#each row.pieces as piece (piece.fingerprint)}
      {@const path = lines(piece)}
      {#if piece === current}<path class="gap" d={path.dotted} />{/if}
      <path class="line" class:detailed class:older={piece !== current} d={path.solid} />
    {/each}
    {#each grid as value (value)}
      <text class="axis numeric" x="2" y={y(value) - 3}>{formatMeasurement(value, row.unit)}</text>
    {/each}
    {#each marks as mark, i (i)}<path class="mark {mark.status}" d={mark.path} />{/each}
    {#if cursor !== null}<line class="cursor" x1={x(cursor)} x2={x(cursor)} y1="0" y2={height} />{/if}
  </svg>
</div>

<style>
  .trend { min-width: 0; }
  svg { display: block; width: 100%; cursor: crosshair; overflow: visible; }
  .grid { stroke: var(--c-border-muted); }
  .axis { fill: var(--c-text-faint); font-size: 11px; stroke: var(--c-surface); stroke-width: 4; stroke-linejoin: round; paint-order: stroke; pointer-events: none; }
  .tick { fill: var(--c-border); }
  .tick.measured { fill: var(--line); }
  .line { fill: none; stroke: var(--line); stroke-width: 1.5; stroke-linecap: round; stroke-linejoin: round; }
  .line.detailed { stroke-width: 2; }
  .line.older { stroke-width: 1; opacity: 0.45; }
  .gap { fill: none; stroke: var(--c-text-faint); stroke-dasharray: 1 4; }
  .break { stroke: var(--c-step-marker); stroke-dasharray: 3 3; }
  .base { stroke: var(--c-accent); }
  .cursor { stroke: var(--c-text-muted); }
  .mark { stroke: var(--c-surface); stroke-width: 1.5; paint-order: stroke; fill: var(--c-stable); }
  .mark.improved { fill: var(--c-success); }
  .mark.regressed { fill: var(--c-error); }
</style>
