<script lang="ts">
  import MetricChart from './MetricChart.svelte';
  import {
    api,
    errorText,
    type ContainerMetricsPoint,
    type HostMetricsPoint,
    type Metrics,
    type MetricsRange,
  } from '../lib/api';
  import type { ChartPoint } from '../lib/chart';
  import { bytes } from '../lib/format';
  import { t } from '../lib/i18n';

  interface Props {
    container?: string; // a container's graphs; without it, the host's
    memoryLimit?: number; // container memory limit in bytes (axis top), 0 = none
  }
  let { container, memoryLimit = 0 }: Props = $props();

  const rangeMs: Record<MetricsRange, number> = { '1h': 3_600_000, '6h': 21_600_000, '24h': 86_400_000 };
  let range = $state<MetricsRange>('1h');
  let host = $state<Metrics<HostMetricsPoint> | null>(null);
  let cont = $state<Metrics<ContainerMetricsPoint> | null>(null);
  let end = $state(Date.now());
  let error = $state('');

  async function load(r: MetricsRange) {
    try {
      if (container) {
        cont = await api.containerMetrics(container, r);
      } else {
        host = await api.hostMetrics(r);
      }
      end = Date.now();
      error = '';
    } catch (err) {
      error = errorText(err);
    }
  }

  // Reload when the range changes, and every minute (one sample a minute).
  $effect(() => {
    const r = range;
    void load(r);
    const timer = setInterval(() => load(r), 60_000);
    return () => clearInterval(timer);
  });

  const start = $derived(end - rangeMs[range]);
  const stepMs = $derived(((container ? cont?.step_seconds : host?.step_seconds) ?? 60) * 1000);
  const empty = $derived(container ? !cont?.points.length : !host?.points.length);

  function series<P extends { t: string }>(pts: P[] | undefined, v: (p: P) => number | null): ChartPoint[] {
    const out: ChartPoint[] = [];
    for (const p of pts ?? []) {
      const val = v(p);
      if (val !== null) {
        out.push({ t: Date.parse(p.t), v: val });
      }
    }
    return out;
  }

  const hp = $derived(host?.points);
  const hostCPU = $derived(series(hp, (p) => p.cpu_percent));
  const hostMem = $derived(series(hp, (p) => p.memory_used_bytes));
  const memTotal = $derived(hp?.at(-1)?.memory_total_bytes ?? 0);
  const gpu = $derived(series(hp, (p) => p.gpu_percent));
  const gpuMem = $derived(series(hp, (p) => p.gpu_memory_used_bytes));
  const gpuTotal = $derived(Math.max(0, ...(hp ?? []).map((p) => p.gpu_memory_total_bytes ?? 0)));
  const contCPU = $derived(series(cont?.points, (p) => p.cpu_cores));
  const contMem = $derived(series(cont?.points, (p) => p.memory_bytes));

  const percent = (v: number) => `${v.toFixed(v < 10 ? 1 : 0)} %`;
  const cores = (v: number) => t('metrics.coresValue', { n: v < 1 ? v.toFixed(2) : v.toFixed(1) });
  // Axis labels: no trailing zeros ("0 %", "50 %", "0.25 cores").
  const trim = (v: number) => String(Number(v.toPrecision(3)));
  const percentAxis = (v: number) => `${trim(v)} %`;
  const coresAxis = (v: number) => t('metrics.coresValue', { n: trim(v) });
  const clock = (iso: string) => new Date(iso).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
</script>

<section class="card metrics">
  <div class="head">
    <h2>{t('metrics.title')}</h2>
    <div class="ranges" role="group" aria-label={t('metrics.range')}>
      {#each ['1h', '6h', '24h'] as const as r (r)}
        <button type="button" aria-pressed={range === r} onclick={() => (range = r)}>
          {t(`metrics.range.${r}`)}
        </button>
      {/each}
    </div>
  </div>
  {#if error}<p class="error" role="alert">{error}</p>{/if}

  {#if empty}
    <p class="muted">{t(container ? 'metrics.emptyContainer' : 'metrics.empty')}</p>
  {:else}
    <div class="charts">
      {#if container}
        <MetricChart label={t('metrics.cpuCores')} points={contCPU} {start} {end} {stepMs} format={cores} axisFormat={coresAxis} />
        <MetricChart
          label={t('metrics.memory')}
          points={contMem}
          {start}
          {end}
          {stepMs}
          format={bytes}
          max={memoryLimit || undefined}
        />
      {:else}
        <MetricChart label={t('metrics.cpu')} points={hostCPU} {start} {end} {stepMs} format={percent} axisFormat={percentAxis} max={100} />
        <MetricChart
          label={t('metrics.memory')}
          points={hostMem}
          {start}
          {end}
          {stepMs}
          format={bytes}
          max={memTotal || undefined}
        />
        {#if gpu.length}
          <MetricChart label={t('metrics.gpu')} points={gpu} {start} {end} {stepMs} format={percent} axisFormat={percentAxis} max={100} />
          <MetricChart
            label={t('metrics.gpuMemory')}
            points={gpuMem}
            {start}
            {end}
            {stepMs}
            format={bytes}
            max={gpuTotal || undefined}
          />
        {/if}
      {/if}
    </div>

    <details>
      <summary>{t('metrics.table')}</summary>
      <div class="table-wrap">
        <table>
          {#if container && cont}
            <thead><tr><th>{t('metrics.time')}</th><th>{t('metrics.cpuCores')}</th><th>{t('metrics.memory')}</th></tr></thead>
            <tbody>
              {#each cont.points.slice().reverse() as p (p.t)}
                <tr><td>{clock(p.t)}</td><td>{cores(p.cpu_cores)}</td><td>{bytes(p.memory_bytes)}</td></tr>
              {/each}
            </tbody>
          {:else if host}
            <thead>
              <tr>
                <th>{t('metrics.time')}</th><th>{t('metrics.cpu')}</th><th>{t('metrics.memory')}</th>
                {#if gpu.length}<th>{t('metrics.gpu')}</th><th>{t('metrics.gpuMemory')}</th>{/if}
              </tr>
            </thead>
            <tbody>
              {#each host.points.slice().reverse() as p (p.t)}
                <tr>
                  <td>{clock(p.t)}</td><td>{percent(p.cpu_percent)}</td><td>{bytes(p.memory_used_bytes)}</td>
                  {#if gpu.length}
                    <td>{p.gpu_percent === null ? '—' : percent(p.gpu_percent)}</td>
                    <td>{p.gpu_memory_used_bytes === null ? '—' : bytes(p.gpu_memory_used_bytes)}</td>
                  {/if}
                </tr>
              {/each}
            </tbody>
          {/if}
        </table>
      </div>
    </details>
  {/if}
</section>

<style>
  .head {
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    align-items: baseline;
    gap: 0.5rem;
  }
  .ranges {
    display: flex;
    gap: 0.25rem;
  }
  .ranges button {
    padding-block: 0.2rem;
    padding-inline: 0.6rem;
  }
  .ranges button[aria-pressed='true'] {
    border-color: var(--text);
    font-weight: 600;
  }
  .charts {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 320px), 1fr));
    gap: 1rem 1.5rem;
  }
  details {
    margin-block-start: 0.75rem;
  }
  .table-wrap {
    max-block-size: 20rem;
    overflow: auto;
  }
  td {
    font-variant-numeric: tabular-nums;
  }
</style>
