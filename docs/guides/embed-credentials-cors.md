# 嵌入形态：凭证与跨域配置指南

适配 AI-Bridge 的**形态 C（外链嵌入）**。本文解决两类问题：

1. 浏览器里的用户凭证怎么安全地传给框架；
2. 跨域场景（iframe / 独立域名）下 CORS 与 Cookie 策略怎么配。

---

## 一、三种凭证类型

`embed.js` 通过 `data-credential-type` 声明，`page.hello` 时随首帧上报；
框架随后在每次 `tool.invoke` 中原样带回，由浏览器 SDK 落到业务请求上。

| 类型 | 载体 | 适用场景 | 关键限制 |
|---|---|---|---|
| `bearer` | `Authorization: Bearer <token>` | 前后端分离、SPA、JWT | token 必须由宿主注入，框架不签发 |
| `cookie` | `Cookie: <k>=<v>` | 传统同源系统 | **跨域时浏览器默认不带**，需 `SameSite` + `credentials: include` |
| `header` | 自定义头（如 `X-Tenant-Id`） | 多租户标识、网关路由 | 自定义头会触发 CORS 预检 |

### 推荐顺序

1. **优先 `bearer`** —— 行为最可预测，不受浏览器 Cookie 策略影响。
2. 已有会话 Cookie 且**同源部署**时用 `cookie`（零改造）。
3. 跨域 + 需要多租户信息时用 `header`。

---

## 二、注入凭证的三种方式

按优先级从高到低：

### 1. `<script>` 属性（最简单）

```html
<script src="https://ai-bridge.example.com/embed.js"
        data-site="acme"
        data-token="eyJhbGciOi..."
        data-credential-type="bearer"></script>
```

> **注意**：token 出现在 HTML 里意味着它会被浏览器缓存、可能进入日志。
> 仅适用于短期 token，或由服务端模板渲染的动态页面。

### 2. 全局配置对象

```html
<script>
  window.AiBridgeConfig = {
    site: 'acme',
    token: '<user-token>',
    credentialType: 'bearer',
  };
</script>
<script src="https://ai-bridge.example.com/embed.js"></script>
```

适合由后端模板一次性注入用户上下文。

### 3. 运行时注入（**最安全，推荐**）

```html
<script src="https://ai-bridge.example.com/embed.js"
        data-site="acme" data-auto-mount="false"></script>
<!-- 必须 type="module"：顶层 await 在 classic script 里是语法错误 -->
<script type="module">
  // 从你现有的登录态里拿 token，不写进 HTML
  const { token, userId } = await fetch('/api/ai-token').then((r) => r.json());
  // connect() 在 create() 之前调用也安全：凭证会被暂存并在创建时应用
  window.AiBridge.connect({ token, userId, credentialType: 'bearer' });
  window.AiBridge.create({});
</script>
```

凭证不落在 HTML 里，可随登录态刷新。

> **`userId` 与 `token` 必须分开传。** `token` 是凭证，只用于调用业务 API；
> `userId` 是会话隔离的身份标识。把 token 当 userId 会把原始凭证
> 泄漏进 `page.ready`、Agent 的 `Turn.UserID` 与宿主日志。

### 4. 同源 Cookie 回退

不提供 token 时，框架按同源 Cookie 处理 —— 但**仅在 embed.js 与宿主页面同源**时有效。
跨域时浏览器不会发送宿主的 Cookie，必须显式传 token。

---

## 三、跨域配置（iframe 形态）

### 3.1 拓扑

```
宿主页 (https://acme.com)
  ├── <iframe src="https://ai-bridge.example.com/widget">
  │        ↑ 聊天 UI，跑在框架 origin 下
  └── <script src="https://ai-bridge.example.com/host-bridge.js">
           ↑ 提供宿主 DOM 能力，通过 postMessage 供给 iframe
```

iframe 是跨域隔离的，聊天 UI **无法直接访问宿主 DOM**，因此必须有 host-bridge。
这是浏览器安全模型的必然结果，不是实现选择。

### 3.2 host-bridge 的 origin 白名单（**必须**）

```html
<script src="https://ai-bridge.example.com/host-bridge.js"></script>
<script>
  AiBridgeHost.connect({
    allowedOrigins: ['https://ai-bridge.example.com'],  // 必填
  });
</script>
```

- **不支持 `*`**：构造时会直接抛错。
- 只接受白名单内 origin 的消息；同时校验 `event.source === iframe.contentWindow`，
  防止同域的其他窗口伪造消息。
