# @ai-bridge/vue

Vue 3 接入 AI-Bridge。基于 `@ai-bridge/lifecycle`（框架无关层），本包只做 Vue 生命周期绑定。

## 两种用法

```ts
// 1. Composable（组件内，自动 dispose）
import { useAiBridge } from '@ai-bridge/vue';

const ai = useAiBridge({ wsUrl, userId, token });
ai.setTrust(3);
ai.chat.send('提交订单');
// 组件卸载时自动清理，无需手动 dispose
```

```ts
// 2. 组件外（Pinia store / 模块单例），自行管理生命周期
import { createBridge } from '@ai-bridge/lifecycle';

export const ai = createBridge({ wsUrl, userId, token, framework: 'vue' });
// 记得在应用卸载时 ai.dispose()
```

## 声明式工具

```vue
<script setup lang="ts">
import { useAiBridge, AiTool } from '@ai-bridge/vue';

const ai = useAiBridge({ wsUrl, userId, token });

async function submitOrder(args: { sku: string; qty: number }) {
  const r = await fetch('/api/orders', { method: 'POST', body: JSON.stringify(args) });
  return { ok: true, data: await r.json() };
}
</script>

<template>
  <AiTool
    :ai="ai.bridge"
    name="order.submit"
    description="提交订单。仅在用户明确要求提交时调用。"
    :input-schema="{ type: 'object', properties: { sku: { type: 'string' } } }"
    :min-trust="3"
    :on-invoke="submitOrder"
  />
</template>
```

挂载即上线，卸载即撤销。同名工具多实例时先卸载的不会连坐（引用计数在 lifecycle 里）。

## 信任度 UI

```vue
<script setup lang="ts">
const ai = useAiBridge({ wsUrl, userId, token });
</script>

<template>
  <button
    v-for="level in ai.trustOptions()"
    :key="level"
    :class="{ active: ai.state.value.trust.level === level }"
    @click="ai.setTrust(level)"
  >
    {{ ['', '指引', '提示', '提交'][level] }}
  </button>
</template>
```

`trustOptions()` 已被服务端门禁裁剪 —— 只返回被允许的档位。
