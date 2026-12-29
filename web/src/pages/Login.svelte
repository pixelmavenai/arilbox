<script lang="ts">
  import { api, ApiError, errorText } from '../lib/api';
  import { t } from '../lib/i18n';
  import { session } from '../lib/session.svelte';

  let username = $state('');
  let password = $state('');
  let code = $state('');
  // Set once the server says the password is right and a 2FA code is needed.
  let needCode = $state(false);
  let error = $state('');
  let busy = $state(false);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const { user } = await api.login(username.trim(), password, needCode ? code.trim() : undefined);
      session.user = user;
      session.expired = false;
      location.hash = '#/';
    } catch (err) {
      if (err instanceof ApiError && err.code === 'totp_required') {
        needCode = true; // keep the password: it was right
        return;
      }
      error = errorText(err);
      code = '';
      if (!(err instanceof ApiError && err.code === 'invalid_code')) {
        password = '';
        needCode = false;
      }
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
    {#if needCode}
      <div class="field">
        <label for="l-code">{t('login.code')}</label>
        <!-- svelte-ignore a11y_autofocus -->
        <input id="l-code" bind:value={code} autocomplete="one-time-code" inputmode="text" spellcheck="false" required autofocus
          aria-describedby="l-code-help" />
        <div class="help" id="l-code-help">{t('login.codeHelp')}</div>
      </div>
    {/if}
    {#if error}<p class="error" role="alert">{error}</p>{/if}
    <button type="submit" class="primary" disabled={busy}>{t('login.submit')}</button>
  </form>
</div>