- 回包时 `postMessage(msg, origin)` 显式指定目标 origin，从不使用 `'*'`。

### 3.3 iframe 侧

```html
<iframe
  src="https://ai-bridge.example.com/widget?site=acme"
  allow="clipboard-write"
  style="width:400px;height:600px;border:0"></iframe>
```

### 3.4 CSP 放行

宿主页若启用了 Content-Security-Policy，需放行：

```
Content-Security-Policy:
  script-src  'self' https://ai-bridge.example.com;
  connect-src 'self' wss://ai-bridge.example.com;
  frame-src   https://ai-bridge.example.com;
```

框架侧（`/embed.js`、`/host-bridge.js`）已设置
`Access-Control-Allow-Origin: *`，因为它本就要被任意宿主站点加载。

---

## 四、Cookie 类型的跨域陷阱

这一节是**最容易踩的坑**，务必核对。

### 4.1 反例：这两个组合一定不工作

```
❌ Access-Control-Allow-Origin: *
   + fetch(url, { credentials: 'include' })

❌ Set-Cookie: session=...; SameSite=Strict     // 跨站请求根本不带上
```

浏览器规范明确禁止 `credentials: include` 与通配符 origin 同时出现；
`SameSite=Strict` 的 Cookie 在任何跨站请求里都不会被发送。

### 4.2 正确配置

**服务端**（业务 API 侧）：

```
Access-Control-Allow-Origin: https://acme.com        # 具体 origin，不能用 *
Access-Control-Allow-Credentials: true
Access-Control-Allow-Headers: Authorization, Content-Type
Access-Control-Allow-Methods: GET, POST, PUT, DELETE
Vary: Origin                                          # 必须，避免缓存串味
```

**Cookie 属性**：

```
Set-Cookie: session=<v>; Path=/; Secure; HttpOnly; SameSite=None
```

- 跨站必须 `SameSite=None`，且**同时**要求 `Secure`（HTTPS）。
- 同站（同一 registrable domain 的子域）可用 `SameSite=Lax`。

### 4.3 同源 vs 跨域对照

| 部署 | Cookie 可行性 | 建议 |
|---|---|---|
| embed.js 与业务 API 同源 | 直接可用，无需额外配置 | 用 `cookie`，零改造 |
| 不同子域（acme.com ↔ api.acme.com） | 需 `SameSite=Lax` + `Domain=.acme.com` | 可用，注意 `Vary: Origin` |
| 完全不同的域名 | 需 `SameSite=None; Secure` + 精确 `Allow-Origin` | 优先改用 `bearer` |
| iframe 内（三方上下文） | 现代浏览器正在淘汰三方 Cookie | **必须**改用 `bearer` |

> 三方 Cookie 正在被 Chrome / Safari 逐步淘汰。如果要用 iframe 形态，
> 请默认采用 `bearer`，不要把方案建立在 Cookie 上。

---

## 五、安全检查清单

上线前逐条确认：

- [ ] 凭证**不**写进 HTML（用运行时注入，或确保是短期 token）
- [ ] `host-bridge` 的 `allowedOrigins` 是精确列表，不含 `*`
- [ ] 业务 API 的 `Access-Control-Allow-Origin` 是具体 origin（用 Cookie 时）
- [ ] 用 Cookie 时设置了 `Vary: Origin`
- [ ] 跨站 Cookie 是 `SameSite=None; Secure`
- [ ] 宿主页 CSP 放行了 `wss://<框架域名>`（否则 WS 连不上）
- [ ] 框架的 token 与用户登录态同生命周期（用户登出后 token 也应失效）
- [ ] 敏感工具（删除、支付）已标记 `annotations.destructiveHint`
- [ ] 用 `data-ai-block` 屏蔽了不该让 AI 操作的宿主元素

---

## 六、调试

| 现象 | 排查 |
|---|---|
| 浮层不出现 | 看 console 是否有 CSP 拦截；确认 `data-auto-mount` 不为 `false` |
| WS 连不上 | 检查 `wss://` 是否被 CSP `connect-src` 放行；反向代理是否支持 Upgrade |
| 工具调用返回 401 | 凭证没传到业务 API。用 `bearer` 时确认 token 有效 |
| iframe 里 AI 无法操作页面 | `host-bridge` 未加载 / `allowedOrigins` 不含 iframe origin |
| `Access-Control-Allow-Origin: *` 报错 | 用了 Cookie + 通配符，二者不可共存（见 §4.1） |
