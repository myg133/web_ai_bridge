# 可视化编辑 + 提示词生成（devtools）

> 开发期工具：选中页面元素 → 直接改样式/文案 → 生成提示词 → 粘给编码 AI 改源码。
>
> **与 AI-Bridge 无关** —— 不连 WS、不进信任度体系、不产生工具调用。
> 它只输出一段 markdown 文本。

---

## 一、生产环境自动关闭（三层保险）

这是接入方最关心的问题。答案是：**不需要任何"关闭"配置，生产构建时它根本不存在。**

### 第 1 层：编译期完全剔除（最重要）

```ts
// main.ts
if (import.meta.env.DEV) {
  import('@ai-bridge/devtools').then(({ createDevtools }) => {
    createDevtools({ enabled: true }).activate();
  });
}
```

`import.meta.env.DEV` 在构建时被静态替换为 `false`，Vite 的 tree-shaking 因此知道
那个动态 import **永远不执行**，整个模块（及其依赖链）不会进入产物。

**实测证据**（真实 Vite 项目）：

```bash
$ npx vite build
dist/assets/index-YGxP0LVi.js   0.77 kB

$ grep -r "createDevtools\|aib-devtools\|buildPrompt" dist/
# 全部无匹配

$ for m in aib-devtools createDevtools data-aib-src 选中元素 生成提示词; do
    grep -rq "$m" dist/ && echo "❌ $m" || echo "✅ 无 $m"
  done
✅ 无 aib-devtools      ✅ 无 createDevtools   ✅ 无 data-aib-src
✅ 无 选中元素          ✅ 无 生成提示词       ✅ 无 buildPrompt
```

产物 766 字节，与不引入 devtools 时**完全一致**。

### 为什么不是「运行时判断」

```ts
// ❌ 错误做法：代码仍在产物里，改个变量就能绕过
if (location.hostname === 'localhost') { ... }

// ✅ 正确做法：代码不在产物里
if (import.meta.env.DEV) { import('./devtools') }
```

生产环境的用户即使打开 devtools、改 `localStorage`、注入脚本，**也没有代码可运行**。

### 第 2 层：Vite 插件只在 dev 生效

```ts
// vite-plugin.ts
return {
  name: 'ai-bridge-devtools',
  apply: 'serve',      // ← 生产构建时插件完全不运行
  enforce: 'pre',
  transform(code, id) { /* 注入 data-aib-src */ },
};
```

生产构建时插件不参与，连属性注入都不会发生。

### 第 3 层：显式开关，默认关

```ts
createDevtools({ enabled: true })   // 必须显式打开
createDevtools()                    // 默认 enabled: false → 返回空实现
```

即使调用方忘了用 `import.meta.env.DEV` 包裹，也只是"代码在但没启用"，
不会自动弹出编辑面板。

---

## 二、接入

### 1. 装包

```bash
pnpm add -D @ai-bridge/devtools
```

### 2. Vite 配置（可选，用于行号增强）

```ts
// vite.config.ts
import { defineConfig } from 'vite';
import { devtoolsPlugin } from '@ai-bridge/devtools/vite';

export default defineConfig({
  plugins: [devtoolsPlugin()],
});
```

**不加也能用** —— 只是提示词里没有 `src/Cart.tsx:42` 这样的精确位置，
AI 靠文本/class 搜索定位（通常也够用）。

### 3. 入口

```ts
// main.ts
if (import.meta.env.DEV) {
  import('@ai-bridge/devtools').then(({ createDevtools }) => {
    createDevtools({
      enabled: true,
      // 可选：额外上下文，会附在提示词里
      hints: ['项目使用 Tailwind + 自有设计系统'],
      constraints: ['保持现有 class 命名约定', '不要引入新的依赖'],
      // 可选：限制选区范围（避免选中导航栏这类公共区域）
      // root: document.querySelector('#app')!,
    });
  });
}
```

### 4. 使用

1. 被默认方式激活后在控制台调 `dt.activate()`，或直接用快捷键
2. **按住 `Alt` 悬停** → 蓝色虚线框高亮
3. **按住 `Alt` 点击** → 打开右侧面板
4. 改样式 / 改文案（实时预览）
5. 填写「你想要什么」（自然语言意图）
6. 点「复制提示词」→ 粘给 Cursor / Claude Code

**为什么是 `Alt+点击` 而不是直接点击**：直接拦截点击会破坏页面正常交互，
开发者自己也会烦。修饰键是"我要编辑"的明确意图。

---

## 三、生成的提示词长什么样

```markdown
## 任务

把按钮改成警告色并加圆角，让它更突出。

约束：
- 保持现有 class 命名约定

## 目标

- 页面路由：`/cart`
- 完整 URL：`https://acme.com/cart?step=2`
- 元素：`button#submit.btn.btn-primary`，文本「提交订单」
- 位置：div.card 内，第 3 个同类元素
- 尺寸：96×36 px
- 结构路径：`div.card > button.submit-btn`

