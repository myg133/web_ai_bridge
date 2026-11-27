// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from 'vitest';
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
  all(t: string): any[] { return this.sent.map(s => JSON.parse(s)).filter(m => m.type === t); }
}

function make(clientId: string) {
  const socket = new FakeSocket();
  const client = new AiClient({
    url: 'ws://x/ws', clientId, socketFactory: () => socket,
  });
  client.connect();
  socket.open();
  return { socket, client };
}

describe('会话持久化', () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
  });

  it('sessionId 写入 localStorage，刷新后可恢复', () => {
    const a = make('c1');
    a.socket.emit({ type: 'page.ready', sessionId: 'sess-abc', trustLevel: 'assist' });

    // 模拟刷新：新 client（localStorage 里已有 sessionId）
    const b = make('c2');
    const hello = b.socket.all('page.hello').at(-1);
    expect(hello.sessionId).toBe('sess-abc');
  });

  it('clientId 写入 sessionStorage（每标签页独立）', () => {
    make('tab-A-client');
    expect(sessionStorage.getItem('aibridge.clientId')).toBe('tab-A-client');

    // 新标签页：sessionStorage 干净，用自己的 clientId
    sessionStorage.clear();
    const b = make('tab-B-client');
    expect(sessionStorage.getItem('aibridge.clientId')).toBe('tab-B-client');
    expect(b.socket.all('page.hello').at(-1).clientId).toBe('tab-B-client');
  });

  it('同一标签页重连复用 clientId（服务端可识别为重连）', () => {
    const a = make('stable-client');
    a.socket.emit({ type: 'page.ready', sessionId: 's1' });
    // 模拟刷新：sessionStorage 保留
    const b = make('generated-new'); // 传入值会被存储值覆盖
    expect(b.socket.all('page.hello').at(-1).clientId).toBe('stable-client');
  });

  it('显式传入的 sessionId 优先于存储值（恢复历史对话）', () => {
    const a = make('c1');
    a.socket.emit({ type: 'page.ready', sessionId: 'saved-sess' });

    const socket = new FakeSocket();
    const client = new AiClient({
      url: 'ws://x/ws', clientId: 'c2', sessionId: 'explicit-sess',
      socketFactory: () => socket,
    });
    client.connect();
    socket.open();
    expect(socket.all('page.hello').at(-1).sessionId).toBe('explicit-sess');
  });

  it('clearSession 后新建会话', () => {
    const a = make('c1');
    a.socket.emit({ type: 'page.ready', sessionId: 'old-sess' });
    expect(localStorage.getItem('aibridge.sessionId')).toBe('old-sess');

    const socket = new FakeSocket();
    const client = new AiClient({
      url: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket,
    });
    client.clearSession();
    client.connect();
    socket.open();

    expect(socket.all('page.hello').at(-1).sessionId).toBeUndefined();
    expect(localStorage.getItem('aibridge.sessionId')).toBeNull();
  });

  it('persistSession:false 时不写任何存储', () => {
    const socket = new FakeSocket();
    const client = new AiClient({
      url: 'ws://x/ws', clientId: 'c1', persistSession: false,
      socketFactory: () => socket,
    });
    client.connect();
    socket.open();
    socket.emit({ type: 'page.ready', sessionId: 's1' });

    expect(localStorage.getItem('aibridge.sessionId')).toBeNull();
    expect(sessionStorage.getItem('aibridge.clientId')).toBeNull();
  });

  it('不同 storageKey 互不干扰', () => {
    const s1 = new FakeSocket();
    const c1 = new AiClient({ url: 'ws://x/ws', clientId: 'a', storageKey: 'site1', socketFactory: () => s1 });
    c1.connect(); s1.open();
    s1.emit({ type: 'page.ready', sessionId: 'sess-1' });

    const s2 = new FakeSocket();
    const c2 = new AiClient({ url: 'ws://x/ws', clientId: 'b', storageKey: 'site2', socketFactory: () => s2 });
    c2.connect(); s2.open();

    expect(localStorage.getItem('site1.sessionId')).toBe('sess-1');
    expect(localStorage.getItem('site2.sessionId')).toBeNull();
  });
});
