import { beforeEach, describe, expect, it, vi } from 'vitest';
import { createHostBridge } from '../src/host-bridge';

/**
 * host-bridge 的安全核心是 origin 白名单。这些测试重点验证：
 *   - 白名单外的消息一律丢弃（不回包）
 *   - '*' 被拒绝（构造时抛错）
 *   - 形状不合法的消息被忽略
 *   - 正确消息能拿到快照 / 执行原语
 */

/** 造一个假的 iframe WindowProxy 与它的 postMessage spy。 */
function fakeIframe(origin: string) {
  const postMessage = vi.fn();
  const proxy = { postMessage } as unknown as Window;
  return { proxy, postMessage, origin };
}

function dispatchFrom(data: unknown, origin: string, source: Window) {
  const ev = new MessageEvent('message', { data, origin });
  // jsdom 不允许改写 source，手动定义
  Object.defineProperty(ev, 'source', { value: source, configurable: true });
  window.dispatchEvent(ev);
}

describe('createHostBridge', () => {
  beforeEach(() => {
    document.body.innerHTML = '<label for="sku">SKU</label><input id="sku" value="A-1" /><button id="go">提交</button>';
  });

  it('rejects construction without allowedOrigins', () => {
    expect(() => createHostBridge({ allowedOrigins: [] })).toThrow(/allowedOrigins is required/);
  });

  it("rejects wildcard '*'", () => {
    expect(() => createHostBridge({ allowedOrigins: ['*'] })).toThrow(/wildcards are not supported/);
  });

  it('ignores messages from origins outside the allowlist', () => {
    const { proxy, postMessage } = fakeIframe('https://evil.com');
    const bridge = createHostBridge({ allowedOrigins: ['https://trusted.example.com'], target: proxy });

    dispatchFrom(
      { channel: 'aib', kind: 'request', id: 'r1', method: 'snapshot' },
      'https://evil.com',
      proxy,
    );

    expect(postMessage).not.toHaveBeenCalled();
    bridge.destroy();
  });

  it('ignores messages from the right origin but a different window', () => {
    const trusted = fakeIframe('https://trusted.example.com');
    const other = { postMessage: vi.fn() } as unknown as Window;
    const bridge = createHostBridge({
      allowedOrigins: ['https://trusted.example.com'],
      target: trusted.proxy,
    });

    dispatchFrom(
      { channel: 'aib', kind: 'request', id: 'r1', method: 'snapshot' },
      'https://trusted.example.com',
      other, // 不是 target
    );

    expect(trusted.postMessage).not.toHaveBeenCalled();
    bridge.destroy();
  });

  it('ignores malformed messages even from a trusted origin', () => {
    const { proxy, postMessage } = fakeIframe('https://trusted.example.com');
    const bridge = createHostBridge({ allowedOrigins: ['https://trusted.example.com'], target: proxy });

    // 缺 channel
    dispatchFrom({ kind: 'request', id: 'r1', method: 'snapshot' }, 'https://trusted.example.com', proxy);
    // 缺 id
    dispatchFrom({ channel: 'aib', kind: 'request', method: 'snapshot' }, 'https://trusted.example.com', proxy);
    // 普通字符串
    dispatchFrom('hello', 'https://trusted.example.com', proxy);

    expect(postMessage).not.toHaveBeenCalled();
    bridge.destroy();
  });

  it('answers snapshot requests from a trusted origin', () => {
    const { proxy, postMessage } = fakeIframe('https://trusted.example.com');
    const bridge = createHostBridge({ allowedOrigins: ['https://trusted.example.com'], target: proxy });

    dispatchFrom(
      { channel: 'aib', kind: 'request', id: 'r1', method: 'snapshot' },
      'https://trusted.example.com',
      proxy,
    );

    expect(postMessage).toHaveBeenCalledTimes(1);
    const [msg, targetOrigin] = postMessage.mock.calls[0]!;
    expect(targetOrigin).toBe('https://trusted.example.com');
    expect(msg).toMatchObject({ channel: 'aib', kind: 'response', id: 'r1' });
    expect(msg.result.ok).toBe(true);
    expect(msg.result.data.elements.length).toBeGreaterThanOrEqual(2);
    bridge.destroy();
  });

  it('never replies with wildcard target origin', () => {
    const { proxy, postMessage } = fakeIframe('https://trusted.example.com');
    const bridge = createHostBridge({ allowedOrigins: ['https://trusted.example.com'], target: proxy });

    dispatchFrom({ channel: 'aib', kind: 'request', id: 'r1', method: 'snapshot' }, 'https://trusted.example.com', proxy);
    bridge.pushSnapshot();

    for (const call of postMessage.mock.calls) {
      expect(call[1]).not.toBe('*');
    }
    bridge.destroy();
  });

  it('performs click on the host DOM', async () => {
    const clicked = vi.fn();
    document.getElementById('go')!.addEventListener('click', clicked);
    const { proxy, postMessage } = fakeIframe('https://trusted.example.com');
    const bridge = createHostBridge({ allowedOrigins: ['https://trusted.example.com'], target: proxy });

    // 先拿快照找 handle
    dispatchFrom({ channel: 'aib', kind: 'request', id: 'r0', method: 'snapshot' }, 'https://trusted.example.com', proxy);
    const snap = postMessage.mock.calls[0]![0].result.data;
    const goHandle = snap.elements.find((e: any) => e.tag === 'button').handle;

    dispatchFrom(
      { channel: 'aib', kind: 'request', id: 'r1', method: 'click', params: { handle: goHandle } },
      'https://trusted.example.com',
      proxy,
    );
    await new Promise((r) => setTimeout(r, 10));

    expect(clicked).toHaveBeenCalledTimes(1);
    bridge.destroy();
  });

  it('returns INVALID_HANDLE when the handle went stale', async () => {
    const clicked = vi.fn();
    document.getElementById('go')!.addEventListener('click', clicked);
    const { proxy, postMessage } = fakeIframe('https://trusted.example.com');
    const bridge = createHostBridge({ allowedOrigins: ['https://trusted.example.com'], target: proxy });

    // 1) 拿快照，记住按钮 handle
    dispatchFrom({ channel: 'aib', kind: 'request', id: 'r0', method: 'snapshot' }, 'https://trusted.example.com', proxy);
    const snap = postMessage.mock.calls[0]![0].result.data;
    const goHandle = snap.elements.find((e: any) => e.tag === 'button').handle;

    // 2) 元素从 DOM 移除（handle 失效）
    document.getElementById('go')!.remove();

    // 3) 再点 -> INVALID_HANDLE
    dispatchFrom(
      { channel: 'aib', kind: 'request', id: 'r1', method: 'click', params: { handle: goHandle } },
      'https://trusted.example.com',
      proxy,
    );
    await new Promise((r) => setTimeout(r, 10));

    const msg = postMessage.mock.calls.at(-1)![0];
    expect(msg.result.ok).toBe(false);
    expect(msg.result.error.code).toBe('INVALID_HANDLE');
    expect(msg.result.error.retriable).toBe(true);
    expect(clicked).not.toHaveBeenCalled();
    bridge.destroy();
  });

  it('rejects unknown methods', () => {
    const { proxy, postMessage } = fakeIframe('https://trusted.example.com');
    const bridge = createHostBridge({ allowedOrigins: ['https://trusted.example.com'], target: proxy });

    dispatchFrom(
      { channel: 'aib', kind: 'request', id: 'r1', method: 'eval' },
      'https://trusted.example.com',
      proxy,
    );

    const msg = postMessage.mock.calls[0]![0];
    expect(msg.result.ok).toBe(false);
    expect(msg.result.error.code).toBe('INVALID_TOOL');
    bridge.destroy();
  });

  it('pushSnapshot targets each allowed origin explicitly', () => {
    const { proxy, postMessage } = fakeIframe('https://a.example.com');
    const bridge = createHostBridge({
      allowedOrigins: ['https://a.example.com', 'https://b.example.com'],
      target: proxy,
    });

    bridge.pushSnapshot();

    const origins = postMessage.mock.calls.map((c) => c[1]).sort();
    expect(origins).toEqual(['https://a.example.com', 'https://b.example.com']);
    bridge.destroy();
  });

  it('stop listening after destroy', () => {
    const { proxy, postMessage } = fakeIframe('https://trusted.example.com');
    const bridge = createHostBridge({ allowedOrigins: ['https://trusted.example.com'], target: proxy });
    bridge.destroy();

    dispatchFrom({ channel: 'aib', kind: 'request', id: 'r1', method: 'snapshot' }, 'https://trusted.example.com', proxy);
    expect(postMessage).not.toHaveBeenCalled();
  });

  it('tolerates a trailing slash in allowedOrigins', () => {
    const { proxy, postMessage } = fakeIframe('https://trusted.example.com');
    const bridge = createHostBridge({ allowedOrigins: ['https://trusted.example.com/'], target: proxy });

    dispatchFrom({ channel: 'aib', kind: 'request', id: 'r1', method: 'snapshot' }, 'https://trusted.example.com', proxy);
    expect(postMessage).toHaveBeenCalledTimes(1);
    bridge.destroy();
  });
});

describe('createHostBridge origin 严格校验', () => {
  it('rejects wildcard-ish entries instead of silently ignoring', () => {
    for (const bad of [' * ', 'https://*.a.com', '*', 'https://a.com/*']) {
      expect(() => createHostBridge({ allowedOrigins: [bad] })).toThrow(/wildcards|invalid origin/);
    }
  });

  it('rejects entries that are not bare origins', () => {
    for (const bad of ['a.com', 'https://a.com/path', 'ftp://a.com']) {
      expect(() => createHostBridge({ allowedOrigins: [bad] })).toThrow(/invalid origin/);
    }
  });

  it('accepts valid origins, tolerating a trailing slash and whitespace', () => {
    const { proxy } = fakeIframe('https://a.example.com');
    const bridge = createHostBridge({
      allowedOrigins: [' https://a.example.com/ ', 'https://b.example.com:8443'],
      target: proxy,
    });
    bridge.destroy();
  });
});
