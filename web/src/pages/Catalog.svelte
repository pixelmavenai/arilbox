<script lang="ts">
  import InstallDialog from '../components/InstallDialog.svelte';
  import { api, errorText, iconURL, type CatalogApp } from '../lib/api';
  import { bytes } from '../lib/format';
  import { t } from '../lib/i18n';

  let apps = $state<CatalogApp[] | null>(null);
  let nvidia = $state(false);
  let error = $state('');
  let installing = $state<CatalogApp | null>(null);

  async function load() {
    try {
      const [c, caps] = await Promise.all([api.catalog(), api.capabilities()]);
      apps = c.apps;
      nvidia = caps.nvidia;
      error = '';
    } catch (err) {
      error = errorText(err);
    }
  }

  $effect(() => {
    void load();
  });

  function needs(a: CatalogApp): string {
    return t('catalog.needs', {
      cores: a.resources.cores,
      memory: bytes(a.resources.memory_mb * 1024 * 1024),
      disk: bytes(a.resources.disk_gb * 1024 ** 3),
    });
  }
</script>

<h1>{t('catalog.title')}</h1>
<p class="muted">{t('catalog.intro')}</p>
{#if error}<p class="error" role="alert">{error}</p>{/if}

{#if apps === null}
  <p class="muted">{t('app.loading')}</p>
{:else if apps.length === 0}
  <p class="muted">{t('catalog.empty')}</p>
{:else}
  <ul class="grid apps">
    {#each apps as a (a.id)}
      <li class="card app">
        <div class="top">
          {#if a.has_icon}
            <img src={iconURL(a.id)} alt="" width="48" height="48" />
          {:else}
            <div class="noicon" aria-hidden="true"></div>
          {/if}
          <div>
            <h2>{a.name}</h2>
            <div class="muted small">{t('catalog.version', { version: a.version })} · {a.category}</div>
          </div>
        </div>
        <p>{a.description}</p>
        <div class="badges">
          {#if a.gpu === 'required'}<span class="badge">{t('catalog.gpuRequired')}</span>{/if}
          {#if a.gpu === 'optional'}<span class="badge">{t('catalog.gpuOptional')}</span>{/if}
          {#if a.third_party}<span class="badge warn" title={t('catalog.thirdPartyHelp')}>{t('catalog.thirdParty')}</span>{/if}
        </div>
        <p class="muted small">{needs(a)}</p>
        {#if a.gpu === 'required' && !nvidia}
          <p class="muted small">{t('catalog.noGPU')}</p>
        {/if}
        <button type="button" class="primary" disabled={a.gpu === 'required' && !nvidia} onclick={() => (installing = a)}>
          {t('catalog.install')}
        </button>
      </li>
    {/each}
  </ul>
{/if}

{#if installing}
  <InstallDialog app={installing} {nvidia} onclose={() => (installing = null)} />
{/if}

<style>
  .apps {
    list-style: none;
    padding: 0;
    margin: 0;
    grid-template-columns: repeat(auto-fill, minmax(17rem, 1fr));
  }
  .app {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
  }
  .app p {
    margin: 0;
  }
  .app button {
    margin-block-start: auto;
    align-self: flex-start;
  }
  .top {
    display: flex;
    gap: 0.75rem;
    align-items: center;
  }
  .top h2 {
    margin: 0;
    font-size: 1.1rem;
  }
  .noicon {
    inline-size: 48px;
    block-size: 48px;
    border-radius: 12px;
    background: var(--border);
  }
  .small {
    font-size: 0.85rem;
  }
  .badges {
    display: flex;
    gap: 0.4rem;
    flex-wrap: wrap;
  }
  .badge {
    padding-inline: 0.5rem;
    border-radius: 999px;
    font-size: 0.8rem;
    border: 1px solid var(--border);
    color: var(--muted);
  }
  .badge.warn {
    color: var(--warn);
    border-color: var(--warn);
  }
</style>
