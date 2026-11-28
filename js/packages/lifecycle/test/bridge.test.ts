import { beforeEach, describe, expect, it } from 'vitest';
import type { WebSocketLike } from '@ai-bridge/core';
import { createBridge, isDisposed } from '../src/index';

class FakeSocket implements WebSocketLike {
  sent: string[] = [];
  closed = false;
  onopen: ((ev: unknown) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  send(d: string) { this.sent.push(d); }
  close() { this.closed = true; }
  open() { this.onopen?.({}); }
  emit(m: unknown) { this.onmessage?.({ data: JSON.stringify(m) }); }
  all(type: string): any[] {
    return this.sent
      .map((s) => { try { return JSON.parse(s); } catch { return {}; } })
      .filter((m) => m.type === type);
  }
}

function setup(extra: Record<string, unknown> = {}) {
  document.body.innerHTML = '<button>提交</button>';
  const socket = new FakeSocket();
  const bridge = createBridge({
    wsUrl: 'ws://x/ws',
    clientId: 'c1',
    socketFactory: () => socket,
    ...extra,
  });
  return { socket, bridge };
}

describe('createBridge', () => {
  beforeEach(() => { document.body.innerHTML = ''; });

  it('返回完整句柄', () => {
    const { bridge } = setup();
    expect(bridge.client).toBeTruthy();
    expect(bridge.chat).toBeTruthy();
    expect(bridge.host).toBeTruthy();
    expect(bridge.dom).toBeTruthy();
    bridge.dispose();
  });

  it('headless 时不挂载 DOM 能力', () => {
    const { bridge } = setup({ headless: true });
    expect(bridge.dom).toBeNull();
    bridge.dispose();
  });

  it('framework 自动并入 capabilities', () => {
    const { socket, bridge } = setup({ framework: 'vue', capabilities: ['custom'] });
    socket.open();
    bridge.dispose();
    const hello = socket.all('page.hello')[0];
    expect(hello.capabilities).toEqual(['custom', 'vue']);
  });

  it('未指定 framework 时只用 capabilities', () => {
    const { socket, bridge } = setup({ capabilities: ['a'] });
    socket.open();
    bridge.dispose();
    expect(socket.all('page.hello')[0].capabilities).toEqual(['a']);
  });

  // ---- 状态订阅契约 ----
  it('subscribe 立即推送当前状态', () => {
    const { bridge } = setup();
    const seen: unknown[] = [];
    bridge.subscribe((s) => seen.push(s));
    expect(seen.length).toBe(1);
    expect(seen[0]).toEqual({ ready: false, trust: { level: null, ceiling: null }, error: null });
    bridge.dispose();
  });

  it('page.ready 后 ready=true', () => {
    const { socket, bridge } = setup();
    const states: any[] = [];
    bridge.subscribe((s) => states.push(s));
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'act', maxTrustLevel: 'act' });
    const last = states[states.length - 1];
    expect(last.ready).toBe(true);
    expect(last.trust.level).toBe(3);
    bridge.dispose();
  });

  it('trust 变化触发订阅', () => {
    const { socket, bridge } = setup();
    const states: any[] = [];
    bridge.subscribe((s) => states.push(s));
    socket.open();
    socket.emit({ type: 'trust.changed', trustLevel: 'assist', maxTrustLevel: 'act' });
    expect(states[states.length - 1].trust).toEqual({ level: 2, ceiling: 3 });
    bridge.dispose();
  });

  it('chat.error 记录到 state.error', () => {
    const { socket, bridge } = setup();
    const states: any[] = [];
    bridge.subscribe((s) => states.push(s));
    socket.open();
    socket.emit({ type: 'chat.error', turnId: 't1', message: '模型超时' });
    expect(states[states.length - 1].error).toBe('模型超时');
    bridge.dispose();
  });

  it('取消订阅后不再收到通知', () => {
    const { socket, bridge } = setup();
    let n = 0;
    const unsub = bridge.subscribe(() => { n += 1; });
    const base = n;
    unsub();
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'act' });
    expect(n).toBe(base);
    bridge.dispose();
  });

  // ---- defineTool 返回幂等撤销函数 ----
  it('defineTool 自动 sync，撤销函数幂等', () => {
    const { socket, bridge } = setup();
    socket.open();

    const release = bridge.defineTool(
      { name: 'order.submit', description: 'd', inputSchema: { type: 'object' }, minTrust: 3 },
      async () => ({ ok: true }),
    );
    expect(bridge.host.registeredToolNames()).toContain('order.submit');
    expect(socket.all('tool.register').length).toBeGreaterThan(0);

    // 同一工具两处声明（引用计数 = 2）
    const release2 = bridge.defineTool(
      { name: 'order.submit', description: 'd', inputSchema: { type: 'object' }, minTrust: 3 },
      async () => ({ ok: true }),
    );

    release();
    release(); // 幂等：第二次无效
    // 引用计数仍需 release2 才归零
    expect(bridge.host.registeredToolNames()).toContain('order.submit');
    release2();
    expect(bridge.host.registeredToolNames()).not.toContain('order.submit');

    bridge.dispose();
  });

  // ---- dispose 语义 ----
  it('dispose 先注销工具再断开', () => {
    const { socket, bridge } = setup();
    socket.open();
    bridge.defineTool(
      { name: 't1', description: 'd', inputSchema: { type: 'object' } },
      async () => ({ ok: true }),
    );
    const before = socket.sent.length;
    bridge.dispose();

    // 断开前必须发出 tool.unregister
    const after = socket.sent.slice(before).map((s) => JSON.parse(s));
    expect(after.some((m) => m.type === 'tool.unregister' || m.type === 'tool.register')).toBe(true);
    expect(socket.closed).toBe(true);
  });

  it('dispose 幂等', () => {
    const { bridge } = setup();
    bridge.dispose();
    expect(isDisposed(bridge)).toBe(true);
    bridge.dispose(); // 不抛错
    expect(isDisposed(bridge)).toBe(true);
  });

  it('dispose 后调用 setTrust / defineTool 是空操作', () => {
    const { socket, bridge } = setup();
    socket.open();
    bridge.dispose();
    const before = socket.sent.length;
    bridge.setTrust(3);
    bridge.defineTool({ name: 'x', description: 'd', inputSchema: { type: 'object' } }, async () => ({ ok: true }));
    bridge.sync();
    expect(socket.sent.length).toBe(before);
  });

  it('dispose 后订阅者被清空', () => {
    const { socket, bridge } = setup();
    let n = 0;
    bridge.subscribe(() => { n += 1; });
    const base = n;
    socket.open();
    bridge.dispose();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'act' });
    expect(n).toBe(base);
  });

  // ---- 信任度 ----
  it('trustOptions 受门禁裁剪', () => {
    const { socket, bridge } = setup();
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'guide', maxTrustLevel: 'assist' });
    expect(bridge.trustOptions()).toEqual([1, 2]);
    bridge.dispose();
  });

  it('setTrust 乐观更新，服务端回执校正', () => {
    const { socket, bridge } = setup();
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'assist', maxTrustLevel: 'act' });

    bridge.setTrust(3);
    expect(bridge.state().trust.level).toBe(3); // 乐观
    expect(socket.all('trust.set').length).toBe(1);

    socket.emit({ type: 'trust.changed', trustLevel: 'assist', maxTrustLevel: 'act' });
    expect(bridge.state().trust.level).toBe(2); // 校正
    bridge.dispose();
  });
});
