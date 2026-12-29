import { describe, expect, it } from 'vitest';
import { nearest, niceMax, runs, timeTicks } from './chart';

const m = 60_000;

describe('chart helpers', () => {
  it('splits runs at gaps', () => {
    const pts = [0, 1, 2, 5, 6, 9].map((i) => ({ t: i * m, v: i }));
    expect(runs(pts, m).map((r) => r.map((p) => p.v))).toEqual([[0, 1, 2], [5, 6], [9]]);
    expect(runs([], m)).toEqual([]);
  });

  it('rounds the axis maximum', () => {
    expect([0, -1, NaN, 0.3, 7, 12, 22, 100, 101, 3.2e9].map(niceMax)).toEqual([
      1, 1, 1, 0.5, 10, 20, 25, 100, 200, 5e9,
    ]);
  });

  it('places time ticks on whole minutes', () => {
    const start = 10 * m + 1234;
    const ticks = timeTicks(start, start + 60 * m, 4);
    expect(ticks).toHaveLength(4);
    expect(ticks.every((t) => t % (15 * m) === 0 && t >= start)).toBe(true);
    expect(timeTicks(5, 5, 4)).toEqual([]);
  });

  it('finds the nearest point', () => {
    const pts = [0, 4, 10].map((t) => ({ t, v: t }));
    expect(nearest(pts, 6)?.v).toBe(4);
    expect(nearest(pts, 8)?.v).toBe(10);
    expect(nearest([], 1)).toBeNull();
  });
});
