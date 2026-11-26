import { describe, expect, it, vi } from 'vitest';
import type { WebSocketLike } from '../src/ws';
import { AiClient } from '../src/ws';

class FakeSocket implements WebSocketLike {
  sent: string[] = [];
  onopen: ((ev: unknown) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  closed = false;

  send(data: string): void {
    this.sent.push(data);
  }

  close(): void {
    this.closed = true;
  }

  open(): void {
    this.onopen?.({});
  }

  emit(msg: unknown): void {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }

  drop(): void {
    this.onclose?.({});
  }

  lastJson(): any {
    return JSON.parse(this.sent[this.sent.length - 1]!);
  }
}

describe('AiClient', () => {
  it('sends page.hello on open', () => {
    const socket = new FakeSocket();
    const client = new AiClient({
      url: 'ws://x/ws',
      clientId: 'c1',
      userToken: 'u1',
      socketFactory: () => socket,
    });
    client.connect();
    socket.open();

    const hello = socket.lastJson();
    expect(hello.type).toBe('page.hello');
    expect(hello.clientId).toBe('c1');
    expect(hello.userToken).toBe('u1');
  });

  it('dispatches page.ready to onReady and remembers sessionId', () => {
    const socket = new FakeSocket();
    const onReady = vi.fn();
    const client = new AiClient(
      { url: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket },
      { onReady },
    );
    client.connect();
    socket.open();
    socket.emit({ type: 'page.ready', pageId: 'p1', sessionId: 's1' });

    expect(onReady).toHaveBeenCalledTimes(1);
    expect(onReady.mock.calls[0]![0]).toMatchObject({ pageId: 'p1', sessionId: 's1' });
  });

  it('dispatches tool.invoke to onInvoke', () => {
    const socket = new FakeSocket();
    const onInvoke = vi.fn();
    const client = new AiClient(
      { url: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket },
      { onInvoke },
    );
    client.connect();
    socket.open();
    socket.emit({ type: 'tool.invoke', invokeId: 'i1', name: 'x.y' });

    expect(onInvoke).toHaveBeenCalledTimes(1);
  });

  it('ignores malformed frames', () => {
    const socket = new FakeSocket();
    const onMessage = vi.fn();
    const client = new AiClient(
      { url: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket },
      { onMessage },
    );
    client.connect();
    socket.open();
    socket.onmessage?.({ data: 'not-json' });

    expect(onMessage).not.toHaveBeenCalled();
  });

  it('reconnects with backoff after unexpected close', async () => {
    vi.useFakeTimers();
    const sockets: FakeSocket[] = [];
    const client = new AiClient({
      url: 'ws://x/ws',
      clientId: 'c1',
      socketFactory: () => {
        const s = new FakeSocket();
        sockets.push(s);
        return s;
      },
    });
    client.connect();
    sockets[0]!.open();
    sockets[0]!.drop();

    await vi.advanceTimersByTimeAsync(1000);
    expect(sockets.length).toBe(2);

    vi.useRealTimers();
  });

  it('does not reconnect after explicit close', async () => {
    vi.useFakeTimers();
    const sockets: FakeSocket[] = [];
    const client = new AiClient({
      url: 'ws://x/ws',
      clientId: 'c1',
      socketFactory: () => {
        const s = new FakeSocket();
        sockets.push(s);
        return s;
      },
    });
    client.connect();
    sockets[0]!.open();
    client.close();
    sockets[0]!.drop();

    await vi.advanceTimersByTimeAsync(5000);
    expect(sockets.length).toBe(1);

    vi.useRealTimers();
  });
});
