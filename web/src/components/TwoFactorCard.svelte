<script lang="ts">
  import { api, errorText, type TOTPStatus } from '../lib/api';
  import { t } from '../lib/i18n';

  let status = $state<TOTPStatus | null>(null);
  // Setup in progress: the secret and its QR code (a data: URL image).
  let setup = $state<{ secret: string; qr: string } | null>(null);
  let code = $state('');
  let password = $state('');
  let disabling = $state(false);
  // Recovery codes, shown once after enabling or regenerating.
  let recovery = $state<string[]>([]);
  let error = $state('');
  let busy = $state(false);

  async function load() {
    try {
      status = await api.totp();
    } catch (err) {
      error = errorText(err);
    }
  }

  $effect(() => {
    void load();
  });

  // The QR library is loaded only when setup starts.
  async function qrDataURL(uri: string): Promise<string> {
    const { default: qrcode } = await import('qrcode-generator');
    const qr = qrcode(0, 'M');
    qr.addData(uri);
    qr.make();
    return qr.createDataURL(5, 4);
  }

  async function run(fn: () => Promise<void>) {
    error = '';
    busy = true;
    try {
      await fn();
    } catch (err) {
      error = errorText(err);
    } finally {
      busy = false;
    }
  }

  const begin = () =>
    run(async () => {
      recovery = [];
      const s = await api.totpSetup();
      setup = { secret: s.secret, qr: await qrDataURL(s.uri) };
      code = '';
    });

  const enable = (e: SubmitEvent) => {
    e.preventDefault();
    return run(async () => {
      recovery = (await api.totpEnable(code.trim())).recovery_codes;
      setup = null;
      code = '';
      await load();
    });
  };

  const disable = (e: SubmitEvent) => {
    e.preventDefault();
    return run(async () => {
      await api.totpDisable(password, code.trim());
      disabling = false;
      password = code = '';
      recovery = [];
      await load();
    });
  };

  const regenerate = (e: SubmitEvent) => {
    e.preventDefault();
    return run(async () => {
      recovery = (await api.totpRecoveryCodes(code.trim())).recovery_codes;
      code = '';
      await load();
    });
  };

  function download() {
    const blob = new Blob([`${t('totp.fileHeader')}\n\n${recovery.join('\n')}\n`], { type: 'text/plain' });
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = 'arilbox-recovery-codes.txt';
    a.click();
    URL.revokeObjectURL(a.href);
  }
</script>

<section class="card narrow totp">
  <h2>{t('totp.title')}</h2>
  {#if status === null}
    <p class="muted">{t('app.loading')}</p>
  {:else if !status.enabled && !setup}
    <p class="help">{t('totp.offHelp')}</p>
    <button type="button" class="primary" disabled={busy} onclick={begin}>{t('totp.setUp')}</button>
  {:else if setup}
    <ol class="steps">
      <li>{t('totp.scan')}</li>
    </ol>
    <img class="qr" src={setup.qr} alt={t('totp.qrAlt')} width="200" height="200" />
    <p class="help">{t('totp.manual')} <code class="mono secret">{setup.secret}</code></p>
    <form onsubmit={enable}>
      <div class="field">
        <label for="totp-code">{t('totp.enterCode')}</label>
        <input id="totp-code" bind:value={code} autocomplete="one-time-code" inputmode="numeric" maxlength="7" required />
      </div>
      <div class="actions">
        <button type="submit" class="primary" disabled={busy}>{t('totp.enable')}</button>
        <button type="button" disabled={busy} onclick={() => (setup = null)}>{t('action.cancel')}</button>
      </div>
    </form>
  {:else}
    <p class="notice" role="status">{t('totp.on', { n: status.recovery_codes_left })}</p>
    {#if !disabling}
      <form onsubmit={regenerate} class="inline">
        <div class="field">
          <label for="totp-regen">{t('totp.currentCode')}</label>
          <input id="totp-regen" bind:value={code} autocomplete="one-time-code" inputmode="numeric" maxlength="7" required />
        </div>
        <div class="actions">
          <button type="submit" disabled={busy}>{t('totp.newCodes')}</button>
          <button type="button" class="danger" disabled={busy} onclick={() => ((disabling = true), (code = ''))}>{t('totp.turnOff')}</button>
        </div>
      </form>
    {:else}
      <form onsubmit={disable}>
        <input type="text" autocomplete="username" hidden />
        <div class="field">
          <label for="totp-pw">{t('settings.current')}</label>
          <input id="totp-pw" type="password" bind:value={password} autocomplete="current-password" required />
        </div>
        <div class="field">
          <label for="totp-off-code">{t('totp.codeOrRecovery')}</label>
          <input id="totp-off-code" bind:value={code} autocomplete="one-time-code" spellcheck="false" required />
        </div>
        <div class="actions">
          <button type="submit" class="danger" disabled={busy}>{t('totp.turnOff')}</button>
          <button type="button" disabled={busy} onclick={() => ((disabling = false), (password = code = ''))}>{t('action.cancel')}</button>
        </div>
      </form>
    {/if}
  {/if}

  {#if recovery.length > 0}
    <div class="recovery" role="status">
      <p><strong>{t('totp.recoveryTitle')}</strong> {t('totp.recoveryHelp')}</p>
      <ul class="mono">
        {#each recovery as c (c)}<li>{c}</li>{/each}
      </ul>
      <button type="button" onclick={download}>{t('totp.download')}</button>
    </div>
  {/if}
  {#if error}<p class="error" role="alert">{error}</p>{/if}
</section>

<style>
  .totp {
    margin-block-start: 1rem;
  }
  .narrow {
    max-inline-size: 28rem;
  }
  .steps {
    padding-inline-start: 1.25rem;
  }
  /* A QR code needs dark modules on a light background, in both themes. */
  .qr {
    display: block;
    background: #fff;
    padding: 0.5rem;
    border-radius: 0.25rem;
    image-rendering: pixelated;
  }
  .secret {
    overflow-wrap: anywhere;
  }
  .actions {
    display: flex;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .recovery ul {
    columns: 2;
    padding-inline-start: 1.25rem;
  }
</style>
