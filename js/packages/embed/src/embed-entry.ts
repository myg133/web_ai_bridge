/**
 * embed.js 的入口。
 *
 * 宿主页面用法：
 *   <script src="https://ai-bridge.example.com/embed.js" data-site="acme"></script>
 *
 * 加载后自动：
 *   1. 读取 <script data-*> 与 window.AiBridgeConfig
 *   2. 连 WS、挂载 DOM 能力、注入浮层
 *   3. 暴露 window.AiBridge 供运行时控制
 *
 * 若宿主不想自动注入（例如用自己的 UI），用 data-auto-mount="false"，
 * 然后自行调用 window.AiBridge.create({ headless: true })。
 */

import { resolveConfig } from './config';
import type { EmbedConfig, WindowConfig } from './config';
import type { WebSocketLike } from '@ai-bridge/core';
import { createEmbed } from './embed';
import type { EmbedHandle } from './embed';

export interface AiBridgeGlobal {
  version: string;
  /** 运行时注入凭证并重连。 */
  connect(opts: {
    token?: string;
    userId?: string;
    credentialType?: 'bearer' | 'cookie' | 'header';
  }): void;
  open(): void;
  close(): void;
  toggle(): void;
  send(text: string): void;
  /** 销毁并移除 UI。 */
  destroy(): void;
  /** 手动创建实例（headless 或自定义 UI 时使用）。 */
  create(opts: {
    headless?: boolean;
    config?: Partial<WindowConfig>;
    /** 覆盖 WS 构造（测试用）。 */
    socketFactory?: (url: string) => WebSocketLike;
  }): EmbedHandle;
  /** 当前实例；自动挂载失败时为 null。 */
  instance: EmbedHandle | null;
}

const VERSION = '0.1.0+md';

export function install(doc: Document = document, win: Window = window): AiBridgeGlobal {
  const w = win as Window & { AiBridge?: AiBridgeGlobal };

  // 幂等：重复加载 embed.js 不创建第二个实例
  if (w.AiBridge) return w.AiBridge;

  let instance: EmbedHandle | null = null;

  // 在 create() 之前调用 connect() 时，凭证先暂存在这里，
  // 待实例创建后立即应用。否则「拿到 token 再创建」这种最安全的
  // 接入顺序会静默丢凭证（用户降级为 anonymous 并与其他用户共享会话）。
  let pendingCredentials: {
    token?: string;
    userId?: string;
    credentialType?: EmbedConfig['credentialType'];
  } | null = null;

  const global: AiBridgeGlobal = {
    version: VERSION,
    connect(opts) {
      if (instance) {
        instance.connect(opts);
        return;
      }
      pendingCredentials = { ...(pendingCredentials ?? {}), ...opts };
    },
    open: () => instance?.open(),
    close: () => instance?.close(),
    toggle: () => instance?.toggle(),
    send: (text) => instance?.send(text),
    destroy() {
      instance?.destroy();
      instance = null;
      global.instance = null;
    },
    create(opts) {
      // 重复 create 必须先销毁旧实例，否则旧实例的 WS 连接、
      // MutationObserver 与 message 监听器全部泄漏。
      instance?.destroy();
      instance = null;

      const base = resolveConfig(doc, win as never);
      const merged = { ...base, ...(opts.config ?? {}) };
      if (pendingCredentials) {
        if (pendingCredentials.token !== undefined) merged.token = pendingCredentials.token;
        if (pendingCredentials.userId !== undefined) merged.userId = pendingCredentials.userId;
        if (pendingCredentials.credentialType) merged.credentialType = pendingCredentials.credentialType;
      }
      const handle = createEmbed({
        config: merged,
        doc,
        win,
        headless: opts.headless ?? merged.autoMount === false,
        ...(opts.socketFactory ? { socketFactory: opts.socketFactory } : {}),
      });
      instance = handle;
      global.instance = handle;
      pendingCredentials = null;
      return handle;
    },
    instance: null,
  };

  w.AiBridge = global;

  const config = resolveConfig(doc, win as never);
  if (config.autoMount) {
    // DOM 可能尚未就绪（script 放在 <head>）
    const start = () => {
      global.create({});
    };
    if (doc.readyState === 'loading') {
      doc.addEventListener('DOMContentLoaded', start, { once: true });
    } else {
      start();
    }
  }

  return global;
}

// 自动执行：这是 <script src> 引用的副作用入口
if (typeof window !== 'undefined' && typeof document !== 'undefined') {
  install();
}

export { createEmbed, resolveConfig };
export type { EmbedHandle } from './embed';
export type { EmbedConfig } from './config';
