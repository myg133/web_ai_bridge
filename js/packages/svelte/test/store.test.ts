import { beforeEach, describe, expect, it } from 'vitest';
import type { WebSocketLike } from '@ai-bridge/core';
import { createAiStore, connect } from '../src/index';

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
  all(type: string): any[] {
    return this.sent.map((s) => { try { return JSON.parse(s); } catch { return {}; } })
      .filter((m) => m.type === type);
  }
}

function setup(extra: Record<string, unknown> = {}) {
  const socket = new FakeSocket();
  return { socket, opts: { wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket, ...extra } };
}

describe('connect', () => {
  beforeEach(() => { document.body.innerHTML = ''; });

  it('返回完整句柄', () => {
    const { opts } = setup();
    const ai = connect(opts);
    expect(ai.client).toBeTruthy();
    expect(ai.chat).toBeTruthy();
    expect(ai.host).toBeTruthy();
    expect(ai.dom).toBeTruthy(); // 默认挂载 DOM 能力
    ai.dispose();
  });

  it('headless 时不挂载 DOM', () => {
    const { opts } = setup({ headless: true });
    const ai = connect(opts);
    expect(ai.dom).toBeNull();
    ai.dispose();
  });

  it('发送 page.hello 时带 svelte 能力标签', () => {
    const { socket, opts } = setup();
    const ai = connect(opts);
    socket.open();
    ai.dispose();
    const hello = socket.all('page.hello')[0];
    expect(hello?.capabilities).toContain('svelte');
  });

  it('dispose 先注销工具再断开', () => {
    const { socket, opts } = setup();
    const ai = connect(opts);
    socket.open();
    const names = ai.host.registeredToolNames();
    expect(names.length).toBeGreaterThan(0);
    ai.dispose();
    // 断开后的最后一帧应是 tool.unregister 或 ws 关闭前无残留
    const unreg = socket.all('tool.unregister');
    expect(unreg.length).toBeGreaterThan(0);
  });

  it('setTrust 生效并可被服务端校正', () => {
    const { socket, opts } = setup();
    const ai = connect(opts);
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'assist', maxTrustLevel: 'act' });
    ai.setTrust(3);
    expect(socket.all('trust.set').length).toBe(1);
    // 服务端校正为 assist
    socket.emit({ type: 'trust.changed', trustLevel: 'assist' });
    expect(ai.state().trust.level).toBe(2);
    ai.dispose();
  });
});

describe('createAiStore', () => {
  beforeEach(() => { document.body.innerHTML = ''; });

  it('订阅时立即推送当前状态（Svelte store 契约）', () => {
    const { opts } = setup();
    const store = createAiStore(opts);
    const seen: unknown[] = [];
    store.subscribe((s) => seen.push(s));
    expect(seen.length).toBe(1); // 立即推一次
    expect(seen[0]).toMatchObject({ ready: false, error: null });
    store.dispose();
  });

  it('page.ready 后 ready 变 true', () => {
    const { socket, opts } = setup();
    const store = createAiStore(opts);
    const states: any[] = [];
    store.subscribe((s) => states.push(s));
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'act' });
    expect(states[states.length - 1].ready).toBe(true);
    store.dispose();
  });

  it('信任度变化触发订阅', () => {
    const { socket, opts } = setup();
    const store = createAiStore(opts);
    const states: any[] = [];
    store.subscribe((s) => states.push(s));
    socket.open();
    socket.emit({ type: 'trust.changed', trustLevel: 'act', maxTrustLevel: 'act' });
    expect(states[states.length - 1].trust.level).toBe(3);
    store.dispose();
  });

  it('send 委托给 chat', () => {
    const { socket, opts } = setup();
    const store = createAiStore(opts);
    socket.open();
    store.send('帮我提交订单');
    expect(socket.all('chat.message')[0].text).toBe('帮我提交订单');
    store.dispose();
  });

  it('取消订阅后不再收到通知', () => {
    const { socket, opts } = setup();
    const store = createAiStore(opts);
    let count = 0;
    const unsub = store.subscribe(() => { count += 1; });
    const after = count;
    unsub();
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'act' });
    expect(count).toBe(after);
    store.dispose();
  });
});
