<script lang="ts">
  import { FitAddon } from '@xterm/addon-fit';
  import { Terminal } from '@xterm/xterm';
  import '@xterm/xterm/css/xterm.css';
  import { consoleURL } from '../lib/api';
  import { t } from '../lib/i18n';

  let { name }: { name: string } = $props();

  let host: HTMLDivElement;
  let status = $state<'connecting' | 'connected' | 'closed'>('connecting');
  let attempt = $state(0);

  // One terminal per mount; a new WebSocket per (re)connect attempt.
  $effect(() => {
    void attempt;
    const term = new Terminal({
      cursorBlink: true,
      fontFamily: getComputedStyle(document.documentElement).getPropertyValue('--mono') || 'monospace',
      fontSize: 14,
      scrollback: 5000,
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(host);
    fit.fit();

    status = 'connecting';
    const ws = new WebSocket(consoleURL(name, term.cols, term.rows));
    ws.binaryType = 'arraybuffer';
    const enc = new TextEncoder();

    ws.onopen = () => {
      status = 'connected';
      term.focus();
    };
    ws.onmessage = (e: MessageEvent) => {
      if (e.data instanceof ArrayBuffer) term.write(new Uint8Array(e.data));
    };
    ws.onclose = () => {
      status = 'closed';
      term.write(`\r\n[${t('console.closed')}]\r\n`);
    };
    const input = term.onData((d) => {
      if (ws.readyState === WebSocket.OPEN) ws.send(enc.encode(d));
    });
    const resize = term.onResize(({ cols, rows }) => {
      if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type: 'resize', cols, rows }));
    });
    const ro = new ResizeObserver(() => fit.fit());
    ro.observe(host);

    return () => {
      ro.disconnect();
      input.dispose();
      resize.dispose();
      ws.onclose = null;
      ws.close();
      term.dispose();
    };
  });
</script>

<div class="bar">
  <span class="muted" role="status">{t(`console.${status}`)}</span>
  {#if status === 'closed'}
    <button type="button" onclick={() => attempt++}>{t('action.reconnect')}</button>
  {/if}
</div>
<div class="term" bind:this={host} role="region" aria-label={t('console.label', { name })}></div>

<style>
  .bar {
    display: flex;
    align-items: center;
    gap: 1rem;
    margin-block-end: 0.5rem;
  }
  .term {
    block-size: min(70vh, 40rem);
    background: #000;
    border-radius: var(--radius);
    padding: 0.4rem;
  }
</style>
