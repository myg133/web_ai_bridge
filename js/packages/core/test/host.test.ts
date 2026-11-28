import { describe, expect, it } from 'vitest';
import { ToolHost } from '../src/host';
import type { WebSocketLike } from '../src/ws';
import { AiClient } from '../src/ws';

class FakeSocket implements WebSocketLike {
  sent: string[] = [];
  onopen: ((ev: unknown) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;

  send(data: string): void {
    this.sent.push(data);
  }

  close(): void {}

  open(): void {
    this.onopen?.({});
  }

  emit(msg: unknown): void {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }

  lastJson(): any {
    return JSON.parse(this.sent[this.sent.length - 1]!);
  }
  all(type: string): any[] {
    return this.sent.map((s) => JSON.parse(s)).filter((m) => m.type === type);
  }
  drop(): void {
    this.onclose?.({});
  }
}

const flush = () => new Promise((r) => setTimeout(r, 0));

function setup() {
  const socket = new FakeSocket();
  const client = new AiClient({
    url: 'ws://x/ws',
    clientId: 'c1',
    socketFactory: () => socket,
  });
  const host = new ToolHost({ client });
  host.start();
  client.connect();
  socket.open();
  return { socket, host };
}

describe('ToolHost', () => {
  it('executes a registered tool and replies with its result', async () => {
    const { socket, host } = setup();
    host.defineTool(
      { name: 'x.y', description: 'd', inputSchema: { type: 'object' } },
      async (args) => ({ ok: true, data: { echoed: args } }),
    );
    host.syncTools();

    const register = socket.lastJson();
    expect(register.type).toBe('tool.register');
    expect(register.tools[0].name).toBe('x.y');

    socket.emit({ type: 'tool.invoke', invokeId: 'i1', name: 'x.y', args: { a: 1 } });
    await flush();

    const reply = socket.lastJson();
    expect(reply.type).toBe('tool.result');
    expect(reply.invokeId).toBe('i1');
    expect(reply.result.ok).toBe(true);
    expect(reply.result.data).toEqual({ echoed: { a: 1 } });
  });

  it('replies INVALID_TOOL for unknown handler', async () => {
    const { socket } = setup();
    socket.emit({ type: 'tool.invoke', invokeId: 'i2', name: 'missing' });
    await flush();

    const reply = socket.lastJson();
    expect(reply.result.ok).toBe(false);
    expect(reply.result.error.code).toBe('INVALID_TOOL');
  });

  it('replies TOOL_ERROR when handler throws', async () => {
    const { socket, host } = setup();
    host.defineTool({ name: 'boom', description: 'd', inputSchema: { type: 'object' } }, async () => {
      throw new Error('kaboom');
    });
    socket.emit({ type: 'tool.invoke', invokeId: 'i3', name: 'boom' });
    await flush();

    const reply = socket.lastJson();
    expect(reply.result.ok).toBe(false);
    expect(reply.result.error.code).toBe('TOOL_ERROR');
    expect(reply.result.error.message).toBe('kaboom');
  });

  it('ignores invoke without invokeId', async () => {
    const { socket } = setup();
    const before = socket.sent.length;
    socket.emit({ type: 'tool.invoke', name: 'x.y' });
    await flush();
    expect(socket.sent.length).toBe(before);
  });

  it('unregister sends tool.unregister', () => {
    const { socket, host } = setup();
    host.defineTool({ name: 'x.y', description: 'd', inputSchema: {} }, () => ({ ok: true }));
    expect(host.registeredToolNames()).toEqual(['x.y']);

    host.removeTool('x.y');
    const msg = socket.lastJson();
    expect(msg.type).toBe('tool.unregister');
    expect(msg.names).toEqual(['x.y']);
    expect(host.registeredToolNames()).toEqual([]);
  });
});

describe('ToolHost 重连自动重注册', () => {
  it('重连后自动重发 tool.register', async () => {
    const sockets: FakeSocket[] = [];
    const client = new AiClient({
      url: 'ws://x/ws',
      clientId: 'c1',
      reconnectBaseMs: 5,
      socketFactory: () => {
        const s = new FakeSocket();
        sockets.push(s);
        return s;
      },
    });
    const host = new ToolHost({ client });
    host.defineTool({ name: 'x.y', description: 'd', inputSchema: {} }, () => ({ ok: true }));
    host.start();
    client.connect();
    sockets[0]!.open();
    host.syncTools();
    // 首次 open 也可能触发一次（行为正确，只是多余）
    expect(sockets[0]!.all('tool.register').length).toBeGreaterThanOrEqual(1);

    // 断线 -> 重连
    sockets[0]!.drop();
    await new Promise((r) => setTimeout(r, 80));

    expect(sockets.length).toBeGreaterThanOrEqual(2);
    const newSocket = sockets.at(-1)!;
    newSocket.open();

    const frames = newSocket.all('tool.register');
    expect(frames.length).toBeGreaterThanOrEqual(1);
    expect(frames.at(-1).tools.map((t: any) => t.name)).toContain('x.y');
  });
});

describe('acquireTool', () => {
  it('每次调用都计一次引用，各自释放互不连坐', () => {
    const host = new ToolHost({ client: new AiClient({ url: 'ws://x/ws', clientId: 'c1', socketFactory: () => new FakeSocket() }) });
    const spec = { name: 'x', description: 'd', inputSchema: { type: 'object' } };

    const r1 = host.acquireTool(spec, () => ({ ok: true }));
    const r2 = host.acquireTool(spec, () => ({ ok: true }));
    expect(host.registeredToolNames()).toContain('x');

    r1();
    // 第二个持有者仍在，工具不能消失
    expect(host.registeredToolNames()).toContain('x');

    r2();
    expect(host.registeredToolNames()).not.toContain('x');
  });

  it('撤销函数幂等', () => {
    const host = new ToolHost({ client: new AiClient({ url: 'ws://x/ws', clientId: 'c1', socketFactory: () => new FakeSocket() }) });
    const spec = { name: 'y', description: 'd', inputSchema: { type: 'object' } };
    const r1 = host.acquireTool(spec, () => ({ ok: true }));
    const r2 = host.acquireTool(spec, () => ({ ok: true }));

    r1();
    r1(); // 幂等：不能再减一次
    // 若非幂等，这里引用计数已归零 → 工具被摘，r2 的持有者被连坐
    expect(host.registeredToolNames()).toContain('y');
    r2();
    expect(host.registeredToolNames()).not.toContain('y');
  });

  it('defineTool 是幂等的（同一持有者重渲染不重复计数）', () => {
    const host = new ToolHost({ client: new AiClient({ url: 'ws://x/ws', clientId: 'c1', socketFactory: () => new FakeSocket() }) });
    const spec = { name: 'z', description: 'd', inputSchema: { type: 'object' } };
    host.defineTool(spec, () => ({ ok: true }));
    host.defineTool(spec, () => ({ ok: true })); // 重渲染
    host.releaseTool('z');
    // 一次 release 就够（引用计数是 1）
    expect(host.registeredToolNames()).not.toContain('z');
  });
});
