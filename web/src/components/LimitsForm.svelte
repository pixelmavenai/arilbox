<script lang="ts">
  import { untrack } from 'svelte';
  import { activity } from '../lib/activity.svelte';
  import { api, errorText, type Container } from '../lib/api';
  import { t } from '../lib/i18n';

  let { container }: { container: Container } = $props();

  // The form starts from the container's current values; it is not reset
  // by the 5-second refresh while the user edits.
  const initial = untrack(() => container);
  let cores = $state(initial.limits.cores);
  let memory = $state(initial.limits.memory_mb);
  let swap = $state(initial.limits.swap_mb);
  let disk = $state(initial.limits.disk_gb);
  let pids = $state(initial.limits.pids_max);
  let autostart = $state(initial.autostart);
  let description = $state(initial.description);
  let error = $state('');
  let busy = $state(false);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const { job_id } = await api.updateContainer(container.name, {
        limits: {
          cores: Number(cores) || 0,
          memory_mb: Number(memory) || 0,
          swap_mb: Number(swap) || 0,
          disk_gb: Number(disk) || 0,
          pids_max: Number(pids) || 0,
        },
        autostart,
        description,
      });
      void activity.track(job_id);
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }
</script>

<form class="card" onsubmit={submit}>
  <h2>{t('limits.title')}</h2>
  <p class="help">{t('limits.live')}</p>
  <div class="grid2">
    <div class="field">
      <label for="l-cores">{t('limits.cores')}</label>
      <input id="l-cores" type="number" min="0" max="1024" bind:value={cores} />
    </div>
    <div class="field">
      <label for="l-mem">{t('limits.memory')}</label>
      <input id="l-mem" type="number" min="0" step="64" bind:value={memory} />
    </div>
    <div class="field">
      <label for="l-swap">{t('limits.swap')}</label>
      <input id="l-swap" type="number" min="0" step="64" bind:value={swap} />
    </div>
    <div class="field">
      <label for="l-disk">{t('limits.disk')}</label>
      <input id="l-disk" type="number" min="0" bind:value={disk} />
    </div>
    <div class="field">
      <label for="l-pids">{t('limits.pids')}</label>
      <input id="l-pids" type="number" min="0" bind:value={pids} />
    </div>
  </div>
  <div class="field check">
    <input id="l-auto" type="checkbox" bind:checked={autostart} />
    <label for="l-auto">{t('create.autostart')}</label>
  </div>
  <div class="field">
    <label for="l-desc">{t('create.description')}</label>
    <textarea id="l-desc" rows="2" maxlength="1024" bind:value={description}></textarea>
  </div>
  {#if error}<p class="error" role="alert">{error}</p>{/if}
  <button type="submit" class="primary" disabled={busy}>{t('limits.save')}</button>
</form>

<style>
  .grid2 {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr));
    gap: 0 1rem;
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
</style>
