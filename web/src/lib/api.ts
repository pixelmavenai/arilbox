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

export type MetricsRange = '1h' | '6h' | '24h';

export interface HostMetricsPoint {
  t: string;
  cpu_percent: number;
  memory_used_bytes: number;
  memory_total_bytes: number;
  load1: number;
  gpu_percent: number | null;
  gpu_memory_used_bytes: number | null;
  gpu_memory_total_bytes: number | null;
}

export interface ContainerMetricsPoint {
  t: string;
  cpu_cores: number;
  memory_bytes: number;
}

export interface Metrics<P> {
  range: MetricsRange;
  step_seconds: number;
  points: P[];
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
  gpus: number[];
  app_id?: string;
  storage: string;
  limits: Limits;
  bridge: string;
  nesting: boolean;
  autostart: boolean;
  description: string;
  volumes: Volume[];
  /** Only in GET /containers/{name}. */
  disk_used_bytes?: number;
}

export interface Volume {
  name: string;
  size_gb: number;
  mount: string;
  used_bytes: number;
}

export interface VolumeRequest {
  name: string;
  size_gb: number;
  mount: string;
}

export interface Snapshot {
  name: string;
  created_at: string;
  used_bytes: number;
  volumes: string[];
}

export interface PoolUsage {
  name: string;
  type: string;
  available: boolean;
  error?: string;
  used_bytes: number;
  available_bytes: number;
}

export interface UpdateRequest {
  limits?: Limits;
  autostart?: boolean;
  description?: string;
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

export interface GPU {
  index: number;
  name: string;
  uuid: string;
  memory_total_bytes: number;
  memory_used_bytes: number;
  utilization_percent: number;
  driver_version: string;
}

export type GPUNeed = 'required' | 'optional' | 'none';

export interface CatalogApp {
  id: string;
  version: string;
  category: string;
  name: string;
  description: string;
  third_party: boolean;
  gpu: GPUNeed;
  resources: { cores: number; memory_mb: number; disk_gb: number };
  has_icon: boolean;
}

export type SettingType = 'string' | 'number' | 'bool' | 'select' | 'secret';

export interface AppSetting {
  key: string;
  label: string;
  help?: string;
  type: SettingType;
  options?: string[];
  default?: string | number | boolean;
  required: boolean;
  generate: boolean;
}

export interface CatalogDetail extends CatalogApp {
  services: string[];
  images: string[];
  volumes: { name: string; size_gb: number; backup: boolean }[];
  ports: { name: string; internal: number; expose: string }[];
  settings: AppSetting[];
}

export type AppHealth = 'healthy' | 'unhealthy' | 'stopped' | 'unknown';

export interface InstalledApp {
  name: string;
  app_id: string;
  app_name: string;
  version: string;
  available_version: string;
  update_available: boolean;
  state: ContainerState;
  health: AppHealth;
  url: string;
  ipv4: string[];
  settings: Record<string, string>;
  installed_at: string;
  updated_at: string;
}

export interface CreateRequest {
  name: string;
  template?: { distro: string; release: string };
  gpu?: boolean;
  limits?: Partial<Limits>;
  autostart?: boolean;
  description?: string;
  volumes?: VolumeRequest[];
}

/** Two-factor state of the logged-in user. */
export interface TOTPStatus {
  enabled: boolean;
  recovery_codes_left: number;
}

/** An API token's metadata (SPEC §7.1); the secret is shown only on create. */
export interface ApiToken {
  id: number;
  name: string;
  created_at: string;
  expires_at: string | null;
  last_used_at: string | null;
  expired: boolean;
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
  login: (username: string, password: string, code?: string) =>
    request<{ user: User }>('POST', '/auth/login', code ? { username, password, code } : { username, password }),
  totp: () => request<TOTPStatus>('GET', '/auth/totp'),
  totpSetup: () => request<{ secret: string; uri: string }>('POST', '/auth/totp/setup'),
  totpEnable: (code: string) => request<{ recovery_codes: string[] }>('POST', '/auth/totp/enable', { code }),
  totpDisable: (password: string, code: string) => request<void>('POST', '/auth/totp/disable', { password, code }),
  totpRecoveryCodes: (code: string) => request<{ recovery_codes: string[] }>('POST', '/auth/totp/recovery-codes', { code }),
  logout: () => request<void>('POST', '/auth/logout'),
  me: () => request<{ user: User }>('GET', '/auth/me'),
  changePassword: (current: string, next: string) => request<void>('POST', '/auth/password', { current, new: next }),
  tokens: () => request<{ tokens: ApiToken[] }>('GET', '/auth/tokens'),
  createToken: (name: string, expiresAt: string | null) =>
    request<{ token: ApiToken; secret: string }>('POST', '/auth/tokens', { name, expires_at: expiresAt }),
  deleteToken: (id: number) => request<void>('DELETE', `/auth/tokens/${id}`),

