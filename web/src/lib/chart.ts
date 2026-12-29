/** Helpers for the metrics graphs (MetricChart.svelte). */

export interface ChartPoint {
  t: number; // milliseconds since the epoch
  v: number;
}

/**
 * Splits points (oldest first) into runs without gaps: a gap is more than
 * 1.5 steps between neighbours (a minute without a sample, or a stopped
 * container). Lines are drawn per run, so a gap stays empty.
 */
export function runs(points: ChartPoint[], stepMs: number): ChartPoint[][] {
  const out: ChartPoint[][] = [];
  let cur: ChartPoint[] = [];
  for (const p of points) {
    const last = cur.at(-1);
    if (last && p.t - last.t > stepMs * 1.5) {
      out.push(cur);
      cur = [];
    }
    cur.push(p);
  }
  if (cur.length > 0) {
    out.push(cur);
  }
  return out;
}

/** Rounds v up to 1, 2, 2.5 or 5 times a power of ten (0 or less: 1). */
export function niceMax(v: number): number {
  if (!Number.isFinite(v) || v <= 0) {
    return 1;
  }
  const p = 10 ** Math.floor(Math.log10(v));
  for (const m of [1, 2, 2.5, 5, 10]) {
    if (m * p >= v) {
      return m * p;
    }
  }
  return 10 * p;
}

/** Up to count+1 evenly spaced times from start to end, on whole minutes. */
export function timeTicks(start: number, end: number, count: number): number[] {
  if (end <= start || count < 1) {
    return [];
  }
  const minute = 60_000;
  const step = Math.max(minute, Math.round((end - start) / count / minute) * minute);
  const first = Math.ceil(start / step) * step;
  const out: number[] = [];
  for (let t = first; t <= end; t += step) {
    out.push(t);
  }
  return out;
}

/** The point closest in time to t, or null for no points. */
export function nearest(points: ChartPoint[], t: number): ChartPoint | null {
  let best: ChartPoint | null = null;
  for (const p of points) {
    if (best === null || Math.abs(p.t - t) < Math.abs(best.t - t)) {
      best = p;
    }
  }
  return best;
}
