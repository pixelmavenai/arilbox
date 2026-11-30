// Jobs started from this browser tab, followed live over SSE (SPEC §7.5).
// Pages read `activity.finished` to refresh after a job ends.
import { api, type Job } from './api';

export interface Tracked {
  job: Job;
}

class Activity {
  items = $state<Tracked[]>([]);
  /** Incremented whenever a tracked job finishes. */
  finished = $state(0);
  #sources = new Map<string, EventSource>();

  /** Starts following a job by ID. */
  async track(id: string): Promise<void> {
    if (this.items.some((i) => i.job.id === id)) {
      return;
    }
    try {
      const job = await api.job(id);
      this.items = [{ job }, ...this.items].slice(0, 20);
      if (isDone(job)) {
        this.finished++;
        return;
      }
    } catch {
      return;
    }
    const es = new EventSource(`/api/v1/jobs/${encodeURIComponent(id)}/events`);
    this.#sources.set(id, es);
    // Every event changes the job; refetching keeps one source of truth.
    const refresh = async (final: boolean) => {
      try {
        const job = await api.job(id);
        this.items = this.items.map((i) => (i.job.id === id ? { job } : i));
        if (final || isDone(job)) {
          this.#close(id);
          this.finished++;
        }
      } catch {
        this.#close(id);
      }
    };
    for (const type of ['step_started', 'log', 'step_finished']) {
      es.addEventListener(type, () => void refresh(false));
    }
    es.addEventListener('job_finished', () => void refresh(true));
    es.onerror = () => {
      // The browser reconnects with Last-Event-ID; once the stream has ended
      // after job_finished the source is already closed.
      if (es.readyState === EventSource.CLOSED) {
        this.#close(id);
      }
    };
  }

  /** Removes a finished job from the list. */
  dismiss(id: string): void {
    this.#close(id);
    this.items = this.items.filter((i) => i.job.id !== id);
  }

  #close(id: string): void {
    this.#sources.get(id)?.close();
    this.#sources.delete(id);
  }
}

export function isDone(job: Job): boolean {
  return job.status === 'succeeded' || job.status === 'failed' || job.status === 'cancelled';
}

export const activity = new Activity();
