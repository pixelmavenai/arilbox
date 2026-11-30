<script lang="ts">
  import { activity } from '../lib/activity.svelte';
  import { api, errorText, validSnapshotName, type Container, type Snapshot } from '../lib/api';
  import { bytes, dateTime } from '../lib/format';
  import { t } from '../lib/i18n';

  let { container }: { container: Container } = $props();

  let snapshots = $state<Snapshot[] | null>(null);
  let error = $state('');
  let name = $state('');
  let includeVolumes = $state(true);
  let busy = $state(false);
  let touched = $state(false);

  const nameOK = $derived(validSnapshotName(name));

  async function load() {
    try {
      snapshots = (await api.snapshots(container.name)).snapshots;
    } catch (err) {
      error = errorText(err);
    }
  }

  $effect(() => {
    void activity.finished;
    void load();
  });

  async function run(fn: () => Promise<{ job_id: string }>) {
    busy = true;
    error = '';
    try {
      const { job_id } = await fn();
      void activity.track(job_id);
      return true;
    } catch (err) {
      error = errorText(err);
      return false;
    } finally {
      busy = false;
    }
  }

  async function create(e: SubmitEvent) {
    e.preventDefault();
    touched = true;
    if (!nameOK) return;
    if (await run(() => api.createSnapshot(container.name, name, includeVolumes))) {
      name = '';
      touched = false;
    }
  }

  async function restore(snap: string) {
    if (!window.confirm(t('snapshots.confirmRestore', { name: container.name, snap }))) return;
    const list = snapshots ?? [];
    const newer = list.slice(list.findIndex((s) => s.name === snap) + 1).map((s) => s.name);
    if (newer.length > 0 && !window.confirm(t('snapshots.confirmDiscard', { snap, newer: newer.join(', ') }))) return;
    await run(() => api.restoreSnapshot(container.name, snap, newer.length > 0));
  }

  async function remove(snap: string) {
    if (!window.confirm(t('snapshots.confirmDelete', { snap }))) return;
    await run(() => api.deleteSnapshot(container.name, snap));
  }

  function contents(s: Snapshot): string {
    return s.volumes.length > 0 ? t('snapshots.withVolumes', { volumes: s.volumes.join(', ') }) : t('snapshots.rootOnly');
  }
</script>

<form class="card create" onsubmit={create} novalidate>
  <div class="field grow">
    <label for="s-name">{t('snapshots.name')}</label>
    <input
      id="s-name"
      bind:value={name}
      maxlength="63"
      spellcheck="false"
      autocomplete="off"
      aria-invalid={touched && !nameOK}
      aria-describedby="s-name-help"
    />
    <div class="help" id="s-name-help">{touched && !nameOK ? t('snapshots.invalidName') : t('snapshots.nameHelp')}</div>
  </div>
  {#if container.volumes.length > 0}
    <div class="field check">
      <input id="s-vols" type="checkbox" bind:checked={includeVolumes} />
      <label for="s-vols">{t('snapshots.includeVolumes')}</label>
    </div>
  {/if}
  <button type="submit" class="primary" disabled={busy}>{t('snapshots.create')}</button>
</form>

{#if error}<p class="error" role="alert">{error}</p>{/if}

{#if snapshots === null}
  <p class="muted">{t('app.loading')}</p>
{:else if snapshots.length === 0}
  <p class="muted">{t('snapshots.empty')}</p>
{:else}
  <div class="card">
    <table class="responsive">
      <thead>
        <tr>
          <th>{t('snapshots.name')}</th>
          <th>{t('snapshots.created')}</th>
          <th>{t('snapshots.contents')}</th>
          <th>{t('snapshots.used')}</th>
          <th>{t('containers.actions')}</th>
        </tr>
      </thead>
      <tbody>
        {#each snapshots as s (s.name)}
          <tr>
            <td data-label={t('snapshots.name')} class="mono">{s.name}</td>
            <td data-label={t('snapshots.created')}>{dateTime(s.created_at)}</td>
            <td data-label={t('snapshots.contents')}>{contents(s)}</td>
            <td data-label={t('snapshots.used')}>{bytes(s.used_bytes)}</td>
            <td data-label={t('containers.actions')}>
              <div class="actions">
                <button type="button" disabled={busy} onclick={() => restore(s.name)}>{t('snapshots.restore')}</button>
                <button type="button" class="danger" disabled={busy} onclick={() => remove(s.name)}>{t('action.delete')}</button>
              </div>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{/if}

<style>
  .create {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-end;
    gap: 0 1rem;
    margin-block-end: 1rem;
  }
  .grow {
    flex: 1 1 14rem;
  }
  .check {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
  .check label {
    margin: 0;
    font-weight: normal;
  }
  .create button {
    margin-block-end: 1rem;
  }
</style>
