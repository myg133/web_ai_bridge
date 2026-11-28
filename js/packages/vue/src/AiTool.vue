<script setup lang="ts">
import { onUnmounted, watch } from 'vue';
import type { AiBridgeHandle } from '@ai-bridge/lifecycle';
import type { Annotations, ToolResult } from '@ai-bridge/core';

/**
 * <AiTool> 把一个业务动作声明为 AI 可调用的工具。
 *
 * 生命周期绑定：组件挂载 → 工具上线；组件卸载 → 工具撤销。
 * 撤销走 lifecycle 的引用计数，同名工具被多个实例声明时先卸载的不会连坐。
 */
interface Props {
  /** bridge 实例（来自 useAiBridge） */
  ai: AiBridgeHandle;
  /** 全局唯一工具名，建议 `domain.action` */
  name: string;
  /** 给模型看的说明：写清「什么时候该调用」与副作用 */
  description: string;
  /** 参数 JSON Schema */
  inputSchema: Record<string, unknown>;
  /** 最低信任度。服务端取 max(此处, 按 annotations 推断)，前端不能降低要求。 */
  minTrust?: 1 | 2 | 3;
  /** 副作用提示，供模型判断是否可自动调用 */
  annotations?: Annotations;
  /** 工具被调用时执行的真实业务逻辑 */
  onInvoke: (args: Record<string, unknown>) => ToolResult | Promise<ToolResult>;
}

const props = withDefaults(defineProps<Props>(), {
  minTrust: undefined,
  annotations: undefined,
});

let release: (() => void) | null = null;

function register() {
  // 先撤销上一次注册（props 变化时重注册）
  release?.();
  release = props.ai.defineTool(
    {
      name: props.name,
      description: props.description,
      inputSchema: props.inputSchema,
      ...(props.minTrust !== undefined ? { minTrust: props.minTrust } : {}),
      ...(props.annotations ? { annotations: props.annotations } : {}),
    },
    async (args) => {
      try {
        return await props.onInvoke(args);
      } catch (err) {
        // 抛错不能崩页面：包装成结构化错误，模型看到 retriable 会换方案
        return {
          ok: false,
          error: {
            code: 'TOOL_ERROR',
            message: err instanceof Error ? err.message : String(err),
            retriable: true,
          },
        };
      }
    },
  );
}

register();

// 工具名 / schema 变化时重新注册。
// description 与 handler 不需要 watch —— handler 每次调用都读最新的 props。
watch(() => [props.name, props.inputSchema, props.minTrust], register, { deep: true });

onUnmounted(() => {
  release?.();
  release = null;
});
</script>

<!-- 只做声明，不渲染任何 DOM -->
<template>
  <slot />
</template>
