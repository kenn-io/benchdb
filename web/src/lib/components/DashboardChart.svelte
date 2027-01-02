<script lang="ts">
  import { formatMeasurement } from "../format";
  import type { TrendCommit } from "../api/benchdb";
  import { releaseHint, resultAt, type ReleaseMark, type SectionPiece, type SectionRow } from "../dashboard/transform";

  let {
    row,
    commits,
    color,
    height,
    span = null,
    cursor,
    baseAt,
    releases,
    onpoint,
    onpick,
  }: {
    row: SectionRow;
    commits: TrendCommit[];
    color: string;
    height: number;
    /** The y axis covers the data, or with a span this much around its middle, as
     * the logarithm of high over low, so that charts compare by eye. */
    span?: number | null;
    cursor: number | null;
    baseAt: number | null;
    releases: ReleaseMark[];
    onpoint: (at: number) => void;
    onpick: (at: number) => void;
  } = $props();

  let width = $state(300);

  const LEFT = 54;
  const TOP = 10;
  const BOTTOM = 20;
  const MARK = 4.5;
  const DATE_WIDTH = 52;
  const LABEL_GAP = 3;
  const LABEL_CHARACTER = 5.8;
  /** How close to a release's line the pointer means the release. */
  const REACH = 3;

  const values = $derived(row.pieces.flatMap((piece) => piece.points.map((point) => point.value)));
  const ratio = $derived(span !== null && span > 0 && values.length > 0 && values.every((value) => value > 0));
  const toScale = (value: number) => (ratio ? Math.log(value) : value);
  const fromScale = (value: number) => (ratio ? Math.exp(value) : value);

  const domain = $derived.by((): [number, number] => {
    if (values.length === 0) return [0, 1];
    const scaled = values.map(toScale);
    const low = Math.min(...scaled);
    const high = Math.max(...scaled);
    if (ratio) return [(low + high - span!) / 2, (low + high + span!) / 2];
    // Equal values have no range of their own.
    return high > low ? [low, high] : [low - (Math.abs(low) * 0.01 || 1), high + (Math.abs(high) * 0.01 || 1)];
  });

  const plot = $derived(Math.max(1, width - LEFT));
  const step = $derived(plot / Math.max(1, commits.length));
  const x = (at: number) => LEFT + (at + 0.5) * step;
  const y = (value: number) => {
    const [low, high] = domain;
    return TOP + ((high - toScale(value)) / (high - low)) * (height - TOP - BOTTOM);
  };

  function lines(piece: SectionPiece): { solid: string; dotted: string } {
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
  const breakAt = $derived.by(() => {
    const start = current?.points[0]?.at ?? 0;
    return row.pieces.some((piece) => piece.points[0]!.at < start) ? start : null;
  });
  const marks = $derived(
    (current?.steps ?? []).map((change) => {
      const value = current!.points.find((point) => point.at === change.at)!.value;
      const centre = Math.max(MARK + 1, Math.min(height - BOTTOM - MARK, y(value) - MARK - 4));
      const left = x(change.at);
      const tip = change.changePercent > 0 ? -MARK : MARK;
      return {
        status: change.status,
        path: `M${left - MARK} ${centre - tip}L${left + MARK} ${centre - tip}L${left} ${centre + tip}Z`,
      };
    }),
  );

  /** Round values within the axis: the widest gap that leaves at least two. */
  const grid = $derived.by(() => {
    if (values.length === 0) return [];
    const [low, high] = [fromScale(domain[0]), fromScale(domain[1])];
    const power = 10 ** Math.ceil(Math.log10(high - low));
    for (const gap of [power / 2, power / 5, power / 10, power / 20, power / 50]) {
      const first = Math.ceil(low / gap - 1e-9);
      const last = Math.floor(high / gap + 1e-9);
      if (last - first >= (height > 160 ? 3 : 1)) {
        return Array.from({ length: last - first + 1 }, (_, i) => Number(((first + i) * gap).toPrecision(12)));
      }
    }
    return [];
  });
  const dates = $derived.by(() => {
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
  /** A line for every release, and its name where it fits between the lines beside it.
   * The pointer means the nearest one, so each reaches at most halfway to the next. */
  const releaseLines = $derived.by(() => {
    let taken = LEFT;
    return releases.map((mark, i) => {
      const more = mark.releases.length - 1;
      const label = `${mark.releases.at(-1)!.version}${more > 0 ? ` +${more}` : ""}`;
      const size = label.length * LABEL_CHARACTER + 2 * LABEL_GAP;
      const left = x(mark.at);
      const previous = i === 0 ? -Infinity : x(releases[i - 1]!.at);
      const next = i === releases.length - 1 ? Infinity : x(releases[i + 1]!.at);
      const after = left + size <= Math.min(width, next);
      const before = !after && left - size >= taken;
      taken = after ? left + size : left;
      const [from, to] = [Math.max(left - REACH, (previous + left) / 2), Math.min(left + REACH, (left + next) / 2)];
      return { at: mark.at, left, from, to, label: after || before ? label : "", before, hint: releaseHint(mark) };
    });
  });
  const point = $derived(cursor === null ? undefined : resultAt(row, cursor)?.point);

  function commitAt(event: MouseEvent): number {
    // The release whose hint the browser shows here. A place of its own, worked out
    // from the pointer's, could be another one: a pixel can hold several commits.
    const release = (event.target as Element).closest<SVGElement>(".release");
    if (release !== null) return Number(release.dataset["at"]);
    const box = (event.currentTarget as SVGElement).getBoundingClientRect();
    const at = Math.floor(((event.clientX - box.left - LEFT) / (box.width - LEFT)) * commits.length);
    return Math.max(0, Math.min(commits.length - 1, at));
  }
</script>

<div class="chart" bind:clientWidth={width}>
  <!-- The keyboard starts with this button and goes on in the page's commit bar. -->
  <button type="button" class="button-pill pick" onclick={() => onpick(current!.points.at(-1)!.at)}>Choose a commit of {row.label}</button>
  <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
  <svg
    {height}
    viewBox="0 0 {width} {height}"
    role="img"
    aria-label="{row.name}: {row.pieces.reduce((sum, piece) => sum + piece.steps.length, 0)} lasting changes{releases.length === 0 ? '' : `, releases ${releases.flatMap((mark) => mark.releases).map((one) => one.version).join(', ')}`}"
    style:--line={color}
    onpointermove={(event) => event.pointerType !== "touch" && onpoint(commitAt(event))}
    onclick={(event) => onpick(commitAt(event))}
  >
    {#each grid as value (value)}
      <line class="grid" x1={LEFT} x2={width} y1={y(value)} y2={y(value)} />
      <text class="axis numeric" x={LEFT - 6} y={y(value) + 3.5} text-anchor="end">{formatMeasurement(value, row.unit)}</text>
    {/each}
    {#if span !== null && span > 0 && !ratio}<text class="axis" x={width} y={TOP} text-anchor="end">Own range</text>{/if}
    {#each dates as date (date.left)}<text class="axis" x={date.left} y={height - 5}>{date.label}</text>{/each}
    {#each releaseLines as release (release.left)}
      <g class="release" data-at={release.at}>
        <title>{release.hint}</title>
        <rect x={release.from} y="0" width={release.to - release.from} height={height - BOTTOM} />
        <line x1={release.left} x2={release.left} y1="0" y2={height - BOTTOM} />
      </g>
    {/each}
    {#if baseAt !== null}<line class="base" x1={x(baseAt)} x2={x(baseAt)} y1="0" y2={height - BOTTOM} />{/if}
    {#if breakAt !== null}<line class="break" x1={x(breakAt) - step / 2} x2={x(breakAt) - step / 2} y1="0" y2={height - BOTTOM} />{/if}
    {#each row.pieces as piece (piece.fingerprint)}
      {@const path = lines(piece)}
      {#if piece === current}<path class="gap" d={path.dotted} />{/if}
      <path class="line" class:older={piece !== current} d={path.solid} />
    {/each}
    {#each releaseLines as release (release.left)}
      {#if release.label !== ""}<text class="axis version" x={release.left + (release.before ? -LABEL_GAP : LABEL_GAP)} y={TOP - 2} text-anchor={release.before ? "end" : "start"}>{release.label}</text>{/if}
    {/each}
    {#each marks as mark, i (i)}<path class="mark {mark.status}" d={mark.path} />{/each}
    {#if cursor !== null}
      <line class="cursor" x1={x(cursor)} x2={x(cursor)} y1="0" y2={height - BOTTOM} />
      {#if point !== undefined}<circle class="point" cx={x(cursor)} cy={y(point.value)} r="3.5" />{/if}
    {/if}
  </svg>
</div>

<style>
  .chart { position: relative; min-width: 0; }
  .pick { position: absolute; top: 0; right: 0; z-index: 1; }
  .pick:not(:focus-visible) { width: 1px; height: 1px; padding: 0; overflow: hidden; clip-path: inset(50%); }
  svg { display: block; width: 100%; cursor: crosshair; overflow: visible; }
  /* What lies over a release's line must not hide its hint. */
  svg > :not(.release), .release line { pointer-events: none; }
  .grid { stroke: var(--c-border-muted); }
  .axis { fill: var(--c-text-faint); font-size: 10.5px; }
  .line { fill: none; stroke: var(--line); stroke-width: 1.6; stroke-linecap: round; stroke-linejoin: round; }
  .line.older { stroke-width: 1.2; opacity: 0.45; }
  .gap { fill: none; stroke: var(--c-text-faint); stroke-dasharray: 1 4; }
  .break { stroke: var(--c-step-marker); stroke-dasharray: 3 3; }
  .base { stroke: var(--c-accent); }
  .release line { stroke: var(--c-text-faint); opacity: 0.6; }
  .release rect { fill: transparent; }
  .version { fill: var(--c-text-muted); stroke: var(--c-surface); stroke-width: 3; paint-order: stroke; }
  .cursor { stroke: var(--c-text-muted); }
  .point { fill: var(--line); stroke: var(--c-surface); stroke-width: 1.5; }
  .mark { stroke: var(--c-surface); stroke-width: 1.5; paint-order: stroke; fill: var(--c-stable); }
  .mark.improved { fill: var(--c-success); }
  .mark.regressed { fill: var(--c-error); }
</style>
