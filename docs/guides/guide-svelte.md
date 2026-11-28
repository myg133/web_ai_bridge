# Svelte 接入指南

适用：**Svelte 4 / Svelte 5 项目**，希望 AI 能操作页面、并用自定义聊天 UI。

三种接入方式按侵入度排序：

| 方式 | 要改业务代码 | 能力 |
|---|---|---|
| **1. 外链嵌入** | 不改（一行 script） | AI 能操作页面 + 自带聊天浮层 |
| **2. DOM 挂载** | 不改（`headless`） | AI 能操作页面，聊天 UI 自己做 |
| **3. 声明式工具** | 要改（`<AiTool>`） | AI 调用语义化业务动作 |

方式 1/2 与 React/Vue/原生项目完全一样，本文重点讲**方式 3**（Svelte 特有的集成）。

---

## 为什么 Svelte 要单独一个包

React 用 `<AiBridgeProvider>` + context 做隐式依赖注入。Svelte **没有 Provider 模式**
（context 在 Svelte 里是 `setContext/getContext`，仅限组件树、SSR 不友好）。

所以 `@ai-bridge/svelte` 换成**显式句柄**：

```ts
const ai = connect({ ... });   // 返回句柄，你自己决定放哪
```

好处：
- 不依赖组件树 → 可用于 SSR、可在模块顶层创建单例
- 易测试（无需渲染组件即可验证连接逻辑）
- Svelte 4 的 store 契约和 Svelte 5 的 runes 都能直接消费

---

## 一、最小接入（Svelte 5 runes）

```svelte
<script lang="ts">
  import { onDestroy } from 'svelte';
  import { connect } from '@ai-bridge/svelte';

  const ai = connect({
    wsUrl: 'wss://ai-bridge.example.com/ws',
    userId: currentUser.id,
    token: sessionToken,       // 不要塞进 userId
    site: 'acme',
  });

  onDestroy(() => ai.dispose());
</script>

<!-- 用自带的聊天组件 -->
<AiChat store={...} />
```

### 用 `createAiStore` 自动跟踪状态

`connect()` 是裸句柄。若你的 UI 要显示「连接中 / 已连接 / 错误」，
用 `createAiStore()` —— 它额外维护 `ready` / `trust` / `error`：

```svelte
<script lang="ts">
  import { onDestroy } from 'svelte';
  import { createAiStore } from '@ai-bridge/svelte';

  const store = createAiStore({
    wsUrl: 'wss://ai-bridge.example.com/ws',
    userId: currentUser.id,
    token: sessionToken,
  });

  onDestroy(() => store.dispose());
</script>

{#if store.get().ready}
  <span>AI 已就绪</span>
{:else}
  <span>连接中…</span>
{/if}
```

`subscribe()` 契约与 Svelte 的 `writable` 完全一致（订阅时立即推一次当前值），
所以也能直接喂给 `$store` 语法（Svelte 4）或 `$effect`（Svelte 5）：

```svelte
<script>
  let state = $state(store.get());
  store.subscribe((s) => { state = s; });
</script>
```

---

## 二、声明式工具：`<AiTool>`

把业务动作声明成工具，AI 就能直接调用（比 `click(handle)` 这种原子原语精确得多）。

```svelte
<script lang="ts">
  import { connect } from '@ai-bridge/svelte';
  import AiTool from '@ai-bridge/svelte/AiTool.svelte';

  const ai = connect({ wsUrl, userId, token });

  async function submitOrder(args: { sku: string; qty: number }) {
    const res = await fetch('/api/orders', {
      method: 'POST',
      body: JSON.stringify(args),
    });
    return res.json();   // 返回值会回给模型，应包含「用户能看懂的结果」
  }
</script>

<AiTool
  {ai}
  name="order.submit"
  description="提交订单。仅在用户明确要求提交时调用。"
  inputSchema={{
    type: 'object',
    properties: {
      sku: { type: 'string', description: '商品编码，如 A-106' },
      qty: { type: 'number', description: '数量' },
    },
    required: ['sku', 'qty'],
  }}
  minTrust={3}
  onInvoke={submitOrder}
/>
```

**生命周期绑定**：组件挂载 → 工具上线；组件卸载 → 工具撤销。
不需要手动 `defineTool` / `removeTool`。

### `minTrust` 怎么定

| 值 | 含义 | 例 |
|---|---|---|
| `1` 指引 | 只读，无副作用 | 查询、统计 |
| `2` 提示 | 改变本地状态，不发请求 | 填表、切 tab |
| `3` 提交 | 产生外部副作用 | 下单、删除、支付 |