  host: () => request<HostInfo>('GET', '/host'),
  stats: () => request<HostStats>('GET', '/host/stats'),
  capabilities: () => request<Capabilities>('GET', '/host/capabilities'),
  gpus: () => request<{ gpus: GPU[] }>('GET', '/host/gpus'),
  hostMetrics: (range: MetricsRange) => request<Metrics<HostMetricsPoint>>('GET', `/host/metrics?range=${range}`),
  containerMetrics: (name: string, range: MetricsRange) =>
    request<Metrics<ContainerMetricsPoint>>('GET', `/containers/${enc(name)}/metrics?range=${range}`),

  catalog: () => request<{ apps: CatalogApp[] }>('GET', '/catalog'),
  catalogApp: (id: string) => request<CatalogDetail>('GET', `/catalog/${enc(id)}`),
  apps: () => request<{ apps: InstalledApp[] }>('GET', '/apps'),
  installApp: (appId: string, name: string, settings: Record<string, string | number | boolean>) =>
    request<{ job_id: string }>('POST', '/apps', { app_id: appId, name, settings }),
  updateApp: (name: string) => request<{ job_id: string }>('POST', `/apps/${enc(name)}/update`),
  uninstallApp: (name: string, keepData: boolean) =>
    request<{ job_id: string }>('DELETE', `/apps/${enc(name)}?keep_data=${keepData}`),

  containers: () => request<{ containers: Container[] }>('GET', '/containers'),
  container: (name: string) => request<Container>('GET', `/containers/${enc(name)}`),
  createContainer: (req: CreateRequest) => request<{ job_id: string }>('POST', '/containers', req),
  startContainer: (name: string) => request<{ job_id: string }>('POST', `/containers/${enc(name)}/start`),
  stopContainer: (name: string) => request<{ job_id: string }>('POST', `/containers/${enc(name)}/stop`),
  restartContainer: (name: string) => request<{ job_id: string }>('POST', `/containers/${enc(name)}/restart`),
  deleteContainer: (name: string, force: boolean, keepVolumes: boolean) =>
    request<{ job_id: string }>('DELETE', `/containers/${enc(name)}?force=${force}&keep_volumes=${keepVolumes}`),
  updateContainer: (name: string, req: UpdateRequest) => request<{ job_id: string }>('PATCH', `/containers/${enc(name)}`, req),
  snapshots: (name: string) => request<{ snapshots: Snapshot[] }>('GET', `/containers/${enc(name)}/snapshots`),
  createSnapshot: (name: string, snap: string, includeVolumes: boolean) =>
    request<{ job_id: string }>('POST', `/containers/${enc(name)}/snapshots`, { name: snap, include_volumes: includeVolumes }),
  restoreSnapshot: (name: string, snap: string, discardNewer: boolean) =>
    request<{ job_id: string }>('POST', `/containers/${enc(name)}/snapshots/${enc(snap)}/restore`, {
      discard_newer: discardNewer,
    }),
  deleteSnapshot: (name: string, snap: string) =>
    request<{ job_id: string }>('DELETE', `/containers/${enc(name)}/snapshots/${enc(snap)}`),
  storage: () => request<{ pools: PoolUsage[] }>('GET', '/storage'),
  containerLog: (name: string) => request<{ lines: string[] }>('GET', `/containers/${enc(name)}/log?lines=200`),

  jobs: (limit = 20) => request<{ jobs: Job[] }>('GET', `/jobs?limit=${limit}`),
  job: (id: string) => request<Job>('GET', `/jobs/${enc(id)}`),
};

/** WebSocket URL of a container console on the current origin. */
export function consoleURL(name: string, cols: number, rows: number, loc: Location = location): string {
  const proto = loc.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${proto}//${loc.host}/api/v1/containers/${enc(name)}/console?cols=${cols}&rows=${rows}`;
}

/** Snapshot name rule (SPEC §5.2). */
export function validSnapshotName(name: string): boolean {
  return /^[a-z0-9][a-z0-9._-]{0,62}$/.test(name);
}

/** Volume name rule (SPEC §6.3). */
export function validVolumeName(name: string): boolean {
  return /^[a-z][a-z0-9-]{0,31}$/.test(name) && !name.endsWith('-');
}

/** Volume mount path rule (SPEC §6.3). */
export function validMountPath(path: string): boolean {
  if (path.length > 255 || !/^(\/[A-Za-z0-9._-]+)+$/.test(path)) return false;
  if (path.split('/').some((p) => p === '.' || p === '..')) return false;
  return !['/proc', '/sys', '/dev', '/run'].some((r) => path === r || path.startsWith(r + '/'));
}

/** Container name rule (SPEC §5.2), checked before sending. Names of
 * template builders (arilbox-build-*) are reserved (SPEC §5.5). */
export function validContainerName(name: string): boolean {
  return (
    /^[a-z][a-z0-9-]{0,62}$/.test(name) &&
    !name.endsWith('-') &&
    !['arilbox', 'host', 'default'].includes(name) &&
    !name.startsWith('arilbox-build-')
  );
}

/** URL of an app's catalog icon (served sandboxed by the daemon). */
export function iconURL(appId: string): string {
  return `/api/v1/catalog/${enc(appId)}/icon`;
}
