<script lang="ts">
  import Console from '../components/Console.svelte';
  import ContainerActions from '../components/ContainerActions.svelte';
  import LimitsForm from '../components/LimitsForm.svelte';
  import MetricsPanel from '../components/MetricsPanel.svelte';
  import Snapshots from '../components/Snapshots.svelte';
  import StateBadge from '../components/StateBadge.svelte';
  import { activity } from '../lib/activity.svelte';
  import { api, errorText, type Container } from '../lib/api';
  import { bytes, dateTime, duration } from '../lib/format';
  import { t } from '../lib/i18n';
  import { href } from '../lib/router';

  let { name, tab }: { name: string; tab: 'overview' | 'snapshots' | 'console' | 'log' } = $props();

  let c = $state<Container | null>(null);
  let error = $state('');
  let log = $state<string[] | null>(null);
  let logError = $state('');

  async function load() {
    try {
      c = await api.container(name);
      error = '';
    } catch (err) {
      error = errorText(err);
    }
  }

  async function loadLog() {
    try {
      log = (await api.containerLog(name)).lines;
      logError = '';
    } catch (err) {
      logError = errorText(err);
    }
  }

  $effect(() => {
    void activity.finished;
    void name;
    void load();
    const timer = setInterval(load, 5000);
    return () => clearInterval(timer);
  });

  $effect(() => {
    if (tab === 'log') void loadLog();
  });

  const tabs = ['overview', 'snapshots', 'console', 'log'] as const;

  // Under a minute, one decimal: an idle container uses well under a second,
  // and "0 s" looked like a missing value.
  function cpuTime(seconds: number): string {
    return seconds < 60 ? t('time.seconds', { n: seconds.toFixed(1) }) : duration(seconds);
  }

  function limitsText(x: Container): string {
    const cores = x.limits.cores > 0 ? String(x.limits.cores) : t('detail.unlimited');
    const memory = x.limits.memory_mb > 0 ? bytes(x.limits.memory_mb * 1024 * 1024) : t('detail.unlimited');
    return t('detail.limitsValue', { cores, memory });
  }
</script>

<p><a href="#/containers">← {t('detail.back')}</a></p>

{#if error}<p class="error" role="alert">{error}</p>{/if}

{#if c}
  <div class="head">
    <h1>{c.name}</h1>
    <StateBadge state={c.state} />
    <div class="spacer"></div>
    <ContainerActions container={c} ondeleted={() => (location.hash = '#/containers')} />
  </div>

  <nav class="tabs" aria-label={c.name}>
    {#each tabs as tb (tb)}
      <a href={href({ name: 'container', container: name, tab: tb })} aria-current={tab === tb ? 'page' : undefined}>
        {t(`detail.${tb}`)}
      </a>
    {/each}
  </nav>

  {#if tab === 'overview'}
    <section class="card">
      <dl class="facts">
        <dt>{t('containers.ipv4')}</dt><dd class="mono">{c.ipv4.join(', ') || t('containers.noIP')}</dd>
        <dt>{t('containers.template')}</dt><dd>{c.template}</dd>
        {#if c.app_id}<dt>{t('detail.app')}</dt><dd><a href="#/apps">{c.app_id}</a></dd>{/if}
        <dt>{t('detail.gpu')}</dt>
        <dd>{c.gpu ? (c.gpus.length > 0 ? t('detail.gpuSome', { gpus: c.gpus.join(', ') }) : t('detail.gpuAll')) : t('detail.no')}</dd>
        <dt>{t('detail.limits')}</dt><dd>{limitsText(c)}</dd>
        <dt>{t('containers.memory')}</dt><dd>{c.state === 'running' ? bytes(c.memory_bytes) : '—'}</dd>
        <dt>{t('detail.cpuTime')}</dt><dd>{c.state === 'running' ? cpuTime(c.cpu_usage_ns / 1e9) : '—'}</dd>
        <dt>{t('detail.pid')}</dt><dd class="mono">{c.pid > 0 ? c.pid : '—'}</dd>
        <dt>{t('detail.storage')}</dt><dd>{c.storage}</dd>
        <dt>{t('detail.diskUsed')}</dt>
        <dd>
          {c.disk_used_bytes === undefined
            ? '—'
            : t('detail.diskValue', {
                used: bytes(c.disk_used_bytes),
                quota: c.limits.disk_gb > 0 ? bytes(c.limits.disk_gb * 1024 ** 3) : t('detail.unlimited'),
              })}
        </dd>
        <dt>{t('detail.bridge')}</dt><dd class="mono">{c.bridge}</dd>
        <dt>{t('detail.autostart')}</dt><dd>{c.autostart ? t('detail.yes') : t('detail.no')}</dd>
        <dt>{t('detail.created')}</dt><dd>{dateTime(c.created_at)}</dd>
        {#if c.description}<dt>{t('detail.description')}</dt><dd>{c.description}</dd>{/if}
      </dl>
    </section>
    {#key c.name}
      <MetricsPanel container={c.name} memoryLimit={c.limits.memory_mb * 1024 ** 2} />
    {/key}
    <section class="card">
      <h2>{t('detail.volumes')}</h2>
      {#if c.volumes.length === 0}
        <p class="muted">{t('detail.noVolumes')}</p>
      {:else}
        <dl class="facts">
          {#each c.volumes as v (v.name)}
            <dt class="mono">{v.name}</dt>
            <dd>
              {t('detail.volumeValue', {
                mount: v.mount,
                used: bytes(v.used_bytes),
                size: v.size_gb > 0 ? bytes(v.size_gb * 1024 ** 3) : t('detail.unlimited'),
              })}
            </dd>
          {/each}
        </dl>
      {/if}
    </section>
    {#key c.name}
      <LimitsForm container={c} />
    {/key}
  {:else if tab === 'snapshots'}
    {#key c.name}
      <Snapshots container={c} />
    {/key}
  {:else if tab === 'console'}
    {#if c.state === 'running'}
      {#key name}
        <Console {name} />
      {/key}
    {:else}
      <p class="muted">{t('detail.consoleNotRunning')}</p>
    {/if}
  {:else}
    <section class="card">
      <button type="button" onclick={loadLog}>{t('action.refresh')}</button>
      {#if logError}<p class="error" role="alert">{logError}</p>{/if}
      {#if log && log.length === 0}
        <p class="muted">{t('detail.logEmpty')}</p>
      {:else if log}
        <pre class="mono">{log.join('\n')}</pre>
      {/if}
    </section>
  {/if}
{/if}

<style>
  .head {
    display: flex;
    align-items: center;
    gap: 0.75rem;
    flex-wrap: wrap;
    margin-block-end: 1rem;
  }
  .head h1 {
    margin: 0;
  }
  .spacer {
    flex: 1;
  }
  section.card,
  :global(form.card) {
    margin-block-end: 1rem;
  }
  .tabs {
    display: flex;
    gap: 1rem;
    border-block-end: 1px solid var(--border);
    margin-block-end: 1rem;
  }
  .tabs a {
    text-decoration: none;
    color: var(--muted);
    padding-block: 0.4rem;
  }
  .tabs a[aria-current='page'] {
    color: var(--text);
    border-block-end: 2px solid var(--accent);
  }
  pre {
    overflow: auto;
    max-block-size: 60vh;
    font-size: 0.8rem;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    margin-block: 0.75rem 0;
  }
</style>
