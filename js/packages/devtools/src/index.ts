/**
 * Devtools 主入口。
 *
 * # 用途
 *
 * 开发期可视化编辑：选中页面元素 → 改样式/文案 → 生成提示词 →
 * 拷给编码 AI（Cursor / Claude Code）去改源码。
 *
 * # 与 AI-Bridge 的关系
 *
 * **无关**。这是开发者工具，不进信任度体系，不连 WS，不产生工具调用。
 * 刻意不依赖 `@ai-bridge/core`，避免耦合 —— 它要能塞进**任何**项目，
 * 哪怕那个项目不用 AI-Bridge。
 *
 * # 生产剔除（三层保险）
 *
 * 1. 调用方用 `if (import.meta.env.DEV) { import(...) }` —— 
 *    生产构建时整个模块被 tree-shake，代码**不在产物里**（无法绕过）
 * 2. Vite 插件用 `apply: 'serve'` —— 插件在生产构建时不运行
 * 3. 本函数的 `enabled` 选项 —— 显式开关，默认关
 */

import { Editor } from './editor';
import { extractContext } from './selection';
import type { PromptOptions } from './prompt';
import { buildPrompt, copyToClipboard } from './prompt';
import { createUI } from './ui';

/** Devtools 配置。 */
export interface DevtoolsConfig {
  /**
   * 是否启用。默认 **false** —— 必须显式打开。
   *
   * 为什么默认关：万一调用方忘了用 import.meta.env.DEV 包裹，
   * 生产环境的用户也不会看到编辑面板。
   */
  enabled?: boolean;
  /**
   * 触发键。按住它点击元素才进入选中（默认 Alt）。
   *
   * 为什么不主动拦截所有点击：会破坏宿主页面的正常交互，
   * 开发者自己也会烦。按住修饰键是"我要编辑"的明确意图。
   */
  modifier?: 'alt' | 'ctrl' | 'meta' | 'shift';
  /** 可选：选区限制在某个容器内（避免选中 devtools 自己的 UI）。 */
  root?: HTMLElement;
  /**
   * 可选：额外的提示词上下文（如项目名、设计规范）。
   * 会附在提示词的「补充信息」里。
   */
  hints?: string[];
  /** 可选：额外的约束（如「遵循 tailwind 类名约定」）。 */
  constraints?: string[];
}

/** Devtools 句柄。 */
export interface DevtoolsHandle {
  /** activate 进入选中模式。 */
  activate(): void;
  /** deactivate 退出选中模式。 */
  deactivate(): void;
  /** isActive 当前是否在选中模式。 */
  isActive(): boolean;
  /** destroy 移除所有 DOM 与监听。 */
  destroy(): void;
}

/** 修饰键 → MouseEvent 属性。 */
const MODIFIER_MAP: Record<string, keyof MouseEvent> = {
  alt: 'altKey',
  ctrl: 'ctrlKey',
  meta: 'metaKey',
  shift: 'shiftKey',
};

/**
 * 创建 devtools 实例。
 *
 * 不自动激活 —— 调用方需要显式 `activate()`（或按住修饰键点击）。
 * 这样即使误启用也不会干扰正常操作。
 */
