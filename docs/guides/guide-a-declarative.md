# 形态 A 接入指南：声明式工具（新项目）

适用：**你自己开发这个前端**，希望 AI 以「业务动作」的粒度操作用户数据。

与形态 B（DOM 挂载）的区别：工具语义是 `order.submit` 而不是「点击 id=17 的按钮」。
可靠、可测、不依赖 DOM 结构，但需要你写代码。

---

## 一、最小接入

### 1. 起服务

```bash
cd go && go build ./cmd/ai-bridge && AI_BRIDGE_ADDR=:8080 ./ai-bridge
```

### 2. 前端包一层 Provider

```tsx
import { AiBridgeProvider } from '@ai-bridge/react';

export function App() {
  return (
    <AiBridgeProvider
      wsUrl="wss://ai-bridge.example.com/ws"
      site="acme"
      userId={currentUser.id}        // 会话隔离用
      token={sessionToken}           // 凭证，会透传给工具执行
    >
      <OrderPage />
    </AiBridgeProvider>
  );
}
```

**`userId` 与 `token` 必须分开。** 不要把 token 当 userId —— 它会被回显进
`page.ready` 与 Agent 的 `Turn.UserID`，等于把凭证写进日志。

### 3. 声明工具

```tsx
import { AiTool } from '@ai-bridge/react';

function OrderPage() {
  const [sku, setSku] = useState('');

  return (
    <AiTool
      name="order.submit"
      description="提交订单。仅当 SKU 与数量都已填写、且用户明确要求下单时调用。"
      params={{
        type: 'object',
        properties: {
          sku: { type: 'string', description: '商品 SKU' },
          qty: { type: 'number', description: '数量，默认 1' },
        },
        required: ['sku'],
      }}
      annotations={{ destructiveHint: true }}
      onInvoke={async ({ sku, qty }) => {
        try {
          const order = await api.createOrder({ sku, qty: qty ?? 1 });
          return { ok: true, data: { orderId: order.id } };
        } catch (e) {
          return { ok: false, error: { code: 'ORDER_FAILED', message: String(e), retriable: true } };
        }
      }}
    />
  );
}
```

### 4. 加聊天面板

```tsx
import { AiChatPanel } from '@ai-bridge/react';

<AiChatPanel title="下单助手" greeting="我可以帮你下单、查订单。" />
```

**到此完成。** Agent 现在能看到 `order.submit` 这个工具并调用它。

---

## 二、`description` 怎么写

这是**唯一影响模型是否用对工具的字段**。三条规则：

| 规则 | 反例 | 正例 |
|---|---|---|
| 写清**何时**调用 | `"提交订单"` | `"提交订单。仅当 SKU 与数量都已填写、且用户明确要求下单时调用。"` |
| 写清**副作用** | `"删除"` | `"永久删除该订单，不可恢复。仅在用户明确要求删除时调用。"` |
| 用用户的语言 | `"invoke createOrder"` | `"为用户下单"` |

### annotations 的作用

```tsx
annotations={{ readOnlyHint: true }}      // 只读，模型可放心自动调用
annotations={{ destructiveHint: true }}   // 破坏性，前端可弹二次确认
annotations={{ idempotentHint: true }}    // 幂等，重复调用无副作用
```

---

## 三、`params` 与返回值的约定

### params 用标准 JSON Schema

```tsx
params={{
  type: 'object',
  properties: {
    status: { type: 'string', enum: ['paid', 'pending'], description: '订单状态' },
    limit: { type: 'number', minimum: 1, maximum: 100, default: 20 },
  },
  required: ['status'],
}}
```

`enum` / `default` / `description` 都会帮助模型生成正确的参数。

### 返回值始终是 `ToolResult`

```ts
// 成功
{ ok: true, data: { orderId: 'ord-42' } }

// 业务失败（会让模型看到错误并可能重试）
{ ok: false, error: { code: 'INVALID_SKU', message: 'SKU 不存在', retriable: false } }
```

**不要抛异常** —— 未捕获的异常会被框架转成 `TOOL_ERROR`，
但丢失了你精心设计的 `code` 与 `retriable`。

---

## 四、纯函数工具（无 UI）

工具不必绑在组件上：

```tsx
import { useToolRegistrar } from '@ai-bridge/react';
import { useEffect } from 'react';

function OrderTools() {
  const registrar = useToolRegistrar();

  useEffect(() => {
    if (!registrar) return;
    registrar.register(
      {
        name: 'order.query',
        description: '按订单号查询订单详情。',
        inputSchema: { type: 'object', properties: { id: { type: 'string' } }, required: ['id'] },
        annotations: { readOnlyHint: true },
      },
      async ({ id }) => ({ ok: true, data: await api.getOrder(String(id)) }),
    );
    return () => registrar.unregister('order.query');
  }, [registrar]);

  return null;
}
```

适合：查询类工具、与当前页面无关的工具。

---

## 五、自定义聊天 UI

不用 `<AiChatPanel>`，自己拿句柄：

```tsx
import { useAiBridge } from '@ai-bridge/react';

function MyChat() {
  const bridge = useAiBridge();
  const [messages, setMessages] = useState<string[]>([]);

  useEffect(() => {
    if (!bridge) return;
    const offDelta = bridge.chat.on('delta', (d) => {
      setMessages((prev) => {
        const last = prev[prev.length - 1];
        return [...prev.slice(0, -1), (last ?? '') + d.text];
      });
    });
    return offDelta;
  }, [bridge]);

  if (!bridge) return <div>连接中…</div>;
  return <button onClick={() => bridge.chat.send('你好')}>发消息</button>;
}
```

`useAiBridge()` 返回 `{ client, chat, host }`：
- `chat.send(text)` / `chat.cancel()` / `chat.on(event, fn)`
- `host.defineTool(spec, handler)` —— 命令式注册（`<AiTool>` 的底层）
- `client` —— 原始 WS 客户端，用于高级用途

---

## 六、常见问题

| 现象 | 原因 / 解决 |
|---|---|
| 模型看不到工具 | Provider 未挂载，或 `wsUrl` 连不上。看 console 与 Network → WS |
| 工具被反复注册 | `onInvoke` 未稳定（每次渲染新函数）。组件内部已用 ref，但 `name`/`description` 变化会重注册，属预期 |
| AI 能做的超过预期 | 检查 `description` 是否写清了边界；敏感操作用 `data-ai-block`（形态 B）或干脆不注册该工具 |
| 工具调用 401 | `token` 未传或已失效。确认 Provider 的 `token` 与业务 API 用的是同一个 |
| 多人串号 | `userId` 没传 → 全部落到 `anonymous` 共享会话。**务必传** |

---

## 七、安全检查清单

- [ ] `userId` 与 `token` 分开传，token 不进 userId
- [ ] `description` 写清了调用条件与副作用
- [ ] 破坏性操作标了 `annotations.destructiveHint`
- [ ] 返回 `ToolResult` 而非抛异常
- [ ] 敏感数据工具（如查他人订单）在后端校验了用户权限 —— **框架不做 RBAC**
- [ ] `wsUrl` 用 `wss://`（生产）
