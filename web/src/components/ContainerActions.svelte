<script lang="ts">
  import { activity } from '../lib/activity.svelte';
  import { api, errorText, type Container } from '../lib/api';
  import { t } from '../lib/i18n';

  let { container, ondeleted }: { container: Container; ondeleted?: () => void } = $props();

  let error = $state('');
  let busy = $state(false);

  const running = $derived(container.state === 'running');
  const stopped = $derived(container.state === 'stopped' || container.state === 'error');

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

  async function remove() {
    const msg = running
      ? t('action.confirmForceDelete', { name: container.name })
      : t('action.confirmDelete', { name: container.name });
    if (!window.confirm(msg)) return;
    if (await run(() => api.deleteContainer(container.name, running))) ondeleted?.();
  }
</script>

<div class="actions">
  {#if stopped}
    <button type="button" disabled={busy} onclick={() => run(() => api.startContainer(container.name))}>
      {t('action.start')}
    </button>
  {/if}
  {#if running}
    <button type="button" disabled={busy} onclick={() => run(() => api.stopContainer(container.name))}>
      {t('action.stop')}
    </button>
    <button type="button" disabled={busy} onclick={() => run(() => api.restartContainer(container.name))}>
      {t('action.restart')}
    </button>
  {/if}
  <button type="button" class="danger" disabled={busy} onclick={remove}>{t('action.delete')}</button>
</div>
{#if error}<p class="error" role="alert">{error}</p>{/if}
