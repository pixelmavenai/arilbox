<script lang="ts">
  import { activity } from '../lib/activity.svelte';
  import { api, errorText, validContainerName, type AppSetting, type CatalogApp, type CatalogDetail } from '../lib/api';
  import { t } from '../lib/i18n';

  let { app, nvidia, onclose }: { app: CatalogApp; nvidia: boolean; onclose: () => void } = $props();

  let dialog: HTMLDialogElement;
  let detail = $state<CatalogDetail | null>(null);
  // svelte-ignore state_referenced_locally
  let name = $state(app.id);
  let values = $state<Record<string, string | number | boolean>>({});
  let error = $state('');
  let busy = $state(false);
  let touched = $state(false);

  const nameOK = $derived(validContainerName(name));
  const missing = $derived(
    (detail?.settings ?? []).filter((s) => s.required && !s.generate && s.type !== 'bool' && String(values[s.key] ?? '') === ''),
  );

  $effect(() => {
    dialog.showModal();
    void (async () => {
      try {
        const d = await api.catalogApp(app.id);
        const v: Record<string, string | number | boolean> = {};
        for (const s of d.settings) v[s.key] = s.default ?? (s.type === 'bool' ? false : s.type === 'number' ? 0 : '');
        values = v;
        detail = d;
      } catch (err) {
        error = errorText(err);
      }
    })();
  });

  // Empty secrets that the app generates are left out, so the daemon
  // generates them.
  function payload(settings: AppSetting[]): Record<string, string | number | boolean> {
    const out: Record<string, string | number | boolean> = {};
    for (const s of settings) {
      const v = values[s.key];
      if (s.type === 'secret' && s.generate && v === '') continue;
      if (s.type === 'number') out[s.key] = Number(v);
      else if (s.type === 'string' && typeof v === 'string') out[s.key] = v.trim(); // pasted URLs often carry a tab or space
      else out[s.key] = v!;
    }
    return out;
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    touched = true;
    if (!detail || !nameOK || missing.length > 0) return;
    busy = true;
    error = '';
    try {
      const { job_id } = await api.installApp(app.id, name, payload(detail.settings));
      void activity.track(job_id);
      dialog.close();
      location.hash = '#/apps';
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }
</script>

<dialog bind:this={dialog} onclose={onclose} aria-labelledby="install-title">
  <form onsubmit={submit} novalidate>
    <h2 id="install-title">{t('install.title', { app: app.name })}</h2>

    <div class="field">
      <label for="i-name">{t('install.name')}</label>
      <input
        id="i-name"
        bind:value={name}
        autocomplete="off"
        spellcheck="false"
        maxlength="63"
        aria-invalid={touched && !nameOK}
        aria-describedby="i-name-help"
      />
      <div class="help" id="i-name-help">{touched && !nameOK ? t('create.invalidName') : t('install.nameHelp')}</div>
    </div>

    {#if detail}
      {#each detail.settings as s (s.key)}
        {@const id = `i-set-${s.key}`}
        {#if s.type === 'bool'}
          <div class="field check">
            <input {id} type="checkbox" bind:checked={values[s.key] as boolean} />
            <label for={id}>{s.label}</label>
          </div>
        {:else}
          <div class="field">
            <label for={id}>{s.label}{s.required ? ' *' : ''}</label>
            {#if s.type === 'select'}
              <select {id} bind:value={values[s.key]}>
                {#each s.options ?? [] as o (o)}<option value={o}>{o}</option>{/each}
              </select>
            {:else if s.type === 'number'}
              <input {id} type="number" bind:value={values[s.key]} />
            {:else if s.type === 'secret'}
              <input {id} type="password" autocomplete="new-password" bind:value={values[s.key]} aria-describedby={`${id}-help`} />
            {:else}
              <input {id} bind:value={values[s.key]} spellcheck="false" aria-describedby={`${id}-help`} />
            {/if}
            <div class="help" id={`${id}-help`}>
              {s.help ?? ''}{s.type === 'secret' && s.generate ? ' ' + t('install.generated') : ''}
            </div>
            {#if touched && missing.includes(s)}<p class="error">{t('install.required')}</p>{/if}
          </div>
        {/if}
      {/each}

      <p class="muted small">
        {t('install.summary', {
          images: detail.images.length,
          volumes: detail.volumes.length,
        })}
        {#if detail.gpu !== 'none'}{nvidia ? t('install.withGPU') : t('install.withoutGPU')}{/if}
      </p>
      {#if detail.third_party}<p class="notice small">{t('catalog.thirdPartyHelp')}</p>{/if}
      <p class="muted small">{t('install.firstTime')}</p>
    {:else if !error}
      <p class="muted">{t('app.loading')}</p>
    {/if}

    {#if error}<p class="error" role="alert">{error}</p>{/if}

    <div class="actions">
      <button type="submit" class="primary" disabled={busy || !detail}>{t('install.submit')}</button>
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
    inline-size: min(34rem, 95vw);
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
  .small {
    font-size: 0.85rem;
  }
</style>
