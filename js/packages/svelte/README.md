# @ai-bridge/svelte

Svelte 4 / Svelte 5 接入 AI-Bridge。

React 版用 Provider + context 做依赖注入；Svelte 没有等价物，因此这里用**显式句柄**：

```ts
const ai = connect({ wsUrl, userId, token });
```

## 两种用法

```ts
// 1. 裸句柄（只需连接 + DOM 能力）
import { connect } from '@ai-bridge/svelte';
const ai = connect({ wsUrl, userId, token });

// 2. 带状态订阅（UI 要显示 ready / trust / error）
import { createAiStore } from '@ai-bridge/svelte';
const store = createAiStore({ wsUrl, userId, token });
store.subscribe((s) => console.log(s.ready, s.trust));
```

声明式工具（挂载即上线，卸载即撤销）：

```svelte
<AiTool {ai} name="order.submit" description="提交订单"
        inputSchema={{...}} minTrust={3} onInvoke={submitOrder} />
```

完整文档见 `docs/guides/guide-svelte.md`。
