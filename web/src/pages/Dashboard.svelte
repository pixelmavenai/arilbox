<script lang="ts">
  import MetricsPanel from '../components/MetricsPanel.svelte';
  import StateBadge from '../components/StateBadge.svelte';
  import { activity } from '../lib/activity.svelte';
  import {
    api,
    errorText,
    type Capabilities,
    type Container,
    type GPU,
    type HostInfo,
    type HostStats,
    type Job,
    type PoolUsage,
  } from '../lib/api';
  import { bytes, dateTime, duration } from '../lib/format';
  import { has, t } from '../lib/i18n';

  let host = $state<HostInfo | null>(null);
  let stats = $state<HostStats | null>(null);
  let caps = $state<Capabilities | null>(null);
  let containers = $state<Container[]>([]);
  let jobs = $state<Job[]>([]);
  let pools = $state<PoolUsage[]>([]);
  let storageLoaded = $state(false);
  let gpus = $state<GPU[]>([]);
  let error = $state('');

  const running = $derived(containers.filter((c) => c.state === 'running'));
  const capKeys = ['zfs', 'nvidia', 'kvm', 'cgroup_v2'] as const;

  async function load() {
    try {
      const [h, s, c, list, j, st, g] = await Promise.all([
        api.host(),
        api.stats(),
        api.capabilities(),
        api.containers(),
        api.jobs(10),
        api.storage(),
        api.gpus(),
      ]);
      gpus = g.gpus;
      pools = st.pools;
      storageLoaded = true;
      host = h;
      stats = s;
      caps = c;
      containers = list.containers;
      jobs = j.jobs;
      error = '';
    } catch (err) {
      error = errorText(err);
    }
  }

  $effect(() => {
    void activity.finished;
    void load();
    const timer = setInterval(load, 5000);
    return () => clearInterval(timer);
  });

  function jobTitle(job: Job): string {
    const key = `jobs.kind.${job.kind}`;
    return has(key) ? t(key, { target: job.target }) : t('jobs.kind.other', { kind: job.kind, target: job.target });
  }
</script>

