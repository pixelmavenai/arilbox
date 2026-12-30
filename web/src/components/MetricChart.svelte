<script lang="ts">
  import { nearest, niceMax, runs, timeTicks, type ChartPoint } from '../lib/chart';

  interface Props {
    label: string;
    points: ChartPoint[]; // oldest first
    start: number; // ms, left edge
    end: number; // ms, right edge
    stepMs: number;
    format: (v: number) => string;
    axisFormat?: (v: number) => string; // axis labels; default format
    max?: number; // fixed top of the axis (e.g. 100 %, total memory); else from the data
  }
  let { label, points, start, end, stepMs, format, axisFormat, max }: Props = $props();
  const axis = $derived(axisFormat ?? format);

  const height = 140;
  const pad = { top: 8, right: 8, bottom: 22, left: 64 };
  let width = $state(0);
  let hover = $state<ChartPoint | null>(null);

  const top = $derived(max && max > 0 ? max : niceMax(Math.max(0, ...points.map((p) => p.v))));
  const plotW = $derived(Math.max(0, width - pad.left - pad.right));
  const plotH = height - pad.top - pad.bottom;
  const x = (t: number) => pad.left + ((t - start) / Math.max(1, end - start)) * plotW;
  const y = (v: number) => pad.top + plotH - (Math.min(Math.max(v, 0), top) / top) * plotH;

  const segments = $derived(runs(points, stepMs));
  const linePath = (r: ChartPoint[]) => r.map((p, i) => `${i ? 'L' : 'M'}${x(p.t).toFixed(1)},${y(p.v).toFixed(1)}`).join('');
  const areaPath = (r: ChartPoint[]) =>
    `${linePath(r)}L${x(r.at(-1)?.t ?? end).toFixed(1)},${y(0)}L${x(r[0]?.t ?? start).toFixed(1)},${y(0)}Z`;
  const ticks = $derived(timeTicks(start, end, width > 420 ? 6 : 3));
  const latest = $derived(points.at(-1) ?? null);

  function clock(t: number): string {
    return new Date(t).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }

  function onMove(e: PointerEvent) {
    const svg = e.currentTarget as SVGSVGElement;
    const px = e.clientX - svg.getBoundingClientRect().left;
    hover = nearest(points, start + ((px - pad.left) / Math.max(1, plotW)) * (end - start));
  }

  // Arrow keys walk through the points for keyboard users.
  function onKey(e: KeyboardEvent) {
    if (!points.length || (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight')) {
      return;
    }
    e.preventDefault();
    const i = hover ? points.indexOf(hover) : points.length;
    const next = e.key === 'ArrowLeft' ? Math.max(0, i - 1) : Math.min(points.length - 1, i + 1);
    hover = points[next] ?? null;
  }
</script>

<figure class="chart">
  <figcaption>
    <span>{label}</span>
    <span class="current">{latest ? format(latest.v) : '—'}</span>
  </figcaption>
  <div class="plot" bind:clientWidth={width}>
    {#if width > 0}
      <!-- The graph is focusable so keyboard users can step through the values with the arrow keys. -->
      <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
      <svg
        {width}
        {height}
        role="img"
        aria-label={label}
        tabindex="0"
        onpointermove={onMove}
        onpointerleave={() => (hover = null)}
        onkeydown={onKey}
        onblur={() => (hover = null)}
      >
        {#each [0, 0.5, 1] as f (f)}
          <line class="grid" x1={pad.left} x2={width - pad.right} y1={y(top * f)} y2={y(top * f)} />
          <text class="axis" x={pad.left - 6} y={y(top * f)} dy="0.32em" text-anchor="end">{axis(top * f)}</text>
        {/each}
        {#each ticks as tk (tk)}
          <text class="axis" x={x(tk)} y={height - 6} text-anchor="middle">{clock(tk)}</text>
        {/each}
        {#each segments as r, i (i)}
          {#if r.length === 1 && r[0]}
            <circle class="dot" cx={x(r[0].t)} cy={y(r[0].v)} r="2" />
          {:else}
            <path class="area" d={areaPath(r)} />
            <path class="line" d={linePath(r)} />
          {/if}
        {/each}
        {#if hover}
          <line class="cross" x1={x(hover.t)} x2={x(hover.t)} y1={pad.top} y2={pad.top + plotH} />
          <circle class="marker" cx={x(hover.t)} cy={y(hover.v)} r="4" />
        {/if}
      </svg>
      {#if hover}
        <div
          class="tip"
          style:left="{Math.min(Math.max(x(hover.t), pad.left + 50), width - 60)}px"
          role="status"
        >
          <span class="muted">{clock(hover.t)}</span>
          <strong>{format(hover.v)}</strong>
        </div>
      {/if}
    {/if}
  </div>
</figure>

<style>
  .chart {
    margin: 0;
    min-inline-size: 0;
  }
  figcaption {
    display: flex;
    justify-content: space-between;
    gap: 0.5rem;
    font-size: 0.9rem;
    color: var(--muted);
    margin-block-end: 0.25rem;
  }
  .current {
    color: var(--text);
    font-variant-numeric: tabular-nums;
  }
  .plot {
    position: relative;
    inline-size: 100%;
  }
  svg {
    display: block;
    overflow: visible;
    touch-action: pan-y;
  }
  svg:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
    border-radius: 4px;
  }
  .grid {
    stroke: var(--chart-grid);
    stroke-width: 1;
  }
  .axis {
    fill: var(--muted);
    font-size: 11px;
    font-variant-numeric: tabular-nums;
  }
  .line {
    fill: none;
    stroke: var(--chart-series);
    stroke-width: 2;
    stroke-linejoin: round;
    stroke-linecap: round;
  }
  .area {
    fill: var(--chart-series);
    opacity: 0.1;
  }
  .dot {
    fill: var(--chart-series);
  }
  .cross {
    stroke: var(--muted);
    stroke-width: 1;
  }
  .marker {
    fill: var(--chart-series);
    stroke: var(--surface);
    stroke-width: 2;
  }
  .tip {
    position: absolute;
    inset-block-start: 0;
    transform: translateX(-50%);
    display: flex;
    gap: 0.5rem;
    padding: 0.15rem 0.5rem;
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 4px;
    font-size: 0.8rem;
    font-variant-numeric: tabular-nums;
    pointer-events: none;
    white-space: nowrap;
  }
</style>
