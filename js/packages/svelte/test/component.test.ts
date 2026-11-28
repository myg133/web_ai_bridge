import { beforeEach, describe, expect, it } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import type { WebSocketLike } from '@ai-bridge/core';
import { connect } from '../src/index';
import AiTool from '../src/AiTool.svelte';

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

function setup() {
  document.body.innerHTML = '<div id="app"></div>';
  const socket = new FakeSocket();
  const ai = connect({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket, headless: true });
  socket.open();
  return { socket, ai, target: document.getElementById('app')! };
}

describe('<AiTool>', () => {
  beforeEach(() => { document.body.innerHTML = ''; });

  it('挂载即注册工具，卸载即撤销', async () => {
    const { ai, target } = setup();

    const app = mount(AiTool, {
      target,
      props: {
        ai,
        name: 'order.submit',
        description: '提交订单',
        inputSchema: { type: 'object', properties: {} },
        onInvoke: () => ({ submitted: true }),
      },
    });

    flushSync(); // 让组件真正挂载（onDestroy 才会注册）

    expect(ai.host.registeredToolNames()).toContain('order.submit');

    await unmount(app);
    flushSync();
    expect(ai.host.registeredToolNames()).not.toContain('order.submit');
    ai.dispose();
  });

  it('handler 抛错时返回结构化错误而非崩溃', async () => {
    const { ai, target } = setup();
    let captured: unknown = null;
    ai.host.defineTool(
      { name: 'probe', description: 'd', inputSchema: { type: 'object' } },
      (args) => { captured = args; return { ok: true }; },
    );
    // 直接验证 AiTool 的错误包装
    const app = mount(AiTool, {
      target,
      props: {
        ai,
        name: 'boom',
        description: 'd',
        inputSchema: { type: 'object' },
        onInvoke: () => { throw new Error('理财失败'); },
      },
    });
    flushSync();

    // 通过 host 内部 handler 调用
    const host = ai.host as any;
    const handler = host.handlers.get('boom');
    const r = await handler({});
    expect(r.ok).toBe(false);
    expect(r.error.message).toBe('理财失败');
    expect(r.error.retriable).toBe(true);

    await unmount(app);
    flushSync();
    ai.dispose();
  });

  it('minTrust 透传给服务端', async () => {
    const { ai, target } = setup();
    const app = mount(AiTool, {
      target,
      props: {
        ai,
        name: 'danger.click',
        description: '点提交',
        inputSchema: { type: 'object' },
        minTrust: 3,
        onInvoke: () => ({ ok: true }),
      },
    });
    flushSync();

    const reg = ai.host as any;
    expect(reg.specs.get('danger.click')?.minTrust).toBe(3);
    await unmount(app);
    flushSync();
    ai.dispose();
  });
});