服务端会取 `max(你声明的, 从 annotations 推断的)` —— **前端不能降低要求**。

### handler 里抛错会怎样

自动包装成结构化错误返回模型（不会崩掉页面）：

```json
{ "ok": false, "error": { "code": "TOOL_ERROR", "message": "库存不足", "retriable": true } }
```

模型看到 `retriable: true` 会尝试换方案而不是放弃。

---

## 三、不用组件，纯 TS（推荐用于非组件模块）

```ts
// ai-bridge.ts —— 模块单例
import { connect } from '@ai-bridge/svelte';

export const ai = connect({
  wsUrl: 'wss://ai-bridge.example.com/ws',
  userId: () => currentUser.id,   // 注意：connect 是同步的，需要先有值
  token: sessionToken,
  headless: true,                 // 纯声明式工具，不需要 DOM 能力
});

// 在任意模块注册工具
ai.host.defineTool(
  {
    name: 'cart.clear',
    description: '清空购物车',
    inputSchema: { type: 'object', properties: {} },
    minTrust: 3,
  },
  async () => {
    cart.clear();
    return { ok: true, data: { cleared: true } };
  },
);
ai.host.syncTools();
```

⚠️ `connect()` 是**同步**的，凭证必须已经拿到。若登录是异步的，
在登录完成后再 `connect()`，而不是提前创建。

---

## 四、Svelte 4（不用 runes）

`connect()` / `createAiStore()` 都不依赖 runes，Svelte 4 直接可用：

```svelte
<script>
  import { onMount, onDestroy } from 'svelte';
  import { createAiStore } from '@ai-bridge/svelte';

  let store;

  onMount(() => {
    store = createAiStore({ wsUrl, userId, token });
  });

  onDestroy(() => store?.dispose());
</script>
```

`<AiTool>` 组件内部用的是 `$props()`（runes 语法），Svelte 4 项目请用上面的
「纯 TS」方式注册工具，或复制组件改成 `export let` 写法。

---

## 五、信任度 UI

信任度**必须让用户自己选**，且选项由服务端门禁决定（前端只显示被允许的）：

```svelte
<script lang="ts">
  let trust = $state(ai.trust());

  ai.onTrust((t) => { trust = t; });

  const options = ai.client.trustOptions();  // 已被门禁裁剪
</script>

{#each options as level (level)}
  <button
    class:active={trust.level === level}
    onclick={() => ai.setTrust(level)}
  >{['', '指引', '提示', '提交'][level]}</button>
{/each}
```

`trust.ceiling` 是门禁上限 —— 界面上可显示但**禁用**超出部分，让用户知道
「这个站点不允许 AI 提交」是有意的，不是 bug。

`setTrust` 内部做了**乐观更新**（不等服务端回执就改本地状态），
服务端随后回的 `trust.changed` 会校正真实值（可能被门禁压低）。

---

## 六、SSR 注意事项

`connect()` 会立即尝试连 WebSocket。SSR 环境下没有 `WebSocket`，
需要用 `socketFactory` 注入或延迟到客户端：

```ts
import { connect } from '@ai-bridge/svelte';

let ai: AiBridgeHandle | null = null;

export function getAi() {
  if (!ai) {
    if (typeof WebSocket === 'undefined') return null;  // SSR：不连
    ai = connect({ ... });
  }
  return ai;
}
```

`AiClient` 内部已对 `location` / `document` / `localStorage` 做了可用性判断，
但 WebSocket 连接本身需要真实环境。

---

## 七、常见问题

**Q: 页面刷新后会话丢了？**
`AiClient` 默认把 `sessionId` 存 localStorage（跨标签页共享）、
`clientId` 存 sessionStorage（每标签页独立）。刷新会回到同一会话。
若你的环境禁用了 localStorage，传 `persistSession: false` 并自行管理。

**Q: 多个标签页会不会互相干扰？**
不会。工具调用按 `pageId` **精确投递**（每个标签页一个 pageId），
只有聊天事件和信任度是会话级广播。

**Q: 用 SvelteKit？**
在 `+layout.svelte` 里 `connect()` 一次即可（放在 `onMount` 内以避开 SSR）。
不要在 `+page.ts` / `+layout.ts`（服务端 load 函数）里 `connect()`。

**Q: 打包体积？**
`@ai-bridge/svelte` 只是薄封装（约 300 行），实际逻辑在 `@ai-bridge/core` + `@ai-bridge/dom`。
若只要外链嵌入（方式 1），连这个包都不用装 —— 引 `embed.js` 即可。
