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

  it('registers the six primitives plus read_page', async () => {
    const { socket, client, host } = setup(`<button>提交</button>`);
    const ai = mountAi({ client, host, root: document.body });
    client.connect();
    socket.open();
    ai.sync();

    const reg = socket.all('tool.register').at(-1);
    const names = reg.tools.map((t: any) => t.name).sort();
    expect(names).toEqual(['click', 'fill', 'read', 'read_page', 'scroll', 'select']);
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
