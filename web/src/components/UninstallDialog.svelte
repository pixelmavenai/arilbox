<script lang="ts">
  import { activity } from '../lib/activity.svelte';
  import { api, errorText, type InstalledApp } from '../lib/api';
  import { t } from '../lib/i18n';

  let { app, onclose }: { app: InstalledApp; onclose: () => void } = $props();

  let dialog: HTMLDialogElement;
  // Keeping data is the safe default: a reinstall with the same name reuses it.
  let keepData = $state(true);
  let error = $state('');
  let busy = $state(false);

  $effect(() => {
    dialog.showModal();
  });

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const { job_id } = await api.uninstallApp(app.name, keepData);
      void activity.track(job_id);
      dialog.close();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }
</script>

<dialog bind:this={dialog} onclose={onclose} aria-labelledby="uninstall-title">
  <form onsubmit={submit}>
    <h2 id="uninstall-title">{t('uninstall.title', { name: app.name })}</h2>
    <p>{t('uninstall.text', { app: app.app_name, name: app.name })}</p>
    <div class="field check">
      <input id="u-keep" type="checkbox" bind:checked={keepData} />
      <label for="u-keep">{t('uninstall.keepData')}</label>
    </div>
    <div class="help">{keepData ? t('uninstall.keepHelp') : t('uninstall.dropHelp')}</div>
    {#if error}<p class="error" role="alert">{error}</p>{/if}
    <div class="actions">
      <button type="submit" class="danger" disabled={busy}>{t('uninstall.submit')}</button>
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
