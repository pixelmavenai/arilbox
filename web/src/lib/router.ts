// Hash routes, so the daemon only ever serves index.html and the setup
// token in "#/setup?token=…" never reaches a server.

export type Route =
  | { name: 'dashboard' }
  | { name: 'containers' }
  | { name: 'catalog' }
  | { name: 'apps' }
  | { name: 'container'; container: string; tab: 'overview' | 'snapshots' | 'console' | 'log' }
  | { name: 'settings' }
  | { name: 'setup'; token: string }
  | { name: 'login' };

/** Parses a location hash such as "#/containers/web/console". */
export function parseHash(hash: string): Route {
  const raw = hash.replace(/^#/, '');
  const [path = '', query = ''] = raw.split('?', 2);
  const parts = path.split('/').filter(Boolean).map((p) => {
    try {
      return decodeURIComponent(p);
    } catch {
      return p;
    }
  });
  switch (parts[0]) {
    case undefined:
    case 'dashboard':
      return { name: 'dashboard' };
    case 'containers': {
      if (parts[1] === undefined) {
        return { name: 'containers' };
      }
      const tab = parts[2] === 'console' || parts[2] === 'log' || parts[2] === 'snapshots' ? parts[2] : 'overview';
      return { name: 'container', container: parts[1], tab };
    }
    case 'catalog':
      return { name: 'catalog' };
    case 'apps':
      return { name: 'apps' };
    case 'settings':
      return { name: 'settings' };
    case 'setup':
      return { name: 'setup', token: new URLSearchParams(query).get('token') ?? '' };
    case 'login':
      return { name: 'login' };
    default:
      return { name: 'dashboard' };
  }
}

/** Builds the hash for a route. */
export function href(route: Route): string {
  switch (route.name) {
    case 'dashboard':
      return '#/';
    case 'containers':
      return '#/containers';
    case 'container': {
      const base = `#/containers/${encodeURIComponent(route.container)}`;
      return route.tab === 'overview' ? base : `${base}/${route.tab}`;
    }
    case 'catalog':
      return '#/catalog';
    case 'apps':
      return '#/apps';
    case 'settings':
      return '#/settings';
    case 'setup':
      return route.token ? `#/setup?token=${encodeURIComponent(route.token)}` : '#/setup';
    case 'login':
      return '#/login';
  }
}
