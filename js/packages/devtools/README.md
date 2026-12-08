# @ai-bridge/devtools

开发期可视化编辑：选中页面元素 → 改样式/文案 → 生成提示词 → 粘给编码 AI。

**与 AI-Bridge 运行时无关** —— 不连 WS、不产生工具调用，只输出 markdown。

## 生产自动关闭（无需配置）

```ts
// main.ts —— 生产构建时整个模块被 tree-shake，代码不在产物里
if (import.meta.env.DEV) {
  import('@ai-bridge/devtools').then(({ createDevtools }) => {
    createDevtools({ enabled: true }).activate();
  });
}
```

三层保险：编译期剔除（`import.meta.env.DEV` + 动态 import）、
Vite 插件 `apply: 'serve'`、`enabled` 默认 false。

## 可选：行号增强

```ts
// vite.config.ts
import { devtoolsPlugin } from '@ai-bridge/devtools/vite';
export default defineConfig({ plugins: [devtoolsPlugin()] });
```

注入 `data-aib-src="src/Cart.tsx:42"`，提示词能精确到行。

用法与设计说明见 `docs/guides/guide-devtools.md`。
