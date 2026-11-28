import type { TrustLevel, TrustState } from '@ai-bridge/core';
import type { AiBridgeHandle, AiBridgeOptions } from './context';
import { connect } from './context';

/**
 * AiStore 是可订阅的响应式状态容器。
 *
 * 为什么不是 Svelte store（writable）：
 * 本包不强依赖 svelte 运行时 —— 只用最朴素的「订阅 + 快照」接口，
 * Svelte 4 的 store 契约（subscribe 返回 unsubscribe）与 Svelte 5 的
 * runes（$state / $effect）都能直接消费它，非 Svelte 环境也能用。
 */
export interface AiStoreState {
  ready: boolean;
  trust: TrustState;
  error: string | null;
}

export interface AiStore {
  /** ai 底层句柄；未连接完成时也可用（工具会自动排队）。 */
  handle: AiBridgeHandle;
  /** get 取当前状态快照。 */
  get(): AiStoreState;
  /** subscribe 订阅状态变化（Svelte store 契约）。返回取消订阅函数。 */
  subscribe(fn: (s: AiStoreState) => void): () => void;
  /** setTrust 用户主动授权。 */
  setTrust(level: TrustLevel): void;
  /** send 发一条用户消息。 */
  send(text: string): void;
  /** dispose 断开并清理。 */
  dispose(): void;
}

/**
 * createAiStore 创建一个带状态跟踪的 bridge 实例。
 *
 * 与 connect() 的区别：connect 是裸句柄（无状态订阅），
 * createAiStore 额外维护 ready / trust / error 三个 UI 关心的状态，
 * 适合直接喂给 Svelte 的 $state 或 writable。
 */
export function createAiStore(opts: AiBridgeOptions): AiStore {
  const handle = connect(opts);

  let state: AiStoreState = {
    ready: false,
    trust: handle.trust(),
    error: null,
  };
  const listeners = new Set<(s: AiStoreState) => void>();

  const emit = (patch: Partial<AiStoreState>) => {
    state = { ...state, ...patch };
    listeners.forEach((fn) => fn(state));
  };

  // 信任度变化（含服务端收敛后的校正值）
  handle.onTrust((t) => emit({ trust: t }));

  // 连接就绪 / 断开
  handle.client.onMessage((msg) => {
    if (msg.type === 'page.ready') emit({ ready: true, error: null });
  });
  handle.client.onMessage((msg) => {
    if (msg.type === 'chat.error') emit({ error: msg.message });
  });

  return {
    handle,
    get() {
      return state;
    },
    subscribe(fn) {
      listeners.add(fn);
      fn(state); // Svelte store 契约：订阅时立即推一次当前值
      return () => listeners.delete(fn);
    },
    setTrust(level) {
      handle.setTrust(level);
    },
    send(text) {
      handle.chat.send(text);
    },
    dispose() {
      listeners.clear();
      handle.dispose();
    },
  };
}
