import { beforeEach, describe, expect, it } from 'vitest';
import type { WebSocketLike } from '@ai-bridge/core';
import { AiClient, ToolHost } from '@ai-bridge/core';
import { mountAi } from '../src/mount';

class FakeSocket implements WebSocketLike {
  sent: string[] = [];
  onopen: ((ev: unknown) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  send(d: string) { this.sent.push(d); }
  close() {}
  open() { this.onopen?.({}); }
  lastJson(): any { return JSON.parse(this.sent[this.sent.length - 1]!); }
  all(type: string): any[] {
    return this.sent.map((s) => JSON.parse(s)).filter((m) => m.type === type);
  }
  drop(): void { this.onclose?.({}); }
}

function setup(html: string) {
  document.body.innerHTML = html;
  const socket = new FakeSocket();
  const client = new AiClient({ url: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket });
  const host = new ToolHost({ client });
  return { socket, client, host };
}

describe('mountAi', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('registers all primitives including highlight', async () => {
    const { socket, client, host } = setup(`<button>提交</button>`);
    const ai = mountAi({ client, host, root: document.body });
    client.connect();
    socket.open();
    ai.sync();


    const reg = socket.all('tool.register').at(-1);
    const names = reg.tools.map((t: any) => t.name).sort();
    expect(names).toEqual([
      'clear_highlights', 'click', 'fill', 'highlight', 'read', 'read_page', 'scroll',
      'select', 'write_output',
    ]);
  });

  it('read_page returns a snapshot with handles', async () => {
    const { socket, client, host } = setup(`
      <label for="sku">SKU</label><input id="sku" value="A-1" />
      <button>提交订单</button>
    `);
    const ai = mountAi({ client, host, root: document.body });
    client.connect();
    socket.open();
    ai.sync();


    const snap = ai.currentSnapshot();
    expect(snap.elements).toHaveLength(2);
    expect(snap.elements[0]).toMatchObject({ handle: 'h1', label: 'SKU', value: 'A-1' });
  });

  it('declare promotes an element to a semantic tool', async () => {
    const { socket, client, host } = setup(`<button id="submit">提交订单</button>`);
    const ai = mountAi({ client, host, root: document.body });

    ai.declare({
      selector: '#submit',
      name: 'order.submit',
      description: '向当前客户提交订单',
      params: { type: 'object', properties: {}, required: [] },
    });
    client.connect();
    socket.open();
    ai.sync();


    const reg = socket.all('tool.register').at(-1);
    const names = reg.tools.map((t: any) => t.name);
    expect(names).toContain('order.submit');
  });
});

describe('mountAi 快照上报与观察', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('sync 上报 snapshot.update 给服务端', () => {
    const { socket, client, host } = setup(`<button>提交</button>`);
    const ai = mountAi({ client, host, root: document.body });
    client.connect();
    socket.open();
    ai.sync();


    const ups = socket.all('snapshot.update');
    expect(ups.length).toBeGreaterThanOrEqual(1);
    const snap = ups.at(-1).snapshot;
    expect(snap.elements).toHaveLength(1);
    expect(snap.elements[0]).toMatchObject({ handle: 'h1', tag: 'button', text: '提交' });
    expect(snap.rev).toBeGreaterThanOrEqual(1);
  });

  it('reportSnapshot:false 时不上报', () => {
    const { socket, client, host } = setup(`<button>b</button>`);
    const ai = mountAi({ client, host, root: document.body, reportSnapshot: false });
    client.connect();
    socket.open();
    ai.sync();

    expect(socket.all('snapshot.update')).toHaveLength(0);
  });

  it('DOM 变化后自动重新扫描并上报新快照', async () => {
    const { socket, client, host } = setup(`<button>a</button>`);
    const ai = mountAi({
      client,
      host,
      root: document.body,
      observeDebounceMs: 10,
    });
    client.connect();
    socket.open();
    ai.sync();


    const before = socket.all('snapshot.update').length;

    const btn = document.createElement('button');
    btn.textContent = 'b';
    document.body.appendChild(btn);

    // 等防抖
    await new Promise((r) => setTimeout(r, 60));

    const after = socket.all('snapshot.update');
    expect(after.length).toBeGreaterThan(before);
    expect(after.at(-1).snapshot.elements.length).toBe(2);
    ai.dispose();
  });

  it('observe:false 时不自动重扫', async () => {
    const { socket, client, host } = setup(`<button>a</button>`);
    const ai = mountAi({ client, host, root: document.body, observe: false });
    client.connect();
    socket.open();
    ai.sync();

    const before = socket.all('snapshot.update').length;

    const btn = document.createElement('button');
    btn.textContent = 'b';
    document.body.appendChild(btn);
    await new Promise((r) => setTimeout(r, 60));

    expect(socket.all('snapshot.update').length).toBe(before);
    ai.dispose();
  });

  it('dispose 停止观察', async () => {
    const { socket, client, host } = setup(`<button>a</button>`);
    const ai = mountAi({ client, host, root: document.body, observeDebounceMs: 10 });
    client.connect();
    socket.open();
    ai.sync();

    ai.dispose();

    const before = socket.all('snapshot.update').length;
    const btn = document.createElement('button');
    btn.textContent = 'b';
    document.body.appendChild(btn);
    await new Promise((r) => setTimeout(r, 60));

    expect(socket.all('snapshot.update').length).toBe(before);
  });
});

describe('重连后重新注册', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('重连时重新注册工具与快照', async () => {
    const sockets: FakeSocket[] = [];
    let client!: AiClient;
    const factory = () => {
      const s = new FakeSocket();
      sockets.push(s);
      return s;
    };
    client = new AiClient({ url: 'ws://x/ws', clientId: 'c1', socketFactory: factory });
    const host = new ToolHost({ client });
    const ai = mountAi({ client, host, root: document.body });
    host.start();
    client.connect();
    sockets[0]!.open();
    ai.sync();




    // 断线 -> 退避重连建立新 socket
    sockets[0]!.drop();
    await new Promise((r) => setTimeout(r, 1100));

    expect(sockets.length).toBeGreaterThanOrEqual(2);
    const newSocket = sockets.at(-1)!;
    newSocket.open();

    const frames = newSocket.all('tool.register');
    expect(frames.length).toBeGreaterThanOrEqual(1);
    const names = frames.at(-1).tools.map((t: any) => t.name);
    expect(names).toContain('read_page');
    expect(newSocket.all('snapshot.update').length).toBeGreaterThanOrEqual(1);
    ai.dispose();
  });
});

describe('declare 立即生效', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('declare 后无需手动 sync 即注册并上行', () => {
    const { socket, client, host } = setup(`<button id="submit">提交订单</button>`);
    const ai = mountAi({ client, host, root: document.body });
    client.connect();
    socket.open();
    ai.sync();

    const before = socket.all('tool.register').at(-1).tools.map((t: any) => t.name);
    expect(before).not.toContain('order.submit');

    ai.declare({
      selector: '#submit',
      name: 'order.submit',
      description: '提交订单',
      params: { type: 'object', properties: {}, required: [] },
    });

    const after = socket.all('tool.register').at(-1).tools.map((t: any) => t.name);
    expect(after).toContain('order.submit');
  });
});
