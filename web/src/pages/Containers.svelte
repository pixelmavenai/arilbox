<script lang="ts">
  import ContainerActions from '../components/ContainerActions.svelte';
  import CreateDialog from '../components/CreateDialog.svelte';
  import StateBadge from '../components/StateBadge.svelte';
  import { activity } from '../lib/activity.svelte';
  import { api, errorText, type Container } from '../lib/api';
  import { bytes } from '../lib/format';
  import { t } from '../lib/i18n';

  let containers = $state<Container[] | null>(null);
  let error = $state('');
  let creating = $state(false);

  async function load() {
    try {
      containers = (await api.containers()).containers;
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
</script>

<div class="head">
  <h1>{t('containers.title')}</h1>
  <button type="button" class="primary" onclick={() => (creating = true)}>{t('containers.create')}</button>
</div>

{#if error}<p class="error" role="alert">{error}</p>{/if}

{#if containers === null}
  <p class="muted">{t('app.loading')}</p>
{:else if containers.length === 0}
  <p class="muted">{t('containers.empty')}</p>
{:else}
  <div class="card">
    <table class="responsive">
      <thead>
        <tr>
          <th>{t('containers.name')}</th>
          <th>{t('containers.state')}</th>
          <th>{t('containers.ipv4')}</th>
          <th>{t('containers.template')}</th>
          <th>{t('containers.memory')}</th>
          <th>{t('containers.actions')}</th>
        </tr>
      </thead>
      <tbody>
        {#each containers as c (c.name)}
          <tr>
            <td data-label={t('containers.name')}>
              <a href={`#/containers/${encodeURIComponent(c.name)}`}>{c.name}</a>
            </td>
            <td data-label={t('containers.state')}><StateBadge state={c.state} /></td>
            <td data-label={t('containers.ipv4')} class="mono">{c.ipv4.join(', ') || t('containers.noIP')}</td>
            <td data-label={t('containers.template')}>{c.template}</td>
            <td data-label={t('containers.memory')}>{c.state === 'running' ? bytes(c.memory_bytes) : '—'}</td>
            <td data-label={t('containers.actions')}><ContainerActions container={c} /></td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{/if}

{#if creating}
  <CreateDialog onclose={() => (creating = false)} />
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
</style>
