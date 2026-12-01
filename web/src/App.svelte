<script lang="ts">
  import Layout from './components/Layout.svelte';
  import { api, errorText, setUnauthorizedHandler } from './lib/api';
  import { t } from './lib/i18n';
  import { parseHash, type Route } from './lib/router';
  import { session } from './lib/session.svelte';
  import ContainerDetail from './pages/ContainerDetail.svelte';
  import Apps from './pages/Apps.svelte';
  import Catalog from './pages/Catalog.svelte';
  import Containers from './pages/Containers.svelte';
  import Dashboard from './pages/Dashboard.svelte';
  import Login from './pages/Login.svelte';
  import Settings from './pages/Settings.svelte';
  import Setup from './pages/Setup.svelte';

  let route = $state<Route>(parseHash(location.hash));
  let ready = $state(false);
  let setupNeeded = $state(false);
  let bootError = $state('');

  $effect(() => {
    const onHash = () => (route = parseHash(location.hash));
    window.addEventListener('hashchange', onHash);
    return () => window.removeEventListener('hashchange', onHash);
  });

  setUnauthorizedHandler(() => {
    if (session.user) session.expired = true;
    session.user = null;
    if (route.name !== 'login' && route.name !== 'setup') location.hash = '#/login';
  });

  async function boot() {
    bootError = '';
    try {
      setupNeeded = (await api.setupNeeded()).needed;
      if (!setupNeeded) {
        try {
          session.user = (await api.me()).user;
        } catch {
          session.user = null; // 401: show the login page
        }
      }
      ready = true;
    } catch (err) {
      bootError = errorText(err);
    }
  }

  session.initTheme();
  void boot();

  // Which screen to show, independent of the hash where needed.
  const screen = $derived.by(() => {
    if (setupNeeded) return 'setup';
    if (!session.user) return 'login';
    if (route.name === 'login' || route.name === 'setup') return 'dashboard';
    return route.name;
  });
</script>

{#if bootError}
  <div class="auth-page">
    <p class="error" role="alert">{t('app.error', { message: bootError })}</p>
    <button type="button" onclick={boot}>{t('app.retry')}</button>
  </div>
{:else if !ready}
  <p class="auth-page muted">{t('app.loading')}</p>
{:else if screen === 'setup'}
  <Setup token={route.name === 'setup' ? route.token : ''} />
{:else if screen === 'login'}
  <Login />
{:else}
  <Layout {route}>
    {#if route.name === 'container'}
      <ContainerDetail name={route.container} tab={route.tab} />
    {:else if screen === 'containers'}
      <Containers />
    {:else if screen === 'catalog'}
      <Catalog />
    {:else if screen === 'apps'}
      <Apps />
    {:else if screen === 'settings'}
      <Settings />
    {:else}
      <Dashboard />
    {/if}
  </Layout>
{/if}
