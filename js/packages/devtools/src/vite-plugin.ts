/**
 * Vite 插件：开发期注入源码位置信息。
 *
 * # 三层保险中的第 2 层
 *
 * `apply: 'serve'` 让插件**只在 dev server 生效**。生产构建时插件
 * 完全不运行 —— 连属性注入都不会发生。这比"运行时判断"可靠：
 * 运行时判断的代码仍在产物里，改个变量就能绕过。
 *
 * # 注入什么
 *
 * `data-aib-src="src/components/Cart.tsx:42:7"`
 *
 * 有了它，提示词能精确到文件:行，AI 不用猜。没有它也能用
 * （靠文本/class 搜索），所以这是**可选增强**。
 *
 * # 为什么用正则而不是 AST
 *
 * 解析 JSX/Vue/Svelte 的 AST 需要引入各框架的编译器（体积大、版本敏感）。
 * 而这里的需求很窄：找到「标签名 + 它在文件中的位置」。
 * 正则足够，且对三种框架通用。
 *
 * 已知局限（可接受）：
 *   - 只处理 `(` 后的 JSX 返回（大多数情况够用）
 *   - 不处理动态生成的元素（如 `React.createElement`）
 *   - 行号是开标签的行号，不是属性所在行
 */

import type { Plugin } from 'vite';

/** 插件选项。 */
export interface DevtoolsPluginOptions {
  /**
   * 要处理哪些文件。默认 React/Vue/Svelte 的常见扩展名。
   */
  include?: RegExp;
  /**
   * 注入的属性名。默认 `data-aib-src`。
   *
   * 改成别的名字可以避免与已有工具冲突。
   */
  attribute?: string;
}

/** 默认处理的文件类型。 */
const DEFAULT_INCLUDE = /\.(jsx|tsx|vue|svelte|js|ts)$/;

/**
 * 创建 devtools Vite 插件。
 *
 * 用法：
 *
 * ```ts
 * // vite.config.ts
 * import { devtoolsPlugin } from '@ai-bridge/devtools/vite';
 *
 * export default defineConfig({
 *   plugins: [devtoolsPlugin()],
 * });
 * ```
 *
 * ⚠️ 本插件只在 `vite dev` 生效。生产构建（`vite build`）里
 * 插件不运行，因此**不需要**额外配置来关闭它。
 */
export function devtoolsPlugin(opts: DevtoolsPluginOptions = {}): Plugin {
  const include = opts.include ?? DEFAULT_INCLUDE;
  const attr = opts.attribute ?? 'data-aib-src';

  return {
    name: 'ai-bridge-devtools',
    // 只在 dev server 生效 —— 生产构建完全不参与
    apply: 'serve',
    enforce: 'pre',

    transform(code, id) {
      // 跳过虚拟模块、node_modules、非目标扩展名
      if (id.startsWith('\0') || id.includes('/node_modules/')) return null;
      if (!include.test(id)) return null;

      const injected = injectSourceLocations(code, id, attr);
      if (injected === code) return null; // 没变化就不要新的 sourcemap

      return { code: injected, map: null };
    },
  };
}

/**
 * 给 JSX/模板标签注入源码位置属性。
 *
 * 只处理**小写标签**（HTML 元素）—— 大写开头的是组件，
 * 给组件注入属性会变成 props，可能触发 React 的未知 prop 警告。
 *
 * 导出以便单测。
 */
export function injectSourceLocations(code: string, id: string, attr: string): string {
  const file = cleanPath(id);
  const lines = code.split('\n');
  const out: string[] = [];

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]!;
    const loc = `${file}:${i + 1}`;

    // 匹配 JSX/HTML 开标签：<div 、<button 等小写标签
    // 负向断言排除自闭合与已注入的
    const injected = line.replace(
      /<([a-z][a-z0-9-]*)(\s|>)/g,
      (match, tag: string, after: string, offset: number) => {
        // 已经有该属性就不重复注入
        const rest = line.slice(offset, offset + 200);
        if (rest.includes(`${attr}=`)) return match;
        // 《》 忽略 Vue 的 <template> / <script> 等块标签
        if (BLOCK_TAGS.has(tag)) return match;
        return `<${tag} ${attr}="${loc}"${after}`;
      },
    );

    out.push(injected);
  }

  return out.join('\n');
}

/** 不该被注入的块级标签。 */
const BLOCK_TAGS = new Set([
  'template',
  'script',
  'style',
  'html',
  'head',
  'body',
  'meta',
  'link',
]);

/** 把绝对路径压成仓库相对路径，避免提示词里出现本机目录。 */
function cleanPath(id: string): string {
  // 去掉 query（Vite 会加 ?v=xxx）
  const noQuery = id.split('?')[0]!;
  // 取 src/ 之后的部分，这是源码在提示词里最有意义的形式
  const m = noQuery.match(/\/(src\/.*)$/);
  if (m) return m[1]!;
  // 兜底：只留文件名
  const parts = noQuery.split('/');
  return parts.slice(-2).join('/');
}
