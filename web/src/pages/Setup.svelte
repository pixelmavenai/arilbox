<script lang="ts">
  import { untrack } from 'svelte';
  import { api, errorText } from '../lib/api';
  import { t } from '../lib/i18n';
  import { session } from '../lib/session.svelte';

  let { token: initialToken }: { token: string } = $props();

  // The token from the link is only the starting value of an editable field.
  let token = $state(untrack(() => initialToken));
  let username = $state('admin');
  let password = $state('');
  let confirm = $state('');
  let error = $state('');
  let busy = $state(false);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    if ([...password].length < 12) {
      error = t('password.tooShort');
      return;
    }
    if (password !== confirm) {
      error = t('password.mismatch');
      return;
    }
    busy = true;
    try {
      const { user } = await api.setup(token.trim(), username.trim(), password);
      session.user = user;
      // Drop the token from the address bar and history entry.
      history.replaceState(null, '', location.pathname + '#/');
      location.hash = '#/';
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }
</script>

<div class="auth-page">
  <form class="card" onsubmit={submit}>
    <h1>{t('setup.title')}</h1>
    <p class="muted">{t('setup.intro')}</p>
    <div class="field">
      <label for="s-token">{t('setup.token')}</label>
      <input id="s-token" class="mono" bind:value={token} autocomplete="off" spellcheck="false" required aria-describedby="s-token-help" />
      <div class="help" id="s-token-help">{t('setup.tokenHelp')}</div>
    </div>
    <div class="field">
      <label for="s-user">{t('login.username')}</label>
      <input id="s-user" bind:value={username} autocomplete="username" spellcheck="false" required maxlength="32" />
    </div>
    <div class="field">
      <label for="s-pass">{t('login.password')}</label>
      <input id="s-pass" type="password" bind:value={password} autocomplete="new-password" required aria-describedby="s-pass-help" />
      <div class="help" id="s-pass-help">{t('setup.passwordHelp')}</div>
    </div>
    <div class="field">
      <label for="s-confirm">{t('password.confirm')}</label>
      <input id="s-confirm" type="password" bind:value={confirm} autocomplete="new-password" required />
    </div>
    {#if error}<p class="error" role="alert">{error}</p>{/if}
    <button type="submit" class="primary" disabled={busy}>{t('setup.submit')}</button>
  </form>
</div>
