import { getCurrentInstance, onUnmounted, readonly, ref, shallowRef } from 'vue';
import type { Ref } from 'vue';
import type { AiBridgeHandle, AiBridgeState } from '@ai-bridge/lifecycle';
import { createBridge } from '@ai-bridge/lifecycle';
import type { AiBridgeConfig } from '@ai-bridge/lifecycle';

/** AiBridgeOptions 是 Vue 侧配置：framework 自动填入，调用方无需关心。 */
export type AiBridgeOptions = Omit<AiBridgeConfig, 'framework'>;

/**
 * useAiBridge 创建并自动销毁 bridge 实例。
 *
 * 这是 Vue 的唯一入口（对应 React 的 <AiBridgeProvider>）。
 * 组件卸载时自动 dispose —— 无需手动清理。
 *
 * 用法：
 *
 *   const ai = useAiBridge({ wsUrl, userId, token })
 *   ai.setTrust(3)
 *   ai.chat.send('提交订单')
 *
 * 在组件外（如 Pinia store、路由守卫、模块单例）用 createBridge 直接创建，
 * 自行管理生命周期。
 */
export interface UseAiBridgeReturn {
  /** bridge 底层句柄。 */
  bridge: AiBridgeHandle;
  /** 响应式状态：ready / trust / error。 */
  state: Readonly<Ref<AiBridgeState>>;
  /** chat 句柄（直接暴露，减少一层 .bridge.chat）。 */
  chat: AiBridgeHandle['chat'];
  /** trustOptions 门禁内可选档位。 */
  trustOptions: () => ReturnType<AiBridgeHandle['trustOptions']>;
  /** setTrust 用户主动授权。 */
  setTrust: (level: Parameters<AiBridgeHandle['setTrust']>[0]) => void;
  /** defineTool 注册工具，返回幂等撤销函数。 */
  defineTool: AiBridgeHandle['defineTool'];
  /** dispose 立即释放（通常不需要手动调用）。 */
  dispose: () => void;
}

export function useAiBridge(opts: AiBridgeOptions): UseAiBridgeReturn {
  const bridge = createBridge({ ...opts, framework: 'vue' });

  // shallowRef：状态是整体替换的对象，不需要深响应
  const state = shallowRef<AiBridgeState>(bridge.state());
  const unsubscribe = bridge.subscribe((s) => {
    state.value = s;
  });

  const dispose = () => {
    unsubscribe();
    bridge.dispose();
  };

  // 只在组件内部注册卸载钩子。
  // 在组件外调用 useAiBridge 时 getCurrentInstance() 为 null ——
  // 此时不注册钩子，由调用方自己 dispose（否则会丢句柄）。
  if (getCurrentInstance()) {
    onUnmounted(dispose);
  }

  return {
    bridge,
    state: readonly(state) as Readonly<Ref<AiBridgeState>>,
    chat: bridge.chat,
    trustOptions: () => bridge.trustOptions(),
    setTrust: (level) => bridge.setTrust(level),
    defineTool: bridge.defineTool,
    dispose,
  };
}

/**
 * useAiTrust 是只关心信任度的便捷 composable。
 *
 * 用于自建信任度 UI 的场景（不想引入整个 useAiBridge 的 state）。
 */
export function useAiTrust(bridge: AiBridgeHandle): {
  trust: Readonly<Ref<ReturnType<AiBridgeHandle['state']>['trust']>>;
  options: Ref<ReturnType<AiBridgeHandle['trustOptions']>>;
  set: (level: Parameters<AiBridgeHandle['setTrust']>[0]) => void;
} {
  const trust = ref(bridge.state().trust);
  const options = ref(bridge.trustOptions());

  const off = bridge.onTrust((t) => {
    trust.value = t;
    // 信任度变化可能改变门禁（服务端下发新 ceiling）
    options.value = bridge.trustOptions();
  });

  if (getCurrentInstance()) {
    onUnmounted(off);
  }

  return {
    trust: readonly(trust) as Readonly<Ref<ReturnType<AiBridgeHandle['state']>['trust']>>,
    options,
    set: (level) => bridge.setTrust(level),
  };
}
