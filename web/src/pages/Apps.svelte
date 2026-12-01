<script lang="ts">
  import StateBadge from '../components/StateBadge.svelte';
  import UninstallDialog from '../components/UninstallDialog.svelte';
  import { activity } from '../lib/activity.svelte';
  import { api, errorText, iconURL, type InstalledApp } from '../lib/api';
  import { t } from '../lib/i18n';

  let apps = $state<InstalledApp[] | null>(null);
  let error = $state('');
  let busy = $state('');
  let removing = $state<InstalledApp | null>(null);

  async function load() {
    try {
      apps = (await api.apps()).apps;
      error = '';
    } catch (err) {
      error = errorText(err);
    }
  }

  $effect(() => {
    void activity.finished;
    void load();
    const timer = setInterval(load, 10000);
    return () => clearInterval(timer);
  });

  async function update(a: InstalledApp) {
    if (!window.confirm(t('apps.confirmUpdate', { name: a.name, from: a.version, to: a.available_version }))) return;
    busy = a.name;
    error = '';
    try {
      const { job_id } = await api.updateApp(a.name);
      void activity.track(job_id);
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = '';
    }
  }
</script>

<div class="head">
  <h1>{t('apps.title')}</h1>
  <a class="button primary" href="#/catalog">{t('apps.browse')}</a>
</div>

{#if error}<p class="error" role="alert">{error}</p>{/if}

{#if apps === null}
  <p class="muted">{t('app.loading')}</p>
{:else if apps.length === 0}
  <p class="muted">{t('apps.empty')}</p>
{:else}
  <div class="card">
    <table class="responsive">
      <thead>
        <tr>
          <th>{t('apps.name')}</th>
          <th>{t('apps.version')}</th>
          <th>{t('apps.state')}</th>
          <th>{t('apps.health')}</th>
          <th>{t('apps.url')}</th>
          <th>{t('containers.actions')}</th>
        </tr>
      </thead>
      <tbody>
        {#each apps as a (a.name)}
          <tr>
            <td data-label={t('apps.name')}>
              <div class="name">
                <img src={iconURL(a.app_id)} alt="" width="24" height="24" onerror={(e) => ((e.currentTarget as HTMLImageElement).hidden = true)} />
                <div>
                  <a href={`#/containers/${encodeURIComponent(a.name)}`}>{a.name}</a>
                  <div class="muted small">{a.app_name}</div>
                </div>
              </div>
            </td>
            <td data-label={t('apps.version')}>
              {a.version}
              {#if a.update_available}
                <div class="notice small">{t('apps.updateAvailable', { version: a.available_version })}</div>
              {/if}
            </td>
            <td data-label={t('apps.state')}><StateBadge state={a.state} /></td>
            <td data-label={t('apps.health')}><span class="health" data-health={a.health}>{t(`apps.healthValue.${a.health}`)}</span></td>
            <td data-label={t('apps.url')}>
              {#if a.url && a.state === 'running'}
                <a class="mono" href={a.url} target="_blank" rel="noopener noreferrer">{a.url}</a>
              {:else}
                <span class="muted">—</span>
              {/if}
            </td>
            <td data-label={t('containers.actions')}>
              <div class="actions">
                {#if a.update_available}
                  <button type="button" disabled={busy === a.name || a.state !== 'running'} onclick={() => update(a)}>{t('apps.update')}</button>
                {/if}
                <button type="button" class="danger" onclick={() => (removing = a)}>{t('apps.uninstall')}</button>
              </div>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
  <p class="muted small">{t('apps.internalNote')}</p>
{/if}

{#if removing}
  <UninstallDialog app={removing} onclose={() => (removing = null)} />
{/if}

<style>
  .head {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 1rem;
    flex-wrap: wrap;
    margin-block-end: 1rem;
  }
  .head h1 {
    margin: 0;
  }
  .name {
    display: flex;
    gap: 0.5rem;
    align-items: center;
  }
  .small {
    font-size: 0.85rem;
  }
  .health {
    white-space: nowrap;
  }
  .health[data-health='healthy'] {
    color: var(--ok);
  }
  .health[data-health='unhealthy'] {
    color: var(--bad);
  }
  .health[data-health='stopped'],
  .health[data-health='unknown'] {
    color: var(--muted);
  }
</style>
