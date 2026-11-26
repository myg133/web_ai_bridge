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
  emit(m: unknown) { this.onmessage?.({ data: JSON.stringify(m) }); }
  all(type: string): any[] {
    return this.sent.map((s) => JSON.parse(s)).filter((m) => m.type === type);
  }
  lastResult(): any {
    return this.all('tool.result').at(-1);
  }
}

const flush = () => new Promise((r) => setTimeout(r, 0));

function boot(html: string) {
  document.body.innerHTML = html;
  const socket = new FakeSocket();
  const client = new AiClient({ url: 'ws://x/ws', clientId: 'c1', socketFactory: () => socket });
  const host = new ToolHost({ client });
  const ai = mountAi({ client, host, root: document.body });
  host.start();
  client.connect();
  socket.open();
  ai.sync();
  return { socket, ai };
}

describe('DOM 挂载端到端', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('模型读页面 → 填表 → 点提交，DOM 真实变化', async () => {
    const { socket } = boot(`
      <form id="f">
        <label for="sku">SKU</label>
        <input id="sku" name="sku" />
        <button type="button" id="submit">提交订单</button>
      </form>
      <div id="result"></div>
    `);

    // 业务逻辑：点提交时把 SKU 写进结果区
    document.getElementById('submit')!.addEventListener('click', () => {
      const sku = (document.getElementById('sku') as HTMLInputElement).value;
      document.getElementById('result')!.textContent = `已提交 ${sku}`;
    });

    // 1) 模型调 read_page
    socket.emit({ type: 'tool.invoke', invokeId: 'i1', name: 'read_page', args: {} });
    await flush();
    const snap = socket.lastResult();
    expect(snap.result.ok).toBe(true);
    expect(snap.result.data.elements).toHaveLength(2);

    const inputHandle = snap.result.data.elements[0].handle;
    const buttonHandle = snap.result.data.elements[1].handle;

    // 2) 模型调 fill
    socket.emit({
      type: 'tool.invoke',
      invokeId: 'i2',
      name: 'fill',
      args: { handle: inputHandle, value: 'A-102' },
    });
    await flush();
    expect(socket.lastResult().result.ok).toBe(true);
    expect((document.getElementById('sku') as HTMLInputElement).value).toBe('A-102');

    // 3) 模型调 click
    socket.emit({
      type: 'tool.invoke',
      invokeId: 'i3',
      name: 'click',
      args: { handle: buttonHandle },
    });
    await flush();
    expect(socket.lastResult().result.ok).toBe(true);
    expect(document.getElementById('result')!.textContent).toBe('已提交 A-102');
  });

  it('stale handle 返回 INVALID_HANDLE 且可重试', async () => {
    const { socket, ai } = boot(`<button id="b">x</button>`);
    const table = ai.handleTable();

    // 拿到 handle
    socket.emit({ type: 'tool.invoke', invokeId: 'i1', name: 'read_page', args: {} });
    await flush();

    // 元素被移除
    document.getElementById('b')!.remove();

    socket.emit({
      type: 'tool.invoke',
      invokeId: 'i2',
      name: 'click',
      args: { handle: table.handles()[0] },
    });
    await flush();

    const res = socket.lastResult();
    expect(res.result.ok).toBe(false);
    expect(res.result.error.code).toBe('INVALID_HANDLE');
    expect(res.result.error.retriable).toBe(true);
  });
});
