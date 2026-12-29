<script lang="ts">
  import { api, errorText, type ApiToken } from '../lib/api';
  import { dateTime } from '../lib/format';
  import { t } from '../lib/i18n';

  let tokens = $state<ApiToken[] | null>(null);
  let name = $state('');
  let days = $state('90');
  let secret = $state('');
  let copied = $state(false);
  let error = $state('');
  let busy = $state(false);

  async function load() {
    try {
      tokens = (await api.tokens()).tokens;
    } catch (err) {
      error = errorText(err);
    }
  }

  $effect(() => {
    void load();
  });

  async function create(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    secret = '';
    copied = false;
    const n = name.trim();
    if (n === '') {
      error = t('tokens.nameRequired');
      return;
    }
    const d = Number(days);
    const expires = d > 0 ? new Date(Date.now() + d * 86400_000).toISOString() : null;
    busy = true;
    try {
      secret = (await api.createToken(n, expires)).secret;
      name = '';
      await load();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }

  async function copy() {
    try {
      await navigator.clipboard.writeText(secret);
      copied = true;
    } catch {
      copied = false; // no clipboard access (e.g. plain HTTP): the user selects it by hand
    }
  }

  async function revoke(tok: ApiToken) {
    if (!window.confirm(t('tokens.confirmRevoke', { name: tok.name }))) return;
    error = '';
    busy = true;
    try {
      await api.deleteToken(tok.id);
      await load();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }
</script>

<section class="card tokens">
  <h2>{t('tokens.title')}</h2>
  <p class="help">{t('tokens.help')}</p>

  <form class="create" onsubmit={create} novalidate>
    <div class="field grow">
      <label for="tok-name">{t('tokens.name')}</label>
      <input id="tok-name" bind:value={name} maxlength="64" spellcheck="false" aria-describedby="tok-name-help" />
      <div class="help" id="tok-name-help">{t('tokens.nameHelp')}</div>
    </div>
    <div class="field">
      <label for="tok-exp">{t('tokens.expires')}</label>
      <select id="tok-exp" bind:value={days}>
        <option value="30">{t('tokens.days', { n: 30 })}</option>
        <option value="90">{t('tokens.days', { n: 90 })}</option>
        <option value="365">{t('tokens.days', { n: 365 })}</option>
        <option value="0">{t('tokens.never')}</option>
      </select>
    </div>
    <button type="submit" class="primary" disabled={busy}>{t('tokens.create')}</button>
  </form>

  {#if secret}
    <div class="notice secret" role="status">
      <p>{t('tokens.shownOnce')}</p>
      <code class="mono">{secret}</code>
      <button type="button" onclick={copy}>{copied ? t('tokens.copied') : t('tokens.copy')}</button>
    </div>
  {/if}
  {#if error}<p class="error" role="alert">{error}</p>{/if}

  {#if tokens === null}
    <p class="muted">{t('app.loading')}</p>
  {:else if tokens.length === 0}
    <p class="muted">{t('tokens.empty')}</p>
  {:else}
    <table class="responsive">
      <thead>
        <tr>
          <th>{t('tokens.name')}</th>
          <th>{t('tokens.created')}</th>
          <th>{t('tokens.lastUsed')}</th>
          <th>{t('tokens.expires')}</th>
          <th>{t('containers.actions')}</th>
        </tr>
      </thead>
      <tbody>
        {#each tokens as tok (tok.id)}
          <tr>
            <td data-label={t('tokens.name')}>{tok.name}</td>
            <td data-label={t('tokens.created')}>{dateTime(tok.created_at)}</td>
            <td data-label={t('tokens.lastUsed')}>{tok.last_used_at ? dateTime(tok.last_used_at) : t('tokens.neverUsed')}</td>
            <td data-label={t('tokens.expires')}>
              {#if tok.expired}<span class="error">{t('tokens.expired')}</span>
              {:else}{tok.expires_at ? dateTime(tok.expires_at) : t('tokens.never')}{/if}
            </td>
            <td data-label={t('containers.actions')}>
              <button type="button" class="danger" disabled={busy} onclick={() => revoke(tok)}>{t('tokens.revoke')}</button>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
</section>

<style>
  .tokens {
    margin-block-start: 1rem;
  }
  .create {
    display: flex;
    flex-wrap: wrap;
    gap: 0.75rem;
    align-items: flex-end;
  }
  .grow {
    flex: 1 1 14rem;
  }
  .secret {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
    align-items: center;
  }
  .secret p {
    flex-basis: 100%;
    margin: 0;
  }
  .secret code {
    overflow-wrap: anywhere;
  }
</style>
