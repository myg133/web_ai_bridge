# 形态 B 接入指南：DOM 挂载（老项目）

适用：**已有系统、不想改业务代码**，希望 AI 能操作现有界面。

代价是工具粒度较粗（`click(handle)` 这类原子原语），换来零业务改动。

> 用 Svelte？见 [guide-svelte.md](./guide-svelte.md)（有专用包 `@ai-bridge/svelte`）。

---

## 一、最小接入

```html
<script src="https://ai-bridge.example.com/embed.js"
        data-site="acme"
        data-token="<user-token>"
        data-user-id="<user-id>"></script>
```

> 形态 B 与形态 C（外链嵌入）在实现上是同一个 `embed.js`。
> 区别只在于：形态 B 你只想「让 AI 能操作页面」，可能用自己的聊天 UI；
> 形态 C 你连聊天 UI 也一起用。

若只要 DOM 能力、不要浮层：

```html
<script src="https://ai-bridge.example.com/embed.js"
        data-auto-mount="false"></script>
<script>
  window.AiBridge.connect({ token, userId });
  // headless：不注入浮层，只挂 DOM 工具
  window.AiBridge.create({ headless: true });
</script>
```

### 用 SDK 包（精细控制）

```ts
import { AiClient, ToolHost } from '@ai-bridge/core';
import { mountAi } from '@ai-bridge/dom';

const client = new AiClient({
  url: 'wss://ai-bridge.example.com/ws',
  clientId: 'page-1',
  userId: currentUser.id,
  userToken: sessionToken,
});

const host = new ToolHost({ client });
host.start();

const ai = mountAi({ client, host, root: document.body });
client.connect();
ai.sync();
```

---

## 二、AI 看到的是什么

`read_page()` 返回结构化快照：

```json
{
  "route": "/orders/1024",
  "rev": 7,
  "elements": [
    { "handle": "h1", "tag": "input", "role": "textbox", "label": "SKU", "value": "A-102", "enabled": true, "visible": true },
    { "handle": "h2", "tag": "button", "role": "button", "text": "提交订单", "enabled": true, "visible": true },
    { "handle": "h3", "tag": "select", "role": "combobox", "label": "配送方式", "options": ["标准", "加急"], "value": "标准" }
  ]
}
```

六个原语：

| 原语 | 作用 |
|---|---|
| `read_page()` | 拿最新快照 |
| `click(handle)` | 点击 |
| `fill(handle, value)` | 填输入框 / 文本域 |
| `select(handle, value)` | 下拉选择（支持按值或可见文本） |
| `read(handle)` | 读元素状态 |
| `scroll(handle)` | 滚动到元素 |

**handle 会失效**：DOM 变化后旧 handle 返回 `INVALID_HANDLE`（`retriable: true`），
模型会重新 `read_page()`。

---

## 三、什么元素会被扫描

命中以下选择器且**可见**的元素：

```
button, a[href], input（除 hidden/password）, select, textarea,
[role=button|link|checkbox|radio|tab|menuitem], [contenteditable=true]
```

可见性沿**祖先链**判断：`display:none` / `visibility:hidden` / `opacity:0` /
`hidden` 属性 / `aria-hidden=true` 的容器内的元素全部跳过。

---

## 四、屏蔽不该让 AI 碰的地方

### 整块屏蔽

```html
<div data-ai-block>
  <button>删除账户</button>   <!-- 不会进入快照 -->
</div>
```

`data-ai-block` 对整棵子树生效。

### 密码框自动排除

`<input type="password">` 不会被扫描，无需额外处理。

### 用能力标签限定页面

```ts
mountAi({ client, host, capabilities: ['orders'] })
```

服务端可按能力裁剪工具表（M1 已支持，见 `Binding.Capabilities`）。

---

## 五、把关键元素升级为语义工具

原子原语够用但不够精确。给关键元素命名，模型就能看到「提交订单」而不是「点击 h2」：

```ts
ai.declare({
  selector: '#btn-submit-order',
  name: 'order.submit',
  description: '向当前客户提交订单。仅在用户明确要求下单时调用。',
  params: { type: 'object', properties: {}, required: [] },
});
```

这比原语**可靠得多**（语义明确、参数可控），推荐对核心操作都做。

---

## 六、SPA 与动态内容

默认开启 `MutationObserver`（150ms 防抖），DOM 变化后自动重扫并上报快照。

```ts
const ai = mountAi({
  client, host, root: document.body,
  observe: true,            // 默认 true
  observeDebounceMs: 150,   // 默认 150
  reportSnapshot: true,     // 默认 true
});
```

关闭自动观察（页面极度动态时避免抖动）：

```ts
mountAi({ client, host, observe: false });
// 在合适的时机手动刷新
ai.sync();
```

**SPA 路由切换**：重新 `mountAi()` 会自动递增 `epoch`，服务端据此接受
「rev 从 0 重数」的新快照，不会因为旧 rev 更大而丢弃。

---

## 七、常见问题

| 现象 | 原因 / 解决 |
|---|---|
| AI 看不到页面元素 | 元素在 iframe 里（跨域无法访问）；或被 `data-ai-block` / 不可见样式屏蔽 |
| 点击无效果 | 元素绑的是框架事件（React 等），需要真实 `click()` —— 本 SDK 已用真实事件派发；若仍无效，用 `ai.declare()` 改为业务动作 |
| `fill` 后表单没更新 | 受控组件在 `input` 事件后需要时间重渲染。本 SDK 会派发 `input` + `change`，若仍失败请用 `declare` |
| handle 频繁失效 | 页面有高频 DOM 变化（如动画、轮播）。把 `root` 收窄到稳定容器 |
| AI 点到了不该点的东西 | 用 `data-ai-block` 屏蔽，或改为只 `declare` 允许的操作 |

---

## 八、与形态 C 的关系

| | 形态 B（本文） | 形态 C |
|---|---|---|
| 目标 | 让 AI 能操作已有界面 | 贴一行就获得完整 AI 助手 |
| 聊天 UI | 你自己提供 | 框架托管浮层 |
| 接入成本 | 一行 script + 可选 declare | 一行 script |

两者共用 `embed.js` / `mountAi`，可叠加使用。
