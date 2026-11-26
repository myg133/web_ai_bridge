import { beforeEach, describe, expect, it } from 'vitest';
import { createEmbed } from '../src/embed';

/**
 * AiBridge 全局 API 的实例管理语义。
 *
 * 注意：这里直接测 createEmbed + 一个最小全局包装，而不是 import
 * embed-entry（后者在模块加载时就会自动 install() 并尝试连 WS）。
 * 全局包装的真实安装行为由 dist-smoke 覆盖。
 */

const fakeFactory = () =>
  ({
    sent: [],
    onopen: null,
    onclose: null,
    onerror: null,
    onmessage: null,
    send() {},
    close() {},
  }) as never;

/** 复刻 embed-entry 的实例管理，验证修复后的语义。 */
function makeGlobal(doc: Document, win: Window) {
  let instance: ReturnType<typeof createEmbed> | null = null;
  let pending: { token?: string } | null = null;

  const g = {
    instance: null as ReturnType<typeof createEmbed> | null,
    connect(opts: { token?: string }) {
      if (instance) {
        instance.connect(opts);
        return;
      }
      pending = { ...(pending ?? {}), ...opts };
    },
    create(opts: { headless?: boolean; config?: Record<string, unknown>; socketFactory: typeof fakeFactory }) {
      instance?.destroy();
      instance = null;
      const config = {
        site: 'acme',
        wsUrl: 'wss://x/ws',
        credentialType: 'bearer' as const,
        position: 'bottom-right' as const,
        title: 'AI',
        autoMount: true,
        ...(pending ?? {}),
        ...(opts.config ?? {}),
      };
      const handle = createEmbed({
        config,
        doc,
        win,
        headless: true,
        socketFactory: opts.socketFactory,
      });
      instance = handle;
      g.instance = handle;
      pending = null;
      return handle;
    },
    destroy() {
      instance?.destroy();
      instance = null;
      g.instance = null;
    },
  };
  return g;
}

describe('实例管理语义', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('instance 反映当前实例', () => {
    const g = makeGlobal(document, window);
    expect(g.instance).toBeNull();
    const h = g.create({ socketFactory: fakeFactory });
    expect(g.instance).toBe(h);
    g.destroy();
    expect(g.instance).toBeNull();
  });

  it('重复 create 销毁旧实例', () => {
    const g = makeGlobal(document, window);
    const a = g.create({ socketFactory: fakeFactory });
    const b = g.create({ socketFactory: fakeFactory });
    expect(b).not.toBe(a);
    expect(g.instance).toBe(b);
    g.destroy();
  });

  it('connect 先于 create 时凭证被暂存并应用', () => {
    const g = makeGlobal(document, window);
    g.connect({ token: 'pre-token' });
    const h = g.create({ socketFactory: fakeFactory });
    expect((h.client as unknown as { opts: { userToken?: string } }).opts.userToken).toBe(
      'pre-token',
    );
    g.destroy();
  });

  it('connect 后于 create 时转发给实例', () => {
    const g = makeGlobal(document, window);
    const h = g.create({ socketFactory: fakeFactory });
    g.connect({ token: 'later-token' });
    expect((h.client as unknown as { opts: { userToken?: string } }).opts.userToken).toBe(
      'later-token',
    );
    g.destroy();
  });
});
