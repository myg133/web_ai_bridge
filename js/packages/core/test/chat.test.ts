import { describe, expect, it, vi } from 'vitest';
import { ChatClient } from '../src/chat';
import type { WebSocketLike } from '../src/ws';
import { AiClient } from '../src/ws';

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
    return this.sent.map((s) => JSON.parse(s)).filter((m) => m.type === type);
  }
}

function setup() {
  const socket = new FakeSocket();
  const client = new AiClient({ url: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket });
  const chat = new ChatClient({ client });
  client.connect();
  socket.open();
  return { socket, client, chat };
}

describe('ChatClient', () => {
  it('send posts chat.message', () => {
    const { socket, chat } = setup();
    chat.send('帮我下单');
    const msg = socket.all('chat.message').at(-1);
    expect(msg.text).toBe('帮我下单');
  });

  it('emit delta to listeners', () => {
    const { socket, chat } = setup();
    const onDelta = vi.fn();
    chat.on('delta', onDelta);
    chat.send('x');

    socket.emit({ type: 'chat.delta', turnId: 't1', text: '你' });
    socket.emit({ type: 'chat.delta', turnId: 't1', text: '好' });

    expect(onDelta).toHaveBeenCalledTimes(2);
    expect(onDelta.mock.calls[0]![0]).toEqual({ turnId: 't1', text: '你' });
  });

  it('accumulates text and emits done', () => {
    const { socket, chat } = setup();
    const onDone = vi.fn();
    chat.on('done', onDone);
    chat.send('x');

    socket.emit({ type: 'chat.delta', turnId: 't1', text: '你' });
    socket.emit({ type: 'chat.delta', turnId: 't1', text: '好' });
    socket.emit({ type: 'chat.done', turnId: 't1', stopReason: 'end_turn' });

    expect(onDone).toHaveBeenCalledTimes(1);
    expect(onDone.mock.calls[0]![0]).toMatchObject({ turnId: 't1', text: '你好', stopReason: 'end_turn' });
  });

  it('emit error event', () => {
    const { socket, chat } = setup();
    const onError = vi.fn();
    chat.on('error', onError);
    socket.emit({ type: 'chat.error', turnId: 't1', message: 'boom' });
    expect(onError).toHaveBeenCalledTimes(1);
    expect(onError.mock.calls[0]![0]).toMatchObject({ message: 'boom' });
  });

  it('begins a new turn id on each send', () => {
    const { socket, chat } = setup();
    chat.send('a');
    chat.send('b');
    const msgs = socket.all('chat.message');
    expect(msgs).toHaveLength(2);
  });

  it('unsubscribe stops delivery', () => {
    const { socket, chat } = setup();
    const onDelta = vi.fn();
    const off = chat.on('delta', onDelta);
    off();
    socket.emit({ type: 'chat.delta', turnId: 't1', text: 'x' });
    expect(onDelta).not.toHaveBeenCalled();
  });
});

describe('cancel 在首个 delta 之前可用', () => {
  it('turn.started 后立即 cancel 能发出 chat.cancel', () => {
    const socket = new FakeSocket();
    const client = new AiClient({ url: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket });
    const chat = new ChatClient({ client });
    client.connect();
    socket.open();

    chat.send('查订单');
    // 服务端先回 turn.started，尚未有任何 delta
    socket.emit({ type: 'turn.started', turnId: 'turn-xyz' });

    chat.cancel();

    const cancels = socket.all('chat.cancel');
    expect(cancels).toHaveLength(1);
    expect(cancels[0].turnId).toBe('turn-xyz');
  });
});
