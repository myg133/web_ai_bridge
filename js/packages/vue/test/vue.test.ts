import { beforeEach, describe, expect, it } from 'vitest';
import { defineComponent, h, nextTick } from 'vue';
import { mount } from '@vue/test-utils';
import type { WebSocketLike } from '@ai-bridge/core';
import { createBridge, isDisposed } from '@ai-bridge/lifecycle';
import { useAiBridge, useAiTrust } from '../src/index';
import AiTool from '../src/AiTool.vue';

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
    return this.sent.map((s) => { try { return JSON.parse(s); } catch { return {}; } })
      .filter((m) => m.type === type);
  }
}

function makeSocket() { return new FakeSocket(); }

describe('useAiBridge', () => {
  beforeEach(() => { document.body.innerHTML = '<button>x</button>'; });

  it('返回完整 API', () => {
    const socket = makeSocket();
    let api: any = null;
    const Comp = defineComponent({
      setup() { api = useAiBridge({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket }); return () => h('div'); },
    });
    const w = mount(Comp);
    expect(api.bridge).toBeTruthy();
    expect(api.chat).toBeTruthy();
    expect(api.state.value).toMatchObject({ ready: false, error: null });
    w.unmount();
  });

  it('状态响应式更新', async () => {
    const socket = makeSocket();
    let api: any = null;
    const Comp = defineComponent({
      setup() { api = useAiBridge({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket }); return () => h('div'); },
    });
    const w = mount(Comp);
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'act', maxTrustLevel: 'act' });
    await nextTick();
    expect(api.state.value.ready).toBe(true);
    expect(api.state.value.trust.level).toBe(3);
    w.unmount();
  });

  it('卸载时自动 dispose（先注销工具再断开）', () => {
    const socket = makeSocket();
    let api: any = null;
    const Comp = defineComponent({
      setup() {
        api = useAiBridge({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket });
        return () => h('div');
      },
    });
    const w = mount(Comp);
    socket.open();
    api.defineTool({ name: 't1', description: 'd', inputSchema: { type: 'object' } }, async () => ({ ok: true }));
    const before = socket.sent.length;

    w.unmount();

    const after = socket.sent.slice(before).map((s) => JSON.parse(s));
    expect(after.some((m) => m.type === 'tool.unregister')).toBe(true);
    expect(socket.closed).toBe(true);
    expect(isDisposed(api.bridge)).toBe(true);
  });

  it('组件外调用不注册卸载钩子，句柄仍可用', () => {
    const socket = makeSocket();
    const api = useAiBridge({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket });
    socket.open();
    expect(isDisposed(api.bridge)).toBe(false);
    api.dispose();
    expect(isDisposed(api.bridge)).toBe(true);
  });

  it('setTrust 乐观更新', () => {
    const socket = makeSocket();
    let api: any = null;
    const Comp = defineComponent({
      setup() { api = useAiBridge({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket }); return () => h('div'); },
    });
    const w = mount(Comp);
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'assist', maxTrustLevel: 'act' });
    api.setTrust(3);
    expect(socket.all('trust.set').length).toBe(1);
    w.unmount();
  });

  it('trustOptions 受门禁裁剪', () => {
    const socket = makeSocket();
    let api: any = null;
    const Comp = defineComponent({
      setup() { api = useAiBridge({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket }); return () => h('div'); },
    });
    const w = mount(Comp);
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'guide', maxTrustLevel: 'assist' });
    expect(api.trustOptions()).toEqual([1, 2]);
    w.unmount();
  });
});

describe('useAiTrust', () => {
  beforeEach(() => { document.body.innerHTML = '<button>x</button>'; });

  it('信任度变化时同步', async () => {
    const socket = makeSocket();
    const bridge = createBridge({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket });
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'guide', maxTrustLevel: 'act' });

    let api: any = null;
    const Comp = defineComponent({
      setup() { api = useAiTrust(bridge); return () => h('div'); },
    });
    const w = mount(Comp);

    socket.emit({ type: 'trust.changed', trustLevel: 'act', maxTrustLevel: 'act' });
    await nextTick();
    expect(api.trust.value.level).toBe(3);
    expect(api.options.value).toEqual([1, 2, 3]);

    w.unmount();
    bridge.dispose();
  });
});

describe('<AiTool>', () => {
  beforeEach(() => { document.body.innerHTML = '<button>x</button>'; });

  it('挂载即注册，卸载即撤销', async () => {
    const socket = makeSocket();
    const bridge = createBridge({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket, headless: true });
    socket.open();

    const w = mount(AiTool, {
      props: {
        ai: bridge,
        name: 'order.submit',
        description: '提交订单',
        inputSchema: { type: 'object' },
        onInvoke: async () => ({ ok: true }),
      },
    });

    expect(bridge.host.registeredToolNames()).toContain('order.submit');
    w.unmount();
    expect(bridge.host.registeredToolNames()).not.toContain('order.submit');
    bridge.dispose();
  });

  it('handler 抛错包装成结构化错误', async () => {
    const socket = makeSocket();
    const bridge = createBridge({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket, headless: true });
    socket.open();

    const w = mount(AiTool, {
      props: {
        ai: bridge,
        name: 'boom',
        description: 'd',
        inputSchema: { type: 'object' },
        onInvoke: () => { throw new Error('库存不足'); },
      },
    });

    const handlers = (bridge.host as any).handlers as Map<string, Function>;
    const r = await handlers.get('boom')!({});
    expect(r.ok).toBe(false);
    expect(r.error.message).toBe('库存不足');
    expect(r.error.retriable).toBe(true);

    w.unmount();
    bridge.dispose();
  });

  it('minTrust 透传', () => {
    const socket = makeSocket();
    const bridge = createBridge({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket, headless: true });
    socket.open();
    const w = mount(AiTool, {
      props: {
        ai: bridge,
        name: 'danger',
        description: 'd',
        inputSchema: { type: 'object' },
        minTrust: 3,
        onInvoke: async () => ({ ok: true }),
      },
    });
    const specs = (bridge.host as any).specs as Map<string, any>;
    expect(specs.get('danger')?.minTrust).toBe(3);
    w.unmount();
    bridge.dispose();
  });

  it('同名工具两个实例，先卸载的不连坐', async () => {
    const socket = makeSocket();
    const bridge = createBridge({ wsUrl: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket, headless: true });
    socket.open();

    const props = {
      ai: bridge, name: 'shared', description: 'd',
      inputSchema: { type: 'object' }, onInvoke: async () => ({ ok: true }),
    };
    const w1 = mount(AiTool, { props });
    const w2 = mount(AiTool, { props });
    expect(bridge.host.registeredToolNames()).toContain('shared');

    w1.unmount();
    // 第二个实例仍持有，工具不能消失
    expect(bridge.host.registeredToolNames()).toContain('shared');

    w2.unmount();
    expect(bridge.host.registeredToolNames()).not.toContain('shared');
    bridge.dispose();
  });
});
