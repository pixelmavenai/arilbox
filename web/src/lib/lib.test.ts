import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it, vi } from 'vitest';
import en from '../i18n/en.json';
import {
  ApiError,
  CSRF_HEADER,
  consoleURL,
  iconURL,
  request,
  setUnauthorizedHandler,
  validContainerName,
  validMountPath,
  validSnapshotName,
  validVolumeName,
} from './api';
import { bytes, duration } from './format';
import { has, t } from './i18n';
import { href, parseHash, type Route } from './router';

function sourceFiles(dir: string): string[] {
  return readdirSync(dir).flatMap((f) => {
    const p = join(dir, f);
    if (statSync(p).isDirectory()) return sourceFiles(p);
    return /\.(svelte|ts)$/.test(f) && !f.endsWith('.test.ts') ? [p] : [];
  });
}

const srcDir = join(__dirname, '..');

describe('i18n', () => {
  it('interpolates and falls back to the key', () => {
    expect(t('nav.signedInAs', { user: 'admin' })).toBe('Signed in as admin');
    expect(t('no.such.key')).toBe('no.such.key');
    expect(t('nav.signedInAs')).toBe('Signed in as {user}');
    expect(has('app.name')).toBe(true);
  });

  it('every literal t() key exists in en.json', () => {
    const missing: string[] = [];
    for (const file of sourceFiles(srcDir)) {
      const text = readFileSync(file, 'utf8');
      for (const m of text.matchAll(/\bt\(\s*'([^'$`]+)'/g)) {
        if (!(m[1]! in en)) missing.push(`${file}: ${m[1]}`);
      }
    }
    expect(missing).toEqual([]);
  });

  it('dynamic key families are complete', () => {
    for (const s of ['running', 'stopped', 'starting', 'stopping', 'frozen', 'error', 'unknown']) {
      expect(has(`state.${s}`), s).toBe(true);
    }
    for (const s of ['queued', 'running', 'succeeded', 'failed', 'cancelled']) {
      expect(has(`jobs.status.${s}`), s).toBe(true);
    }
    for (const s of ['overview', 'snapshots', 'console', 'log']) expect(has(`detail.${s}`), s).toBe(true);
    for (const k of ['update', 'snapshot', 'restore', 'snapshot_delete']) {
      expect(has(`jobs.kind.container.${k}`), k).toBe(true);
    }
    for (const s of ['connecting', 'connected', 'closed']) expect(has(`console.${s}`), s).toBe(true);
    for (const s of ['zfs', 'nvidia', 'kvm', 'cgroup_v2']) expect(has(`dashboard.cap.${s}`), s).toBe(true);
    for (const s of ['healthy', 'unhealthy', 'stopped', 'unknown']) expect(has(`apps.healthValue.${s}`), s).toBe(true);
    for (const k of ['app.install', 'app.update', 'app.uninstall', 'template.build']) expect(has(`jobs.kind.${k}`), k).toBe(true);
  });

  it('every SPEC §7 error code has a message', () => {
    const codes = [
      'invalid_request', 'invalid_name', 'invalid_limits', 'invalid_template', 'storage_not_found',
      'not_implemented', 'weak_password', 'wrong_password', 'unauthorized', 'invalid_credentials',
      'csrf_failed', 'invalid_setup_token', 'container_not_found', 'container_exists',
      'container_wrong_state', 'target_busy', 'setup_not_needed', 'rate_limited', 'shutting_down',
      'internal_error', 'snapshot_not_found', 'snapshot_exists', 'snapshot_not_latest',
      'gpu_unavailable', 'invalid_settings', 'insufficient_resources', 'app_not_found', 'app_not_installed',
      'app_up_to_date', 'template_build_failed', 'image_pull_failed', 'app_start_failed', 'app_unhealthy',
    ];
    expect(codes.filter((c) => !has(`error.${c}`))).toEqual([]);
  });

  it('components contain no hard-coded visible text', () => {
    // Text between tags must come from {…} expressions, not literals.
    const offenders: string[] = [];
    for (const file of sourceFiles(srcDir).filter((f) => f.endsWith('.svelte'))) {
      const markup = readFileSync(file, 'utf8')
        .replace(/<script[\s\S]*?<\/script>/g, '')
        .replace(/<style[\s\S]*?<\/style>/g, '')
        .replace(/<!--[\s\S]*?-->/g, '');
      for (const m of markup.matchAll(/>([^<{}]*[A-Za-z]{2,}[^<{}]*)</g)) {
        offenders.push(`${file}: ${m[1]!.trim()}`);
      }
    }
    expect(offenders).toEqual([]);
  });
});

describe('api.request', () => {
  it('sends the CSRF header and JSON body', async () => {
    const fetchImpl = vi.fn(async () => new Response('{"ok":true}', { status: 200 }));
    const out = await request<{ ok: boolean }>('POST', '/x', { a: 1 }, fetchImpl);
    expect(out).toEqual({ ok: true });
    const [url, init] = fetchImpl.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe('/api/v1/x');
    expect((init.headers as Record<string, string>)[CSRF_HEADER]).toBe('1');
    expect(init.body).toBe('{"a":1}');
    expect(init.credentials).toBe('same-origin');
  });

  it('returns undefined for 204', async () => {
    const fetchImpl = vi.fn(async () => new Response(null, { status: 204 }));
    expect(await request('POST', '/x', undefined, fetchImpl)).toBeUndefined();
  });

  it('turns error bodies into ApiError with translated text', async () => {
    const body = '{"error":{"code":"container_exists","message":"Container web exists"}}';
    const fetchImpl = vi.fn(async () => new Response(body, { status: 409 }));
    const err = (await request('POST', '/containers', {}, fetchImpl).catch((e: unknown) => e)) as ApiError;
    expect(err).toBeInstanceOf(ApiError);
    expect([err.status, err.code]).toEqual([409, 'container_exists']);
    expect(err.text).toBe(t('error.container_exists'));
    expect(new ApiError(500, 'brand_new_code', 'x').text).toBe('Unexpected error (brand_new_code).');
  });

  it('calls the unauthorized handler on 401 unauthorized only', async () => {
    const handler = vi.fn();
    setUnauthorizedHandler(handler);
    const unauth = vi.fn(async () => new Response('{"error":{"code":"unauthorized","message":"x"}}', { status: 401 }));
    await request('GET', '/host', undefined, unauth).catch(() => {});
    expect(handler).toHaveBeenCalledTimes(1);
    const badLogin = vi.fn(async () => new Response('{"error":{"code":"invalid_credentials","message":"x"}}', { status: 401 }));
    await request('POST', '/auth/login', {}, badLogin).catch(() => {});
    expect(handler).toHaveBeenCalledTimes(1);
  });

  it('maps network failures and non-JSON errors', async () => {
    const down = vi.fn(async () => {
      throw new TypeError('fetch failed');
    });
    expect(((await request('GET', '/x', undefined, down).catch((e: unknown) => e)) as ApiError).code).toBe('network');
    const html = vi.fn(async () => new Response('<html>bad gateway</html>', { status: 502, statusText: 'Bad Gateway' }));
    expect(((await request('GET', '/x', undefined, html).catch((e: unknown) => e)) as ApiError).code).toBe('internal_error');
  });
});

describe('helpers', () => {
  it('validates container names like SPEC §5.2', () => {
    for (const ok of ['a', 'web', 'web-1', 'a'.repeat(63)]) expect(validContainerName(ok), ok).toBe(true);
    for (const bad of ['', 'Web', '1web', 'web-', 'we_b', 'a'.repeat(64), 'host', 'default', 'arilbox', 'arilbox-build-x']) {
      expect(validContainerName(bad), bad).toBe(false);
    }
  });

  it('validates snapshot, volume and mount names like the server', () => {
    for (const ok of ['before-upgrade', '2026.11.30', 'a_b']) expect(validSnapshotName(ok), ok).toBe(true);
    for (const bad of ['', 'Bad', '.x', 'a b', 'a@b']) expect(validSnapshotName(bad), bad).toBe(false);
    for (const ok of ['data', 'db-1']) expect(validVolumeName(ok), ok).toBe(true);
    for (const bad of ['', 'Data', '1a', 'a-', 'a_b']) expect(validVolumeName(bad), bad).toBe(false);
    for (const ok of ['/srv/data', '/var/lib/postgresql', '/devices']) expect(validMountPath(ok), ok).toBe(true);
    for (const bad of ['', '/', 'srv', '/srv/', '/a b', '/srv/../etc', '/proc', '/dev/shm', '/run/x']) {
      expect(validMountPath(bad), bad).toBe(false);
    }
  });

  it('builds icon URLs', () => {
    expect(iconURL('open-webui')).toBe('/api/v1/catalog/open-webui/icon');
  });

  it('builds console URLs on the current origin', () => {
    const loc = { protocol: 'https:', host: 'box:8443' } as Location;
    expect(consoleURL('web', 80, 24, loc)).toBe('wss://box:8443/api/v1/containers/web/console?cols=80&rows=24');
    expect(consoleURL('web', 80, 24, { protocol: 'http:', host: 'localhost:5173' } as Location)).toMatch(/^ws:\/\//);
  });

  it('formats bytes and durations', () => {
    expect(bytes(0)).toBe('0 B');
    expect(bytes(1536)).toBe('1.5 KiB');
    expect(bytes(64 * 1024 ** 3)).toBe('64.0 GiB');
    expect(bytes(-1)).toBe('—');
    expect(duration(0)).toBe('0 s');
    expect(duration(90061)).toBe('1 d 1 h');
    expect(duration(3725)).toBe('1 h 2 min');
    expect(duration(59)).toBe('59 s');
  });
});

describe('router', () => {
  it('parses hashes', () => {
    expect(parseHash('')).toEqual({ name: 'dashboard' });
    expect(parseHash('#/containers')).toEqual({ name: 'containers' });
    expect(parseHash('#/catalog')).toEqual({ name: 'catalog' });
    expect(parseHash('#/apps')).toEqual({ name: 'apps' });
    expect(parseHash('#/containers/web')).toEqual({ name: 'container', container: 'web', tab: 'overview' });
    expect(parseHash('#/containers/web/console')).toEqual({ name: 'container', container: 'web', tab: 'console' });
    expect(parseHash('#/containers/web/bogus')).toEqual({ name: 'container', container: 'web', tab: 'overview' });
    expect(parseHash('#/setup?token=abc_-1')).toEqual({ name: 'setup', token: 'abc_-1' });
    expect(parseHash('#/nowhere')).toEqual({ name: 'dashboard' });
    expect(parseHash('#/containers/%E0%A4%A')).toEqual({ name: 'container', container: '%E0%A4%A', tab: 'overview' });
  });

  it('round-trips routes', () => {
    const routes: Route[] = [
      { name: 'dashboard' },
      { name: 'containers' },
      { name: 'catalog' },
      { name: 'apps' },
      { name: 'container', container: 'web', tab: 'overview' },
      { name: 'container', container: 'web', tab: 'log' },
      { name: 'settings' },
      { name: 'setup', token: 'tok' },
      { name: 'login' },
    ];
    for (const r of routes) expect(parseHash(href(r))).toEqual(r);
  });
});
