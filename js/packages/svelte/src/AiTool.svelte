<script lang="ts">
  import { onDestroy } from 'svelte';
  import type { PageToolSpec, TrustLevel } from '@ai-bridge/core';
  import type { AiBridgeHandle } from './context';

  interface Props {
    /** bridge 句柄（来自 connect / createAiStore(...).handle）。 */
    ai: AiBridgeHandle;
    /** 工具名，全局唯一。 */
    name: string;
    /** 给模型看的说明 —— 写清「什么时候该调用」。 */
    description: string;
    /** JSON Schema。 */
    inputSchema: Record<string, unknown>;
    /** 最低信任度；服务端会取 max(此处, 推断值)。 */
    minTrust?: TrustLevel;
    annotations?: PageToolSpec['annotations'];
    /** handler 收到模型传来的参数，返回结果。 */
    onInvoke: (args: Record<string, unknown>) => unknown | Promise<unknown>;
  }

  let { ai, name, description, inputSchema, minTrust, annotations, onInvoke }: Props = $props();

  // 声明式注册：组件挂载即成为工具，卸载即撤销。
  ai.host.defineTool(
    {
      name,
      description,
      inputSchema,
      ...(minTrust !== undefined ? { minTrust } : {}),
      ...(annotations ? { annotations } : {}),
    },
    async (args) => {
      try {
        const data = await onInvoke(args);
        return { ok: true, data };
      } catch (err) {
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
  ai.host.syncTools();

  onDestroy(() => {
    // 用 releaseTool 而非 removeTool：同名工具可能有多个持有者。
    ai.host.releaseTool(name);
    ai.host.syncTools();
  });
</script>

<!-- 该组件不渲染任何东西：它只是把服务端能力挂到组件生命周期上。 -->
<slot />
