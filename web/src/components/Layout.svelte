<script lang="ts">
  import type { Snippet } from 'svelte';
  import { api } from '../lib/api';
  import { t } from '../lib/i18n';
  import type { Route } from '../lib/router';
  import { session } from '../lib/session.svelte';
  import JobPanel from './JobPanel.svelte';

  let { route, children }: { route: Route; children: Snippet } = $props();

  const section = $derived(route.name === 'container' ? 'containers' : route.name);

  async function logout() {
    try {
      await api.logout();
    } finally {
      session.user = null;
      location.hash = '#/login';
    }
  }
</script>

<header>
  <a class="brand" href="#/">{t('app.name')}</a>
  <nav aria-label={t('nav.main')}>
    <a href="#/" aria-current={section === 'dashboard' ? 'page' : undefined}>{t('nav.dashboard')}</a>
    <a href="#/containers" aria-current={section === 'containers' ? 'page' : undefined}>{t('nav.containers')}</a>
    <a href="#/apps" aria-current={section === 'apps' ? 'page' : undefined}>{t('nav.apps')}</a>
    <a href="#/catalog" aria-current={section === 'catalog' ? 'page' : undefined}>{t('nav.catalog')}</a>
    <a href="#/settings" aria-current={section === 'settings' ? 'page' : undefined}>{t('nav.settings')}</a>
  </nav>
  <div class="user">
    {#if session.user}
      <span class="muted">{t('nav.signedInAs', { user: session.user.username })}</span>
    {/if}
    <button type="button" onclick={() => session.toggleTheme()} aria-label={t('theme.toggle')} title={t('theme.toggle')}>
      {session.theme === 'dark' ? '☀' : '☾'}
    </button>
    <button type="button" onclick={logout}>{t('nav.logout')}</button>
  </div>
</header>

<main>
  <JobPanel />
  {@render children()}
</main>

<style>
  header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem 1.5rem;
    padding-block: 0.6rem;
    padding-inline: 1rem;
    background: var(--surface);
    border-block-end: 1px solid var(--border);
  }
  .brand {
    font-weight: 700;
    color: var(--accent);
    text-decoration: none;
    font-size: 1.1rem;
  }
  nav {
    display: flex;
    gap: 1rem;
    flex-wrap: wrap;
  }
  nav a {
    text-decoration: none;
    color: var(--muted);
    padding-block: 0.2rem;
  }
  nav a[aria-current='page'] {
    color: var(--text);
    border-block-end: 2px solid var(--accent);
  }
  .user {
    margin-inline-start: auto;
    display: flex;
    align-items: center;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  main {
    max-inline-size: 72rem;
    margin-inline: auto;
    padding: 1rem;
  }
</style>