export function createDevtools(cfg: DevtoolsConfig = {}): DevtoolsHandle {
  const doc = cfg.root?.ownerDocument ?? document;
  const win = doc.defaultView;
  const modifierKey = MODIFIER_MAP[cfg.modifier ?? 'alt'] ?? 'altKey';

  if (cfg.enabled === false) {
    // 显式禁用：返回空实现，不挂任何监听
    return {
      activate() {},
      deactivate() {},
      isActive: () => false,
      destroy() {},
    };
  }

  const editor = new Editor();
  let active = false;
  let hovered: HTMLElement | null = null;
  let selected: HTMLElement | null = null;

  const ui = createUI(doc, editor, {
    onSelectParent() {
      const cur = editor.target();
      const parent = cur?.parentElement;
      if (parent && parent !== doc.body && parent !== doc.documentElement) {
        selectElement(parent);
      }
    },
    onExit() {
      deactivate();
    },
  });

  /** 判断是否应该处理这个元素（排除 devtools 自己的 UI）。 */
  function isCandidate(el: EventTarget | null): el is HTMLElement {
    if (!el || !(el instanceof (win?.HTMLElement ?? HTMLElement))) return false;
    // 排除自己的高亮层与面板
    if (el.id === 'aib-devtools-highlight' || el.id === 'aib-devtools-host') return false;
    if (el.closest?.('#aib-devtools-host')) return false;
    // 排除 html / body
    if (el === doc.body || el === doc.documentElement) return false;
    // 有限制容器时，必须在其内部
    if (cfg.root && !cfg.root.contains(el)) return false;
    return true;
  }

  function selectElement(el: HTMLElement): void {
    selected = el;
    ui.openPanel(el);
  }

  // ---- 事件处理 ----

  const onMouseMove = (ev: MouseEvent): void => {
    if (!active) return;
    if (!ev[modifierKey]) {
      ui.hideHover();
      hovered = null;
      return;
    }
    const target = ev.target;
    if (!isCandidate(target)) return;
    if (target === hovered) return;
    hovered = target;
    ui.showHover(target);
  };

  const onClick = (ev: MouseEvent): void => {
    if (!active) return;
    // 只处理按住修饰键的点击 —— 普通点击放行给页面
    if (!ev[modifierKey]) return;
    const target = ev.target;
    if (!isCandidate(target)) return;

    // 阻止默认行为与冒泡：避免触发页面自己的点击逻辑
    // （比如点了一个按钮，页面真的提交了订单）
    ev.preventDefault();
    ev.stopPropagation();
    selectElement(target);
  };

  const onKeyDown = (ev: KeyboardEvent): void => {
    if (!active) return;
    if (ev.key === 'Escape') {
      if (ui.isPanelOpen()) {
        ui.closePanel();
        selected = null;
      } else {
        deactivate();
      }
      ev.preventDefault();
    }
  };

  // capture 阶段拦截，确保在页面自己的处理器之前执行
  doc.addEventListener('mousemove', onMouseMove, true);
  doc.addEventListener('click', onClick, true);
  doc.addEventListener('keydown', onKeyDown, true);

  function activate(): void {
    if (active) return;
    active = true;
    ui.toast('编辑模式已开启：按住 ' + modifierLabel(cfg.modifier ?? 'alt') + ' 点击元素');
  }

  function deactivate(): void {
    if (!active) return;
    active = false;
    ui.closePanel();
    ui.hideHover();
    editor.setTarget(null);
    hovered = null;
    selected = null;
    ui.toast('编辑模式已关闭');
  }

  function destroy(): void {
    doc.removeEventListener('mousemove', onMouseMove, true);
    doc.removeEventListener('click', onClick, true);
    doc.removeEventListener('keydown', onKeyDown, true);
    ui.destroy();
    editor.setTarget(null);
  }

  return {
    activate,
    deactivate,
    isActive: () => active,
    destroy,
  };
}

function modifierLabel(m: string): string {
  switch (m) {
    case 'ctrl':
      return 'Ctrl';
    case 'meta':
      return '⌘';
    case 'shift':
      return 'Shift';
    default:
      return 'Alt';
  }
}

/**
 * 便捷函数：生成提示词（不依赖 UI）。
 *
 * 供程序化调用 —— 例如在测试里、或在自定义 UI 里。
 */
export function generatePrompt(
  el: HTMLElement,
  opts: PromptOptions,
): string {
  const editor = new Editor();
  editor.setTarget(el);
  const result = buildPrompt(extractContext(el), editor.state(), opts);
  return result.markdown;
}

export { extractContext } from './selection';
export { buildPrompt, copyToClipboard, extractRoute } from './prompt';
export type { ElementContext } from './selection';
export type { PromptOptions, PromptResult } from './prompt';
export type { StyleChange, TextChange, EditorState } from './editor';
