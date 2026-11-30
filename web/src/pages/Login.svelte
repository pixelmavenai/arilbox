<script lang="ts">
  import { api, errorText } from '../lib/api';
  import { t } from '../lib/i18n';
  import { session } from '../lib/session.svelte';

  let username = $state('');
  let password = $state('');
  let error = $state('');
  let busy = $state(false);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const { user } = await api.login(username.trim(), password);
      session.user = user;
      session.expired = false;
      location.hash = '#/';
    } catch (err) {
      error = errorText(err);
      password = '';
    } finally {
      busy = false;
    }
  }
</script>

<div class="auth-page">
  <form class="card" onsubmit={submit}>
    <h1>{t('login.title')}</h1>
    {#if session.expired}<p class="muted" role="status">{t('login.sessionEnded')}</p>{/if}
    <div class="field">
      <label for="l-user">{t('login.username')}</label>
      <!-- svelte-ignore a11y_autofocus -->
      <input id="l-user" bind:value={username} autocomplete="username" spellcheck="false" required autofocus />
    </div>
    <div class="field">
      <label for="l-pass">{t('login.password')}</label>
      <input id="l-pass" type="password" bind:value={password} autocomplete="current-password" required />
    </div>
    {#if error}<p class="error" role="alert">{error}</p>{/if}
    <button type="submit" class="primary" disabled={busy}>{t('login.submit')}</button>
  </form>
</div>
