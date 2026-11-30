import { t } from './i18n';

const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];

/** Formats a byte count with binary units, e.g. 1536 -> "1.5 KiB". */
export function bytes(n: number): string {
  if (!Number.isFinite(n) || n < 0) {
    return '—';
  }
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  const digits = i === 0 || n >= 100 ? 0 : 1;
  return `${n.toFixed(digits)} ${units[i]}`;
}

/** Formats seconds as the two largest units, e.g. 90061 -> "1 d 1 h". */
export function duration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) {
    return '—';
  }
  const s = Math.floor(seconds);
  const parts: Array<[string, number]> = [
    ['time.days', Math.floor(s / 86400)],
    ['time.hours', Math.floor((s % 86400) / 3600)],
    ['time.minutes', Math.floor((s % 3600) / 60)],
    ['time.seconds', s % 60],
  ];
  const first = parts.findIndex(([, v]) => v > 0);
  if (first < 0) {
    return t('time.seconds', { n: 0 });
  }
  return parts
    .slice(first, first + 2)
    .filter(([, v]) => v > 0)
    .map(([key, v]) => t(key, { n: v }))
    .join(' ');
}

/** Formats an RFC 3339 timestamp in the browser's locale. */
export function dateTime(iso: string | null | undefined): string {
  if (!iso) {
    return '—';
  }
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? '—' : d.toLocaleString();
}