> **定位提示**：结构路径是运行时 DOM 的，源码经编译后通常与之不一致。
> 优先在源码中搜索文本「提交订单」—— 通常能直接命中这一处。
> 其次搜索 class `btn`。

## 当前代码特征

```html
<button class="btn btn-primary" id="submit" data-aib-src="src/Cart.tsx:42">提交订单</button>
```

关键样式：

```css
background-color: #2563eb;
color: #fff;
border-radius: 4px;
padding: 8px 16px;
```

## 期望变更

（以下是用户在设计工具里直接调整后的结果，请据此改源码）

- 文案：`提交订单` → `立即下单`
- `background-color`：`rgb(37, 99, 235)` → `#f97316`
- `border-radius`：`4px` → `8px`
```

### 三个设计要点

**1. 任务在前，上下文在后**

AI 先看到「要做什么」，再看「在哪做」。反过来会让它迷失在细节里。

**2. 明确的搜索提示**

不给提示的话，AI 会照抄 CSS selector 去源码里搜 —— 那在编译后的代码里根本不存在。
提示它「搜文本」是最有效的定位方式，因为文本通常全局唯一。

**3. 区分「现状」与「期望」**

只给最终状态的话，AI 不知道哪些是用户改的、哪些是原本就有的。

---

## 四、线索为什么是"冗余组合"而不是单一锚点

每种线索单独都有缺陷：

| 线索 | 缺陷 |
|---|---|
| `id` | 大多数元素没有（React/Vue 项目 <10% 覆盖率） |
| CSS selector | 编译后结构变化，源码里不存在对应物 |
| `outerHTML` | 太长，且含运行时状态 |
| 样式 | 只能描述"长什么样"，不能定位 |
| **文本内容** | **通常全局唯一 → 最强的搜索锚点** |

所以提示词里同时给出：路由 + 文本 + class + 结构路径 + 尺寸 + 样式。
AI 可以交叉验证 —— 一条不准还有别的。

### 主动过滤掉的噪音

| 类型 | 例子 | 为什么过滤 |
|---|---|---|
| 动态 id | `:r1:`（React useId）、`radix-3` | 编译产物，每次渲染都变 |
| 工具类 | `flex`、`mt-2`、`text-sm` | 对定位无帮助，且有几百个 |
| CSS module 哈希 | `Button_root__a1b2c` | 源码里不是这个字面量 |

---

## 五、编辑能力范围（刻意保守）

| 级别 | 支持 | 说明 |
|---|---|---|
| 文案 | ✅ | `textContent` |
| 颜色 | ✅ | color / background-color |
| 尺寸 | ✅ | font-size / padding / margin / width / height |
| 装饰 | ✅ | border-radius / border / box-shadow |
| **布局** | ❌ | display / position / flex —— 改了容易把页面搞乱，且 AI 很难从"我把 display 改成 grid"推断源码怎么改 |
| **结构** | ❌ | 增删元素 —— 会破坏事件绑定 |

### 只做预览，不写回源码

编辑改的是运行时 DOM（`el.style.xxx`），**刷新即丢失**。

真正改代码靠 AI 按提示词去改。这样避免"编辑后忘记同步"的问题 ——
用户看到页面上改好了，如果以为代码也改了，那才是灾难。

---

## 六、已知限制

**Vite 插件用正则而非 AST**

解析 JSX/Vue/Svelte 的 AST 需要引入各框架的编译器（体积大、版本敏感）。
这里的需求很窄（找标签 + 位置），正则足够且对三种框架通用。

局限：
- 只处理小写标签（大写开头是组件，注入会变成 props 触发警告）
- 不处理 `React.createElement` 动态生成
- 行号是开标签的行号，不是属性所在行

**`/tmp` 或网络盘上的项目** —— 部分环境文件锁会导致 dev server 热更新异常（与本工具无关）。

---

## 七、实现位置

| 文件 | 职责 |
|---|---|
| `src/selection.ts` | 提取元素上下文（含噪音过滤） |
| `src/editor.ts` | 样式/文案编辑 + diff 记录 |
| `src/prompt.ts` | 提示词生成 + 剪贴板 |
| `src/ui.ts` | 高亮遮罩 + 属性面板（Shadow DOM 隔离） |
| `src/vite-plugin.ts` | 源码位置注入（`apply: 'serve'`） |
| `src/index.ts` | 入口（三层保险的开关） |

测试 43 项，覆盖：上下文提取、选择器噪音过滤、编辑器 diff 与还原、
提示词结构、Vite 插件注入与生产剔除。
