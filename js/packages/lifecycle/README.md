# @ai-bridge/lifecycle

框架无关的桥接层。**所有 UI 框架适配包（react / svelte / vue / …）都基于它。**

## 为什么需要它

之前 react / svelte / embed 各自实现了一遍「连接 + 工具注册 + dispose 顺序 + 状态跟踪」，
且三份实现都踩过同一个坑：**dispose 时先断连再注销工具 → unregister 帧发不出去 →
服务端保留幽灵工具**。

现在这些逻辑只有一份。

## API

```ts
import { createBridge } from '@ai-bridge/lifecycle';

const bridge = createBridge({
  wsUrl: 'wss://ai-bridge.example.com/ws',
  userId: currentUser.id,
  token: sessionToken,
  framework: 'vue',        // 自动并入 capabilities
  headless: false,         // true = 不挂 DOM 原语，只要声明式工具
});

bridge.subscribe((s) => render(s.ready, s.trust, s.error));
bridge.setTrust(3);
bridge.defineTool({ name: 'order.submit', /* ... */ }, submitOrder);
bridge.dispose();
```

## 三条不变式（测试已锁定）

1. **`dispose()` 先注销工具再断开** —— 否则 unregister 帧发不出去，服务端留幽灵工具。
2. **`defineTool()` 返回幂等撤销函数** —— 内部走引用计数（`acquireTool`），
   同名工具被多个组件声明时，先卸载的一方不会连坐。
3. **`subscribe()` 立即推一次当前状态** —— 让 Svelte writable / React useState /
   Vue ref 都能用同一套初始化写法。

## 加新框架适配

只需把 handle 接到框架生命周期上，约 50 行：

```ts
// vue/composables.ts
export function useAiBridge(opts) {
  const bridge = createBridge({ ...opts, framework: 'vue' });
  onUnmounted(() => bridge.dispose());   // dispose 已幂等
  return bridge;
}
```

不要在适配包里重新实现连接、工具注册或 dispose 顺序。
