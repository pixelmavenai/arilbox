import { writeFileSync } from 'node:fs';
import { svelte } from '@sveltejs/vite-plugin-svelte';
import type { Plugin } from 'vite';
import { defineConfig } from 'vitest/config';

// bundledPackages writes the npm packages whose code ends up in the build to
// the file named by ARILBOX_BUNDLED_LIST (JSON array of names), so the Debian
// package can ship their licenses (scripts/notices). Off for normal builds.
function bundledPackages(): Plugin {
  return {
    name: 'arilbox-bundled-packages',
    apply: 'build',
    generateBundle(_options, bundle) {
      const out = process.env.ARILBOX_BUNDLED_LIST;
      if (!out) return;
      const names = new Set<string>();
      for (const chunk of Object.values(bundle)) {
        if (chunk.type !== 'chunk') continue;
        for (const id of chunk.moduleIds) {
          const i = id.lastIndexOf('/node_modules/');
          if (i < 0) continue;
          const parts = id.slice(i + '/node_modules/'.length).split('/');
          names.add(parts[0].startsWith('@') ? `${parts[0]}/${parts[1]}` : parts[0]);
        }
      }
      writeFileSync(out, JSON.stringify([...names].sort(), null, 2) + '\n');
    },
  };
}

// `npm run dev` serves the UI on http://localhost:5173 and proxies the API
// (including the console WebSocket) to a running arilboxd. The Host header
// is kept, so the daemon's same-origin WebSocket check still passes.
const daemon = process.env.ARILBOX_URL ?? 'https://127.0.0.1:8443';

export default defineConfig({
  plugins: [svelte(), bundledPackages()],
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    assetsDir: 'assets',
    sourcemap: false,
  },
  server: {
    proxy: {
      '/api': { target: daemon, secure: false, ws: true, changeOrigin: false },
    },
  },
  test: {
    environment: 'node',
    include: ['src/**/*.test.ts'],
  },
});
