/**
 * Svelte 适配层。
 *
 * 这里**不重复实现**连接逻辑 —— 全部委托给 @ai-bridge/lifecycle。
 * 本包只做 Svelte 特有的两件事：
 *   1. 把 handle 的 API 以 Svelte 习惯命名导出
 *   2. 提供 <AiTool> / <AiChat> 组件
 */
import type { AiBridgeHandle } from '@ai-bridge/lifecycle';
import { createBridge } from '@ai-bridge/lifecycle';

export type { AiBridgeHandle };

/**
 * AiBridgeOptions 是 Svelte 侧的配置。
 *
 * 与 lifecycle 的 AiBridgeConfig 相同，但 framework 会自动填 'svelte'，
 * 调用方无需关心。
 */
export type AiBridgeOptions = Omit<Parameters<typeof createBridge>[0], 'framework'>;

/**
 * connect 建立连接，返回框架无关的句柄。
 *
 * Svelte 没有 Provider 模式（context 仅限组件树、SSR 不友好），
 * 因此这里返回显式句柄，由调用方决定放 store / rune / 模块单例。
 */
export function connect(opts: AiBridgeOptions): AiBridgeHandle {
  return createBridge({ ...opts, framework: 'svelte' });
}

/** AiStore 是 connect + 状态订阅的语法糖。 */
export interface AiStore {
  handle: AiBridgeHandle;
  /** get 取当前状态。 */
  get(): ReturnType<AiBridgeHandle['state']>;
  /**
   * subscribe 订阅状态变化。
   *
   * 契约与 Svelte 的 writable 一致：订阅时立即推一次当前值，
   * 因此 Svelte 4 的 $store 语法与 Svelte 5 的 $state 都能直接消费。
   */
  subscribe(fn: (s: ReturnType<AiBridgeHandle['state']>) => void): () => void;
  setTrust(level: Parameters<AiBridgeHandle['setTrust']>[0]): void;
  send(text: string): void;
  dispose(): void;
}

/**
 * createAiStore 创建带状态订阅的实例。
 *
 * 状态跟踪本身在 lifecycle 里（框架无关），这里只是把句柄
 * 摊平成「store + send / setTrust」的便利形状。
 */
export function createAiStore(opts: AiBridgeOptions): AiStore {
  const handle = connect(opts);
  return {
    handle,
    get: () => handle.state(),
    subscribe: (fn) => handle.subscribe(fn),
    setTrust: (level) => handle.setTrust(level),
    send: (text) => handle.chat.send(text),
    dispose: () => handle.dispose(),
  };
}
