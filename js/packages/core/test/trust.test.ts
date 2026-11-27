import { describe, expect, it, vi } from 'vitest';
import type { WebSocketLike } from '../src/ws';
import { AiClient, parseTrust, trustName } from '../src/ws';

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

function setup(trustLevel?: 1 | 2 | 3) {
  const socket = new FakeSocket();
  const client = new AiClient({
    url: 'ws://x/ws',
    clientId: 'c1',
    socketFactory: () => socket,
    ...(trustLevel ? { trustLevel } : {}),
  });
  client.connect();
  socket.open();
  return { socket, client };
}

describe('parseTrust / trustName', () => {
  it('parses names and numbers', () => {
    expect(parseTrust('guide')).toBe(1);
    expect(parseTrust('ASSIST')).toBe(2);
    expect(parseTrust('act')).toBe(3);
    expect(parseTrust(2)).toBe(2);
  });

  it('rejects invalid values', () => {
    expect(parseTrust('god')).toBeNull();
    expect(parseTrust(0)).toBeNull();
    expect(parseTrust(9)).toBeNull();
    expect(parseTrust(null)).toBeNull();
    expect(parseTrust(undefined)).toBeNull();
  });

  it('names round-trip', () => {
    expect(trustName(1)).toBe('guide');
    expect(trustName(2)).toBe('assist');
    expect(trustName(3)).toBe('act');
  });
});

describe('AiClient 信任度', () => {
  it('declares trustLevel in page.hello', () => {
    const { socket } = setup(2);
    const hello = socket.all('page.hello').at(-1);
    expect(hello.trustLevel).toBe('assist');
  });

  it('omits trustLevel when not specified', () => {
    const { socket } = setup();
    const hello = socket.all('page.hello').at(-1);
    expect(hello.trustLevel).toBeUndefined();
  });

  it('records trust from page.ready', () => {
    const { socket, client } = setup(3);
    socket.emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'assist', maxTrustLevel: 'assist' });

    expect(client.trustState()).toEqual({ level: 2, ceiling: 2 });
  });

  it('notifies on trust change', () => {
    const { socket, client } = setup();
    const fn = vi.fn();
    client.onTrustChanged(fn);

    socket.emit({ type: 'page.ready', trustLevel: 'guide', maxTrustLevel: 'act' });
    expect(fn).toHaveBeenCalledTimes(1);
    expect(fn.mock.calls[0]![0]).toEqual({ level: 1, ceiling: 3 });

    socket.emit({ type: 'trust.changed', trustLevel: 'act', maxTrustLevel: 'act' });
    expect(fn).toHaveBeenCalledTimes(2);
    expect(client.trustState()).toEqual({ level: 3, ceiling: 3 });
  });

  it('does not notify when nothing changed', () => {
    const { socket, client } = setup();
    socket.emit({ type: 'page.ready', trustLevel: 'act', maxTrustLevel: 'act' });

    const fn = vi.fn();
    client.onTrustChanged(fn);
    socket.emit({ type: 'page.ready', trustLevel: 'act', maxTrustLevel: 'act' });
    expect(fn).not.toHaveBeenCalled();
  });

  it('trustOptions only returns levels within the ceiling', () => {
    const { socket, client } = setup();
    socket.emit({ type: 'page.ready', trustLevel: 'guide', maxTrustLevel: 'assist' });

    // 门禁为 assist：act 不该出现
    expect(client.trustOptions()).toEqual([1, 2]);
  });

  it('trustOptions defaults to all levels before ready', () => {
    const { client } = setup();
    expect(client.trustOptions()).toEqual([1, 2, 3]);
  });

  it('setTrust sends trust.set', () => {
    const { socket, client } = setup();
    client.setTrust(2);

    const msg = socket.all('trust.set').at(-1);
    expect(msg.trustLevel).toBe(2);
  });

  it('unsubscribe stops notifications', () => {
    const { socket, client } = setup();
    const fn = vi.fn();
    const off = client.onTrustChanged(fn);
    off();

    socket.emit({ type: 'page.ready', trustLevel: 'act', maxTrustLevel: 'act' });
    expect(fn).not.toHaveBeenCalled();
  });
});
