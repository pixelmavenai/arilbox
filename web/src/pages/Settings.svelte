<script lang="ts">
  import { api, errorText } from '../lib/api';
  import { t } from '../lib/i18n';
  import TokensCard from '../components/TokensCard.svelte';
  import TwoFactorCard from '../components/TwoFactorCard.svelte';

  let current = $state('');
  let next = $state('');
  let confirm = $state('');
  let error = $state('');
  let done = $state(false);
  let busy = $state(false);
  let version = $state('');

  // AGPL-3.0 §13: users reaching Arilbox over the network are offered its source.
  const sourceURL = 'https://github.com/pixelmavenai/arilbox';

  $effect(() => {
    api.host().then(
      (h) => (version = h.platform_version),
      () => {},
    );
  });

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

<TwoFactorCard />

<TokensCard />

<section class="card narrow about">
  <h2>{t('settings.about')}</h2>
  <dl class="facts">
    <dt>{t('settings.version')}</dt>
    <dd><code>{version}</code></dd>
    <dt>{t('settings.license')}</dt>
    <dd>{t('settings.licenseValue')}</dd>
    <dt>{t('settings.source')}</dt>
    <dd><a href={sourceURL} target="_blank" rel="noopener noreferrer">{sourceURL}</a></dd>
  </dl>
  <p class="help">{t('settings.licenseHelp')}</p>
</section>

<style>
  .about {
    margin-block-start: 1rem;
  }
  .narrow {
    max-inline-size: 28rem;
  }
</style>
