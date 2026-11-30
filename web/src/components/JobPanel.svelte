<script lang="ts">
  import { activity, isDone } from '../lib/activity.svelte';
  import type { Job } from '../lib/api';
  import { has, t } from '../lib/i18n';

  function title(job: Job): string {
    const key = `jobs.kind.${job.kind}`;
    return has(key) ? t(key, { target: job.target }) : t('jobs.kind.other', { kind: job.kind, target: job.target });
  }

  function errorText(job: Job): string {
    if (!job.error) return '';
    const key = `error.${job.error.code}`;
    return has(key) ? t(key) : job.error.message;
  }

  function lastLog(job: Job): string {
    for (let i = job.steps.length - 1; i >= 0; i--) {
      const log = job.steps[i]?.log ?? [];
      if (log.length > 0) return log[log.length - 1] ?? '';
    }
    return '';
  }
</script>

{#if activity.items.length > 0}
  <section class="panel card" aria-live="polite" aria-labelledby="activity-title">
    <h2 id="activity-title">{t('jobs.title')}</h2>
    <ul>
      {#each activity.items as { job } (job.id)}
        <li data-status={job.status}>
          <div class="row">
            <strong>{title(job)}</strong>
            <span class="status">{t(`jobs.status.${job.status}`)}</span>
            {#if isDone(job)}
              <button type="button" onclick={() => activity.dismiss(job.id)}>{t('jobs.dismiss')}</button>
            {/if}
          </div>
          {#if !isDone(job)}
            <progress
              max={job.steps.length}
              value={job.steps.filter((s) => s.status === 'succeeded').length}
            ></progress>
            <div class="muted log">{lastLog(job)}</div>
          {:else if job.error}
            <div class="error">{errorText(job)}</div>
          {/if}
        </li>
      {/each}
    </ul>
  </section>
{/if}

<style>
  .panel {
    margin-block-end: 1rem;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 0.75rem;
  }
  .row {
    display: flex;
    gap: 0.75rem;
    align-items: center;
    flex-wrap: wrap;
  }
  .status {
    color: var(--muted);
  }
  li[data-status='succeeded'] .status {
    color: var(--ok);
  }
  li[data-status='failed'] .status {
    color: var(--bad);
  }
  progress {
    inline-size: 100%;
  }
  .log {
    font-size: 0.85rem;
    overflow-wrap: anywhere;
  }
</style>
