<script lang="ts">
  import { activity } from '../lib/activity.svelte';
  import { api, errorText, type Container } from '../lib/api';
  import { t } from '../lib/i18n';

  let { container, onclose, ondeleted }: { container: Container; onclose: () => void; ondeleted?: () => void } =
    $props();

  let dialog: HTMLDialogElement;
  // Keeping volumes is the safe default: their data survives.
  let keepVolumes = $state(true);
  let error = $state('');
  let busy = $state(false);

  const running = $derived(container.state === 'running');

  $effect(() => {
    dialog.showModal();
  });

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const { job_id } = await api.deleteContainer(container.name, running, keepVolumes);
      void activity.track(job_id);
      dialog.close();
      ondeleted?.();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }
</script>

<dialog bind:this={dialog} onclose={onclose} aria-labelledby="delete-title">
  <form onsubmit={submit}>
    <h2 id="delete-title">{t('delete.title')}</h2>
    <p>
      {running
        ? t('action.confirmForceDelete', { name: container.name })
        : t('action.confirmDelete', { name: container.name })}
    </p>
    {#if container.volumes.length > 0}
      <div class="field check">
        <input id="d-keep" type="checkbox" bind:checked={keepVolumes} />
        <label for="d-keep">{t('delete.keepVolumes')}</label>
      </div>
    {/if}
    {#if error}<p class="error" role="alert">{error}</p>{/if}
    <div class="actions">
      <button type="submit" class="danger" disabled={busy}>{t('delete.submit')}</button>
      <button type="button" onclick={() => dialog.close()}>{t('action.cancel')}</button>
    </div>
  </form>
</dialog>

<style>
  dialog {
    border: 1px solid var(--border);
    border-radius: var(--radius);
    background: var(--surface);
    color: var(--text);
    inline-size: min(30rem, 95vw);
    padding: 1.25rem;
  }
  dialog::backdrop {
    background: rgb(0 0 0 / 0.4);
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
