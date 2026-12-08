/**
 * 提示词生成。
 *
 * # 这是本工具的核心产出
 *
 * 用户选元素、改样式、写意图 —— 最终就是为了生成一段能直接粘给
 * 编码 AI（Cursor / Claude Code）的提示词。提示词质量决定 AI 改得准不准。
 *
 * # 设计原则
 *
 * 1. **任务在前**：AI 先看到「要做什么」，再看到「在哪做」。
 *    反过来（先一堆上下文）会让 AI 迷失在细节里。
 * 2. **搜索提示**：明确告诉 AI 该用什么方式定位（搜文本 > 搜 class > 搜路径）。
 *    不给提示的话，AI 会照抄 CSS selector 去源码里搜 —— 那在编译后的
 *    代码里根本不存在。
 * 3. **区分「现状」与「期望」**：只给最终状态的话，AI 不知道哪些是用户改的。
 * 4. **可粘贴**：纯 markdown，无多余装饰，直接进 chat。
 */

import type { ElementContext } from './selection';
import type { EditorState } from './editor';

/** 生成选项。 */
export interface PromptOptions {
  /** 用户的意图描述（自然语言）。必填 —— 这是提示词的灵魂。 */
  intent: string;
  /** 可选：额外的约束（如「保持现有设计系统」）。 */
  constraints?: string[];
  /** 可选：相关文件提示（用户已知的源码位置）。 */
  hints?: string[];
}

/** 生成结果。 */
export interface PromptResult {
  markdown: string;
  /** URL 内的路由部分（便于单独取用）。 */
  route: string;
}

/**
 * 生成提示词。
 *
 * intent 为空时仍能生成（只描述现状），但会加一句提醒 ——
 * 没有意图的提示词对 AI 帮助有限。
 */
export function buildPrompt(
  ctx: ElementContext,
  state: EditorState,
  opts: PromptOptions,
): PromptResult {
  const lines: string[] = [];
  const route = extractRoute(ctx.url);

  // ---- 1. 任务（放最前，AI 先看到要做什么）----
  lines.push('## 任务');
  lines.push('');
  const intent = opts.intent.trim();
  if (intent) {
    lines.push(intent);
  } else {
    lines.push('（未填写意图 —— 请根据下面的「期望变更」推断）');
  }
  if (opts.constraints?.length) {
    lines.push('');
    lines.push('约束：');
    for (const c of opts.constraints) lines.push(`- ${c}`);
  }

  // ---- 2. 目标位置 ----
  lines.push('');
  lines.push('## 目标');
  lines.push('');
  lines.push(`- 页面路由：\`${route || '(未知)'}\``);
  if (ctx.url) lines.push(`- 完整 URL：\`${ctx.url}\``);
  lines.push(`- 元素：\`${ctx.tag}${ctx.id ? '#' + ctx.id : ''}` +
    `${ctx.classes.length ? '.' + ctx.classes.join('.') : ''}\`` +
    `，文本「${ctx.text || '(空)'}」`);
  if (ctx.parent) lines.push(`- 位置：${ctx.parent} 内，第 ${ctx.indexInParent} 个同类元素`);
  lines.push(`- 尺寸：${ctx.rect.width}×${ctx.rect.height} px`);
  lines.push(`- 结构路径：\`${ctx.selector}\``);

  // ---- 3. 搜索提示（关键：告诉 AI 怎么找）----
  lines.push('');
  lines.push('> **定位提示**：结构路径是运行时 DOM 的，源码经编译后通常与之不一致。');
  if (ctx.text) {
    lines.push(`> 优先在源码中搜索文本「${ctx.text}」—— 通常能直接命中这一处。`);
  }
  if (ctx.classes.length) {
    lines.push(`> 其次搜索 class \`${ctx.classes[0]}\`。`);
  }

  // ---- 4. 当前代码 ----
  lines.push('');
  lines.push('## 当前代码特征');
  lines.push('');
  lines.push('```html');
  lines.push(ctx.outerHTML);
  lines.push('```');
  if (Object.keys(ctx.styles).length > 0) {
    lines.push('');
    lines.push('关键样式：');
    lines.push('');
    lines.push('```css');
    for (const [k, v] of Object.entries(ctx.styles)) {
      lines.push(`${k}: ${v};`);
    }
    lines.push('```');
  }

  // ---- 5. 期望变更（用户改过的）----
  const hasChanges = state.styleChanges.length > 0 || state.textChange !== null;
  if (hasChanges) {
    lines.push('');
    lines.push('## 期望变更');
    lines.push('');
    lines.push('（以下是用户在设计工具里直接调整后的结果，请据此改源码）');
    lines.push('');
    if (state.textChange) {
      lines.push(`- 文案：\`${truncate(state.textChange.from, 80)}\` → ` +
        `\`${truncate(state.textChange.to, 80)}\``);
    }
    for (const c of state.styleChanges) {
      lines.push(`- \`${c.property}\`：\`${c.from || '(默认)'}\` → \`${c.to}\``);
    }
  }

  // ---- 6. 用户提供的提示 ----
  if (opts.hints?.length) {
    lines.push('');
    lines.push('## 补充信息');
    lines.push('');
    for (const h of opts.hints) lines.push(`- ${h}`);
  }

  return { markdown: lines.join('\n'), route };
}

/** 从 URL 取路径部分（去掉 origin 与 query）。 */
export function extractRoute(url: string): string {
  if (!url) return '';
  try {
    // 相对 URL（测试环境）兜底
    const u = new URL(url, 'http://localhost');
    return u.pathname + (u.hash || '');
  } catch {
    return url;
  }
}

function truncate(s: string, max: number): string {
  return s.length <= max ? s : s.slice(0, max) + '…';
}

/**
 * 复制到剪贴板。
 *
 * 优先 navigator.clipboard（需要 secure context），
 * 回退到 execCommand（http 页面或旧浏览器）。
 *
 * 返回是否成功 —— 失败时 UI 应提示用户手动复制，
 * 而不是静默假装成功（用户会粘贴出空内容）。
 */
export async function copyToClipboard(text: string): Promise<boolean> {
  const nav = typeof navigator !== 'undefined' ? navigator : undefined;

  if (nav?.clipboard?.writeText) {
    try {
      await nav.clipboard.writeText(text);
      return true;
    } catch {
      // 落到 execCommand
    }
  }

  if (typeof document === 'undefined') return false;
  try {
    const ta = document.createElement('textarea');
    ta.value = text;
    // 必须可见才能选中（用 fixed + opacity 0 而不是 display:none）
    ta.style.cssText = 'position:fixed;top:0;left:0;width:1px;height:1px;opacity:0;';
    ta.setAttribute('readonly', '');
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand('copy');
    document.body.removeChild(ta);
    return ok;
  } catch {
    return false;
  }
}