<h1>{t('dashboard.title')}</h1>
{#if error}<p class="error" role="alert">{error}</p>{/if}

<div class="grid cards">
  {#if host}
    <section class="card">
      <h2>{t('dashboard.host')}</h2>
      <dl class="facts">
        <dt>{t('dashboard.hostname')}</dt><dd>{host.hostname}</dd>
        <dt>{t('dashboard.os')}</dt><dd>{host.os}</dd>
        <dt>{t('dashboard.kernel')}</dt><dd class="mono">{host.kernel}</dd>
        <dt>{t('dashboard.uptime')}</dt><dd>{duration(host.uptime_s)}</dd>
        <dt>{t('dashboard.version')}</dt><dd class="mono">{host.platform_version}</dd>
      </dl>
    </section>
  {/if}

  {#if stats && host}
    <section class="card">
      <h2>{t('dashboard.usage')}</h2>
      <dl class="facts">
        <dt>{t('dashboard.cpu')}</dt>
        <dd>{t('dashboard.cpuValue', { percent: stats.cpu_percent.toFixed(1), cores: host.cpu_cores })}</dd>
        <dt>{t('dashboard.memory')}</dt>
        <dd>
          {t('dashboard.memoryValue', {
            used: bytes(stats.memory_total_bytes - stats.memory_available_bytes),
            total: bytes(stats.memory_total_bytes),
          })}
        </dd>
        <dt>{t('dashboard.load')}</dt>
        <dd>{stats.load.map((l) => l.toFixed(2)).join(' ')}</dd>
      </dl>
      <meter
        min="0"
        max={stats.memory_total_bytes}
        value={stats.memory_total_bytes - stats.memory_available_bytes}
        aria-label={t('dashboard.memory')}
      ></meter>
    </section>
  {/if}

  {#if caps}
    <section class="card">
      <h2>{t('dashboard.capabilities')}</h2>
      <dl class="facts">
        {#each capKeys as key (key)}
          <dt>{t(`dashboard.cap.${key}`)}</dt>
          <dd class={caps[key] ? 'notice' : 'muted'}>{caps[key] ? t('dashboard.cap.yes') : t('dashboard.cap.no')}</dd>
        {/each}
      </dl>
    </section>
  {/if}

  {#if gpus.length > 0}
    <section class="card">
      <h2>{t('dashboard.gpus')}</h2>
      <dl class="facts">
        {#each gpus as g (g.uuid || g.index)}
          <dt>{t('dashboard.gpuIndex', { index: g.index })}</dt>
          <dd>
            {g.name}
            <div class="muted">
              {t('dashboard.gpuValue', {
                used: bytes(g.memory_used_bytes),
                total: bytes(g.memory_total_bytes),
                util: g.utilization_percent,
              })}
            </div>
            <meter min="0" max={g.memory_total_bytes} value={g.memory_used_bytes} aria-label={g.name}></meter>
          </dd>
        {/each}
        <dt>{t('dashboard.gpuDriver')}</dt><dd class="mono">{gpus[0]!.driver_version}</dd>
      </dl>
    </section>
  {/if}

  {#if storageLoaded}
    <section class="card">
      <h2>{t('dashboard.storage')}</h2>
      {#if pools.length === 0}
        <p class="error">{t('dashboard.storageNone')}</p>
      {:else}
        <dl class="facts">
          {#each pools as p (p.name)}
            <dt>{p.name}</dt>
            {#if p.available}
              <dd>
                {t('dashboard.storageValue', { used: bytes(p.used_bytes), free: bytes(p.available_bytes) })}
                <meter
                  min="0"
                  max={p.used_bytes + p.available_bytes}
                  value={p.used_bytes}
                  aria-label={p.name}
                ></meter>
              </dd>
            {:else}
              <dd class="error">{t('dashboard.storageUnavailable', { reason: p.error ?? '' })}</dd>
            {/if}
          {/each}
        </dl>
      {/if}
    </section>
  {/if}

  <section class="card">
    <h2><a href="#/containers">{t('dashboard.containers')}</a></h2>
    <p>{t('dashboard.containersValue', { running: running.length, total: containers.length })}</p>
    <ul class="plain">
      {#each running as c (c.name)}
        <li>
          <a href={`#/containers/${encodeURIComponent(c.name)}`}>{c.name}</a>
          <StateBadge state={c.state} />
          <span class="mono muted">{c.ipv4[0] ?? ''}</span>
        </li>
      {/each}
    </ul>
  </section>
</div>

<MetricsPanel />

<section class="card jobs">
  <h2>{t('dashboard.recentJobs')}</h2>
  {#if jobs.length === 0}
    <p class="muted">{t('dashboard.noJobs')}</p>
  {:else}
    <table class="responsive">
      <tbody>
        {#each jobs as job (job.id)}
          <tr>
            <td>{jobTitle(job)}</td>
            <td data-status={job.status}>{t(`jobs.status.${job.status}`)}</td>
            <td class="muted">{dateTime(job.created_at)}</td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
</section>

<style>
  /* Wider cards than the default grid, so kernel and version strings fit. */
  .cards {
    grid-template-columns: repeat(auto-fit, minmax(min(22rem, 100%), 1fr));
  }
  meter {
    inline-size: 100%;
    margin-block-start: 0.75rem;
  }
  .plain {
    list-style: none;
    padding: 0;
    margin: 0;
    display: grid;
    gap: 0.3rem;
  }
  .plain li {
    display: flex;
    gap: 0.6rem;
    align-items: center;
  }
  .jobs {
    margin-block-start: 1rem;
  }
  td[data-status='failed'] {
    color: var(--bad);
  }
  td[data-status='succeeded'] {
    color: var(--ok);
  }
</style>
