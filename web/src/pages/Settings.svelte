<script lang="ts">
  import { api, errorText } from '../lib/api';
  import { t } from '../lib/i18n';

  let current = $state('');
  let next = $state('');
  let confirm = $state('');
  let error = $state('');
  let done = $state(false);
  let busy = $state(false);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    done = false;
    if ([...next].length < 12) {
      error = t('password.tooShort');
      return;
    }
    if (next !== confirm) {
      error = t('password.mismatch');
      return;
    }
    busy = true;
    try {
      await api.changePassword(current, next);
      done = true;
      current = next = confirm = '';
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }
</script>

<h1>{t('settings.title')}</h1>

<form class="card narrow" onsubmit={submit}>
  <h2>{t('settings.password')}</h2>
  <input type="text" autocomplete="username" hidden />
  <div class="field">
    <label for="p-current">{t('settings.current')}</label>
    <input id="p-current" type="password" bind:value={current} autocomplete="current-password" required />
  </div>
  <div class="field">
    <label for="p-new">{t('settings.new')}</label>
    <input id="p-new" type="password" bind:value={next} autocomplete="new-password" required aria-describedby="p-new-help" />
    <div class="help" id="p-new-help">{t('setup.passwordHelp')}</div>
  </div>
  <div class="field">
    <label for="p-confirm">{t('password.confirm')}</label>
    <input id="p-confirm" type="password" bind:value={confirm} autocomplete="new-password" required />
  </div>
  {#if error}<p class="error" role="alert">{error}</p>{/if}
  {#if done}<p class="notice" role="status">{t('settings.changed')}</p>{/if}
  <button type="submit" class="primary" disabled={busy}>{t('settings.submit')}</button>
</form>

<style>
  .narrow {
    max-inline-size: 28rem;
  }
</style>
