<script lang="ts">
  import { activity } from '../lib/activity.svelte';
  import { api, errorText, validContainerName } from '../lib/api';
  import { t } from '../lib/i18n';

  let { onclose }: { onclose: () => void } = $props();

  // The SPEC §5.5 template allow-list.
  const templates = ['debian/13', 'ubuntu/24.04', 'almalinux/10', 'alpine/edge'];

  let dialog: HTMLDialogElement;
  let name = $state('');
  let template = $state('debian/13');
  let cores = $state(1);
  let memory = $state(1024);
  let autostart = $state(false);
  let description = $state('');
  let error = $state('');
  let busy = $state(false);
  let touched = $state(false);

  const nameOK = $derived(validContainerName(name));

  $effect(() => {
    dialog.showModal();
  });

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    touched = true;
    if (!nameOK) return;
    const [distro = '', release = ''] = template.split('/');
    busy = true;
    error = '';
    try {
      const { job_id } = await api.createContainer({
        name,
        template: { distro, release },
        limits: { cores: Number(cores) || 0, memory_mb: Number(memory) || 0 },
        autostart,
        description,
      });
      void activity.track(job_id);
      dialog.close();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }
</script>

<dialog bind:this={dialog} onclose={onclose} aria-labelledby="create-title">
  <form onsubmit={submit} novalidate>
    <h2 id="create-title">{t('create.title')}</h2>

    <div class="field">
      <label for="c-name">{t('create.name')}</label>
      <input
        id="c-name"
        bind:value={name}
        autocomplete="off"
        spellcheck="false"
        maxlength="63"
        required
        aria-invalid={touched && !nameOK}
        aria-describedby="c-name-help"
      />
      <div class="help" id="c-name-help">
        {touched && !nameOK ? t('create.invalidName') : t('create.nameHelp')}
      </div>
    </div>

    <div class="field">
      <label for="c-template">{t('create.template')}</label>
      <select id="c-template" bind:value={template}>
        {#each templates as tpl (tpl)}
          <option value={tpl}>{tpl}</option>
        {/each}
      </select>
    </div>

    <div class="row">
      <div class="field">
        <label for="c-cores">{t('create.cores')}</label>
        <input id="c-cores" type="number" min="0" max="1024" bind:value={cores} aria-describedby="c-cores-help" />
        <div class="help" id="c-cores-help">{t('create.coresHelp')}</div>
      </div>
      <div class="field">
        <label for="c-mem">{t('create.memory')}</label>
        <input id="c-mem" type="number" min="0" step="64" bind:value={memory} aria-describedby="c-mem-help" />
        <div class="help" id="c-mem-help">{t('create.memoryHelp')}</div>
      </div>
    </div>

    <div class="field check">
      <input id="c-auto" type="checkbox" bind:checked={autostart} />
      <label for="c-auto">{t('create.autostart')}</label>
    </div>

    <div class="field">
      <label for="c-desc">{t('create.description')}</label>
      <textarea id="c-desc" rows="2" maxlength="1024" bind:value={description}></textarea>
    </div>

    {#if error}<p class="error" role="alert">{error}</p>{/if}

    <div class="actions">
      <button type="submit" class="primary" disabled={busy}>{t('create.submit')}</button>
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
    inline-size: min(32rem, 95vw);
    padding: 1.25rem;
  }
  dialog::backdrop {
    background: rgb(0 0 0 / 0.4);
  }
  .row {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 1rem;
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
