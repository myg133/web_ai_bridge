import { describe, expect, it, vi } from 'vitest';
import type { WebSocketLike } from '@ai-bridge/core';
import { createEmbed } from '../src/embed';
import type { EmbedConfig } from '../src/config';

class FakeSocket implements WebSocketLike {
  sent: string[] = [];
  onopen: ((ev: unknown) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  send(d: string) {
    this.sent.push(d);
  }
  close() {}
  open() {
    this.onopen?.({});
  }
  emit(m: unknown) {
    this.onmessage?.({ data: JSON.stringify(m) });
  }
  all(type: string): any[] {
    return this.sent.map((s) => JSON.parse(s)).filter((m) => m.type === type);
  }
}

const baseConfig: EmbedConfig = {
  site: 'acme',
  wsUrl: 'wss://example.com/ws',
  credentialType: 'bearer',
  position: 'bottom-right',
  title: 'AI 助手',
  autoMount: true,
};

function boot(cfg: Partial<EmbedConfig> = {}, headless = false) {
  document.body.innerHTML = '<button>提交订单</button>';
  const socket = new FakeSocket();
  const embed = createEmbed({
    config: { ...baseConfig, ...cfg },
    doc: document,
    win: window,
    socketFactory: () => socket,
    headless,
  });
  socket.open();
  return { socket, embed };
}

const shadowQ = <T extends Element>(sel: string): T => {
  const host = document.getElementById('ai-bridge-widget-host');
  if (!host?.shadowRoot) throw new Error('widget not mounted');
  const el = host.shadowRoot.querySelector<T>(sel);
  if (!el) throw new Error(`missing ${sel}`);
  return el;
};

describe('createEmbed', () => {
  it('sends page.hello with configured credentials', () => {
    const { socket } = boot({ token: 'tok-1', credentialType: 'cookie' });
    const hello = socket.all('page.hello').at(-1);
    expect(hello.userToken).toBe('tok-1');
    expect(hello.credentialType).toBe('cookie');
  });

  it('registers DOM tools via mountAi', () => {
    const { socket } = boot();
    const reg = socket.all('tool.register').at(-1);
    const names = reg.tools.map((t: any) => t.name);
    expect(names).toContain('read_page');
    expect(names).toContain('click');
  });

  it('reports a snapshot after sync', () => {
    const { socket } = boot();
    const ups = socket.all('snapshot.update');
    expect(ups.length).toBeGreaterThanOrEqual(1);
    expect(ups.at(-1).snapshot.elements.length).toBeGreaterThanOrEqual(1);
  });

  it('renders the widget when not headless', () => {
    boot();
    expect(document.getElementById('ai-bridge-widget-host')).not.toBeNull();
    expect(shadowQ('.aib-launcher')).toBeTruthy();
  });

  it('does not render the widget when headless', () => {
    boot({}, true);
    expect(document.getElementById('ai-bridge-widget-host')).toBeNull();
  });

  it('send() posts chat.message and shows a typing bubble', () => {
    const { socket, embed } = boot();
    embed.send('帮我下单');

    expect(socket.all('chat.message').at(-1).text).toBe('帮我下单');
    const msgs = shadowQ('.aib-messages').querySelectorAll('.aib-msg');
    expect(msgs.length).toBeGreaterThanOrEqual(1);
  });

  it('streams deltas into the assistant bubble', () => {
    const { socket, embed } = boot();
    embed.send('下单');
    socket.emit({ type: 'chat.delta', turnId: 't1', text: '下单' });
    socket.emit({ type: 'chat.delta', turnId: 't1', text: '完成' });
    // 节流渲染：done 时会冲刷出完整内容
    socket.emit({ type: 'chat.done', turnId: 't1', stopReason: 'end_turn' });

    const msgs = Array.from(shadowQ('.aib-messages').querySelectorAll('.aib-msg'));
    const assistant = msgs.find((m) => m.getAttribute('data-role') === 'assistant');
    expect(assistant?.textContent).toBe('下单完成');
  });

  it('chat.done finishes the bubble and clears busy', () => {
    const { socket, embed } = boot();
    embed.send('x');
    socket.emit({ type: 'chat.delta', turnId: 't1', text: 'ok' });
    socket.emit({ type: 'chat.done', turnId: 't1', stopReason: 'end_turn' });

    expect(shadowQ<HTMLElement>('.aib-send').textContent).toBe('发送');
  });

  it('chat.error surfaces as an error bubble', () => {
    const { socket, embed } = boot();
    embed.send('x');
    socket.emit({ type: 'chat.error', turnId: 't1', message: '模型不可用' });

    const err = Array.from(shadowQ('.aib-messages').querySelectorAll('.aib-msg')).find(
      (m) => m.getAttribute('data-role') === 'error',
    );
    expect(err?.textContent).toBe('模型不可用');
  });

  it('cancelled stop reason shows a system notice', () => {
    const { socket, embed } = boot();
    embed.send('x');
    socket.emit({ type: 'chat.done', turnId: 't1', stopReason: 'cancelled' });

    const sys = Array.from(shadowQ('.aib-messages').querySelectorAll('.aib-msg')).find(
      (m) => m.getAttribute('data-role') === 'system',
    );
    expect(sys?.textContent).toBe('已停止生成');
  });

  it('open/close/toggle control panel visibility', () => {
    const { embed } = boot();
    const panel = shadowQ<HTMLElement>('.aib-panel');
    embed.open();
    expect(panel.hidden).toBe(false);
    embed.close();
    expect(panel.hidden).toBe(true);
    embed.toggle();
    expect(panel.hidden).toBe(false);
  });

  it('destroy removes UI and stops the client', () => {
    const { embed } = boot();
    expect(document.getElementById('ai-bridge-widget-host')).not.toBeNull();
    embed.destroy();
    expect(document.getElementById('ai-bridge-widget-host')).toBeNull();
  });

  it('widget submit sends a chat message', () => {
    const { socket, embed } = boot();
    embed.open();
    const input = shadowQ<HTMLTextAreaElement>('.aib-input');
    input.value = '来自浮层';
    input.dispatchEvent(new Event('input'));
    shadowQ<HTMLElement>('.aib-send').click();

    expect(socket.all('chat.message').at(-1).text).toBe('来自浮层');
  });

  it('stop button cancels the turn', () => {
    const { socket, embed } = boot();
    embed.send('x');
    socket.emit({ type: 'chat.delta', turnId: 'turn-abc', text: 'a' });

    const btn = shadowQ<HTMLElement>('.aib-send');
    expect(btn.textContent).toBe('停止');
    btn.click();
    // cancel 需要 turnId；ChatClient 从 delta 里记住了
    expect(socket.all('chat.cancel').length).toBeGreaterThanOrEqual(1);
  });

  it('connect() updates credentials and reconnects', () => {
    const sockets: FakeSocket[] = [];
    document.body.innerHTML = '';
    const embed = createEmbed({
      config: baseConfig,
      doc: document,
      win: window,
      socketFactory: () => {
        const s = new FakeSocket();
        sockets.push(s);
        return s;
      },
      headless: true,
    });
    sockets[0]!.open();

    embed.connect({ token: 'new-token', credentialType: 'bearer' });
    expect(sockets.length).toBe(2);
    sockets[1]!.open();
    expect(sockets[1]!.all('page.hello').at(-1).userToken).toBe('new-token');
  });

  it('responds to tool.invoke from the server', async () => {
    const { socket } = boot();
    // 模拟服务端下发 read_page
    socket.emit({ type: 'tool.invoke', invokeId: 'i1', name: 'read_page', args: {} });
    await new Promise((r) => setTimeout(r, 10));

    const result = socket.all('tool.result').at(-1);
    expect(result.invokeId).toBe('i1');
    expect(result.result.ok).toBe(true);
  });

  it('tool.invoke click actually clicks the host DOM', async () => {
    const clicked = vi.fn();
    document.body.innerHTML = '';
    document.body.innerHTML = '<button id="b">提交</button>';
    document.getElementById('b')!.addEventListener('click', clicked);

    const socket = new FakeSocket();
    const embed = createEmbed({
      config: baseConfig,
      doc: document,
      win: window,
      socketFactory: () => socket,
      headless: true,
    });
    socket.open();
    // 先拿快照
    socket.emit({ type: 'tool.invoke', invokeId: 'i0', name: 'read_page', args: {} });
    await new Promise((r) => setTimeout(r, 10));
    const snap = socket.all('tool.result').at(-1).result.data;
    const handle = snap.elements[0].handle;

    socket.emit({ type: 'tool.invoke', invokeId: 'i1', name: 'click', args: { handle } });
    await new Promise((r) => setTimeout(r, 10));

    expect(clicked).toHaveBeenCalledTimes(1);
    embed.destroy();
  });
});
