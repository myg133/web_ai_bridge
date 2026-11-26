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
