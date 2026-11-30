// Typed client for the Arilbox REST API (SPEC §7). Every request sends the
// CSRF header; the session cookie travels automatically (same origin).
import { has, t } from './i18n';

export const CSRF_HEADER = 'X-Arilbox-Request';

export interface User {
  username: string;
  created_at: string;
}

export interface HostInfo {
  hostname: string;
  os: string;
  kernel: string;
  uptime_s: number;
  cpu_cores: number;
  memory_total_bytes: number;
  platform_version: string;
}

export interface HostStats {
  cpu_percent: number;
  memory_total_bytes: number;
  memory_available_bytes: number;
  load: [number, number, number];
}

export interface Capabilities {
  zfs: boolean;
  nvidia: boolean;
  kvm: boolean;
  cgroup_v2: boolean;
}

export interface Limits {
  cores: number;
  memory_mb: number;
  swap_mb: number;
  disk_gb: number;
  pids_max: number;
}

export type ContainerState = 'running' | 'stopped' | 'starting' | 'stopping' | 'frozen' | 'error' | string;

export interface Container {
  name: string;
  state: ContainerState;
  ipv4: string[];
  ipv6: string[];
  pid: number;
  cpu_usage_ns: number;
  memory_bytes: number;
  created_at: string;
  template: string;
  gpu: boolean;
  storage: string;
  limits: Limits;
  bridge: string;
  nesting: boolean;
  autostart: boolean;
  description: string;
}

export type JobStatus = 'queued' | 'running' | 'succeeded' | 'failed' | 'cancelled';

export interface JobStep {
  id: string;
  label: string;
  status: string;
  started_at: string | null;
  finished_at: string | null;
  log: string[];
}

export interface Job {
  id: string;
  kind: string;
  target: string;
  status: JobStatus;
  steps: JobStep[];
  error: { code: string; message: string; step: string } | null;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
}

export interface CreateRequest {
  name: string;
  template?: { distro: string; release: string };
  limits?: Partial<Limits>;
  autostart?: boolean;
  description?: string;
}

/** An API error with its stable code (SPEC §7). */
export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
  ) {
    super(message);
    this.name = 'ApiError';
  }

  /** The translated message for this error's code. */
  get text(): string {
    const key = `error.${this.code}`;
    return has(key) ? t(key) : t('error.unknown', { code: this.code });
  }
}

/** Translated text for any thrown value. */
export function errorText(err: unknown): string {
  if (err instanceof ApiError) {
    return err.text;
  }
  return t('error.network');
}

type Unauthorized = () => void;
let onUnauthorized: Unauthorized = () => {};

/** Registers the handler for 401 responses (the app shows the login page). */
export function setUnauthorizedHandler(fn: Unauthorized): void {
  onUnauthorized = fn;
}

type Fetch = typeof fetch;

/** Low-level request; exported for tests (fetchImpl). */
export async function request<T>(
  method: string,
  path: string,
  body?: unknown,
  fetchImpl: Fetch = fetch,
): Promise<T> {
  const headers: Record<string, string> = { [CSRF_HEADER]: '1', Accept: 'application/json' };
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
  }
  let res: Response;
  try {
    res = await fetchImpl(`/api/v1${path}`, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      credentials: 'same-origin',
    });
  } catch {
    throw new ApiError(0, 'network', t('error.network'));
  }
  if (res.status === 204) {
    return undefined as T;
  }
  let data: unknown = null;
  try {
    data = await res.json();
  } catch {
    // Non-JSON body (e.g. a proxy error page).
  }
  if (!res.ok) {
    const e = (data as { error?: { code?: string; message?: string } } | null)?.error;
    const err = new ApiError(res.status, e?.code ?? 'internal_error', e?.message ?? res.statusText);
    if (res.status === 401 && err.code === 'unauthorized') {
      onUnauthorized();
    }
    throw err;
  }
  return data as T;
}

const enc = encodeURIComponent;

export const api = {
  setupNeeded: () => request<{ needed: boolean }>('GET', '/setup'),
  setup: (token: string, username: string, password: string) =>
    request<{ user: User }>('POST', '/setup', { token, username, password }),
  login: (username: string, password: string) => request<{ user: User }>('POST', '/auth/login', { username, password }),
  logout: () => request<void>('POST', '/auth/logout'),
  me: () => request<{ user: User }>('GET', '/auth/me'),
  changePassword: (current: string, next: string) => request<void>('POST', '/auth/password', { current, new: next }),

  host: () => request<HostInfo>('GET', '/host'),
  stats: () => request<HostStats>('GET', '/host/stats'),
  capabilities: () => request<Capabilities>('GET', '/host/capabilities'),

  containers: () => request<{ containers: Container[] }>('GET', '/containers'),
  container: (name: string) => request<Container>('GET', `/containers/${enc(name)}`),
  createContainer: (req: CreateRequest) => request<{ job_id: string }>('POST', '/containers', req),
  startContainer: (name: string) => request<{ job_id: string }>('POST', `/containers/${enc(name)}/start`),
  stopContainer: (name: string) => request<{ job_id: string }>('POST', `/containers/${enc(name)}/stop`),
  restartContainer: (name: string) => request<{ job_id: string }>('POST', `/containers/${enc(name)}/restart`),
  deleteContainer: (name: string, force: boolean) =>
    request<{ job_id: string }>('DELETE', `/containers/${enc(name)}?force=${force}`),
  containerLog: (name: string) => request<{ lines: string[] }>('GET', `/containers/${enc(name)}/log?lines=200`),

  jobs: (limit = 20) => request<{ jobs: Job[] }>('GET', `/jobs?limit=${limit}`),
  job: (id: string) => request<Job>('GET', `/jobs/${enc(id)}`),
};

/** WebSocket URL of a container console on the current origin. */
export function consoleURL(name: string, cols: number, rows: number, loc: Location = location): string {
  const proto = loc.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${proto}//${loc.host}/api/v1/containers/${enc(name)}/console?cols=${cols}&rows=${rows}`;
}

/** Container name rule (SPEC §5.2), checked before sending. */
export function validContainerName(name: string): boolean {
  return /^[a-z][a-z0-9-]{0,62}$/.test(name) && !name.endsWith('-') && !['arilbox', 'host', 'default'].includes(name);
}
