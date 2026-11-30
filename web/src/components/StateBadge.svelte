<script lang="ts">
  import { has, t } from '../lib/i18n';

  let { state }: { state: string } = $props();
  const key = $derived(has(`state.${state}`) ? `state.${state}` : 'state.unknown');
</script>

<span class="badge" data-state={state}>{t(key)}</span>

<style>
  .badge {
    display: inline-block;
    padding-inline: 0.5rem;
    border-radius: 999px;
    font-size: 0.85rem;
    border: 1px solid var(--border);
    color: var(--muted);
    white-space: nowrap;
  }
  .badge[data-state='running'] {
    color: var(--ok);
    border-color: var(--ok);
  }
  .badge[data-state='starting'],
  .badge[data-state='stopping'],
  .badge[data-state='frozen'] {
    color: var(--warn);
    border-color: var(--warn);
  }
  .badge[data-state='error'] {
    color: var(--bad);
    border-color: var(--bad);
  }
</style>
