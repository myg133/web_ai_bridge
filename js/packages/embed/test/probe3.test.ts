import { describe, it, vi } from 'vitest';
import { createEmbed } from '../src/embed';
import type { EmbedConfig } from '../src/config';
import type { WebSocketLike } from '@ai-bridge/core';

class FakeSocket implements WebSocketLike {
  sent: string[] = [];
  onopen: ((ev: unknown) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  send(d: string) { this.sent.push(d); }
  close() {}
  open() { this.onopen?.({}); }
  emit(m: unknown) { this.onmessage?.({ data: JSON.stringify(m) }); }
  all(t: string): any[] { return this.sent.map(s => JSON.parse(s)).filter(m => m.type === t); }
}

const cfg: EmbedConfig = {
  site: 'd', wsUrl: 'ws://x/ws', credentialType: 'bearer',
  position: 'bottom-right', title: 'T', autoMount: true,
};

describe('PROBE: 完整 embed 信任度链路', () => {
  it('点击按钮后是否真的发出 trust.set', async () => {
    document.body.innerHTML = '';
    const socket = new FakeSocket();
    const embed = createEmbed({
      config: cfg, doc: document, win: window,
      socketFactory: () => socket,
    });
    socket.open();

    // 模拟服务端下发 page.ready
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'assist', maxTrustLevel: 'act' });
    await new Promise(r => setTimeout(r, 10));

    const host = document.getElementById('ai-bridge-widget-host')!;
    const sr = host.shadowRoot!;
    const btns = Array.from(sr.querySelectorAll('.aib-trust-btn')) as HTMLButtonElement[];

    console.log('=== 状态 ===');
    console.log('btn count:', btns.length);
    console.log('disabled:', btns.map(b => b.disabled));
    console.log('pressed:', btns.map(b => b.getAttribute('aria-pressed')));
    console.log('hint:', sr.querySelector('.aib-trust-hint')?.textContent);

    // 点「提交 act」
    console.log('=== 点击第三个按钮（提交）===');
    btns[2]!.click();
    await new Promise(r => setTimeout(r, 10));

    const sent = socket.all('trust.set');
    console.log('发出的 trust.set 条数:', sent.length, sent);
    expect(sent.length).toBeGreaterThan(0);
  });
});
