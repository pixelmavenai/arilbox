<script lang="ts">
  import { activity } from '../lib/activity.svelte';
  import { api, errorText, validContainerName, validMountPath, validVolumeName } from '../lib/api';
  import { t } from '../lib/i18n';

  let { onclose }: { onclose: () => void } = $props();

  // The SPEC §5.5 template allow-list.
  const templates = ['debian/13', 'ubuntu/24.04', 'almalinux/10', 'alpine/edge'];

  let dialog: HTMLDialogElement;
  let name = $state('');
  let template = $state('debian/13');
  let cores = $state(1);
  let memory = $state(1024);
  let disk = $state(0);
  let volumes = $state<{ name: string; size: number; mount: string }[]>([]);
  let autostart = $state(false);
  let gpu = $state(false);
  let nvidia = $state(false);
  let description = $state('');
  let error = $state('');
  let busy = $state(false);
  let touched = $state(false);

  const nameOK = $derived(validContainerName(name));
  // Index (1-based) of the first invalid volume, or 0.
  const badVolume = $derived(volumes.findIndex((v) => !validVolumeName(v.name) || !validMountPath(v.mount)) + 1);

  $effect(() => {
    dialog.showModal();
    api.capabilities().then(
      (c) => (nvidia = c.nvidia),
      () => (nvidia = false),
    );
  });

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    touched = true;
    if (!nameOK || badVolume) return;
    const [distro = '', release = ''] = template.split('/');
    busy = true;
    error = '';
    try {
      const { job_id } = await api.createContainer({
        name,
        template: { distro, release },
        limits: { cores: Number(cores) || 0, memory_mb: Number(memory) || 0, disk_gb: Number(disk) || 0 },
        volumes: volumes.map((v) => ({ name: v.name, size_gb: Number(v.size) || 0, mount: v.mount })),
        autostart,
        description,
        ...(gpu ? { gpu: true } : {}),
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

    <div class="field">
      <label for="c-disk">{t('create.disk')}</label>
      <input id="c-disk" type="number" min="0" bind:value={disk} aria-describedby="c-disk-help" />
      <div class="help" id="c-disk-help">{t('create.diskHelp')}</div>
    </div>

    <fieldset class="field">
      <legend>{t('create.volumes')}</legend>
      <div class="help">{t('create.volumesHelp')}</div>
      {#each volumes as v, i (i)}
        <div class="vol">
          <input aria-label={t('create.volumeName')} placeholder={t('create.volumeName')} bind:value={v.name} spellcheck="false" />
          <input aria-label={t('create.volumeSize')} title={t('create.volumeSize')} type="number" min="0" bind:value={v.size} />
          <input aria-label={t('create.volumeMount')} placeholder={t('create.volumeMount')} class="mono" bind:value={v.mount} spellcheck="false" />
          <button type="button" aria-label={t('create.removeVolume', { n: i + 1 })} onclick={() => volumes.splice(i, 1)}>×</button>
        </div>
      {/each}
      {#if touched && badVolume}<p class="error">{t('create.invalidVolume', { n: badVolume })}</p>{/if}
      <button type="button" onclick={() => volumes.push({ name: '', size: 0, mount: '' })}>{t('create.addVolume')}</button>
    </fieldset>

    {#if nvidia}
      <div class="field check">
        <input id="c-gpu" type="checkbox" bind:checked={gpu} aria-describedby="c-gpu-help" />
        <label for="c-gpu">{t('create.gpu')}</label>
      </div>
      <div class="help" id="c-gpu-help">{t('create.gpuHelp')}</div>
    {/if}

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
  fieldset {
    border: 1px solid var(--border);
    border-radius: var(--radius);
    padding: 0.75rem;
  }
  legend {
    font-weight: 600;
    padding-inline: 0.25rem;
  }
  .vol {
    display: grid;
    grid-template-columns: 2fr 1fr 3fr auto;
    gap: 0.4rem;
    margin-block: 0.5rem;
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
