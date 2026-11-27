import type { ToolResult } from '@ai-bridge/core';
import type { HandleTable } from './handle';

export type PrimitiveOutcome = ToolResult;

function invalidHandle(handle: string): ToolResult {
  return {
    ok: false,
    error: {
      code: 'INVALID_HANDLE',
      message: `handle ${handle} is stale; call read_page first`,
      retriable: true,
    },
  };
}

function toolError(message: string, retriable = false): ToolResult {
  return { ok: false, error: { code: 'TOOL_ERROR', message, retriable } };
}

/** 派发一次完整的用户事件序列，兼容 React / Vue 等受控组件。 */
function dispatchInputEvents(el: HTMLElement): void {
  el.dispatchEvent(new Event('input', { bubbles: true }));
  el.dispatchEvent(new Event('change', { bubbles: true }));
}

/** click 点击 handle 指向的元素。 */
export function click(table: HandleTable, handle: string): ToolResult {
  const el = table.resolve(handle);
  if (!el) return invalidHandle(handle);
  if ((el as HTMLButtonElement).disabled || el.getAttribute('aria-disabled') === 'true') {
    return toolError(`element ${handle} is disabled`);
  }
  el.click();
  return { ok: true, data: { handle, clicked: true } };
}

/** fill 填写 input / textarea / contenteditable。 */
export function fill(table: HandleTable, handle: string, value: string): ToolResult {
  const el = table.resolve(handle);
  if (!el) return invalidHandle(handle);

  const tag = el.tagName.toLowerCase();
  if (tag === 'input' || tag === 'textarea') {
    const input = el as HTMLInputElement | HTMLTextAreaElement;
    if (input.disabled) return toolError(`element ${handle} is disabled`);
    input.value = value;
    dispatchInputEvents(el);
    return { ok: true, data: { handle, value } };
  }
  if (el.isContentEditable) {
    el.textContent = value;
    dispatchInputEvents(el);
    return { ok: true, data: { handle, value } };
  }
  return toolError(`element ${handle} (${tag}) does not accept text input`);
}

/** select 在 <select> 上按值或可见文本选择一项。 */
export function select(table: HandleTable, handle: string, valueOrText: string): ToolResult {
  const el = table.resolve(handle);
  if (!el) return invalidHandle(handle);
  if (el.tagName.toLowerCase() !== 'select') {
    return toolError(`element ${handle} is not a select`);
  }
  const sel = el as HTMLSelectElement;
  if (sel.disabled) return toolError(`element ${handle} is disabled`);

  const options = Array.from(sel.options);
  const byValue = options.find((o) => o.value === valueOrText);
  const byText = options.find((o) => o.textContent?.trim() === valueOrText);
  const target = byValue ?? byText;
  if (!target) {
    return toolError(
      `option "${valueOrText}" not found; available: ${options.map((o) => o.textContent?.trim()).join(', ')}`,
    );
  }
  sel.value = target.value;
  dispatchInputEvents(el);
  return { ok: true, data: { handle, selected: target.textContent?.trim() } };
}

/** read 读取元素当前状态。 */
export function read(table: HandleTable, handle: string): ToolResult {
  const el = table.resolve(handle);
  if (!el) return invalidHandle(handle);
  const scanned = table.scanned(handle);
  const tag = el.tagName.toLowerCase();

  const data: Record<string, unknown> = {
    handle,
    tag,
    enabled: !(el as HTMLButtonElement).disabled,
  };
  if (scanned?.text !== undefined) data.text = scanned.text;
  if (scanned?.value !== undefined) data.value = (el as HTMLInputElement).value;
  if (scanned?.label !== undefined) data.label = scanned.label;
  if (scanned?.options !== undefined) data.options = scanned.options;
  if ((el as HTMLInputElement).checked !== undefined && tag === 'input') {
    data.checked = (el as HTMLInputElement).checked;
  }
  return { ok: true, data };
}

/** scroll 把元素滚动到视野内。 */
export function scroll(table: HandleTable, handle: string): ToolResult {
  const el = table.resolve(handle);
  if (!el) return invalidHandle(handle);
  el.scrollIntoView({ block: 'center', behavior: 'smooth' });
  return { ok: true, data: { handle, scrolled: true } };
}

/**
 * highlight 在元素上画一个视觉指引框（不修改 DOM 结构、不改变业务状态）。
 *
 * 这是 trust=guide 档的核心能力：AI 只能「指给用户看」，
 * 不能替用户操作。指引框用绝对定位的覆盖层实现，
 * 因此不会影响宿主页面的布局与事件。
 *
 * @param handle 目标元素句柄
 * @param label  可选的说明文字（显示在框旁）
 * @param durationMs 自动消失时间；<=0 表示一直显示直到 clearHighlights
 */
export function highlight(
  table: HandleTable,
  handle: string,
  label?: string,
  durationMs = 6000,
): ToolResult {
  const el = table.resolve(handle);
  if (!el) return invalidHandle(handle);

  if (typeof document === 'undefined') {
    return toolError('highlight requires a DOM environment');
  }

  const rect = el.getBoundingClientRect();
  const overlay = document.createElement('div');
  overlay.setAttribute('data-ai-highlight', '1');
  overlay.style.cssText = [
    'position:fixed',
    `left:${rect.left - 3}px`,
    `top:${rect.top - 3}px`,
    `width:${rect.width + 6}px`,
    `height:${rect.height + 6}px`,
    'pointer-events:none', // 关键：不拦截用户点击
    'z-index:2147483646',
    'border:2px solid #2563eb',
    'border-radius:6px',
    'box-shadow:0 0 0 3px rgba(37,99,235,.25)',
    'transition:opacity .2s',
  ].join(';');

  if (label) {
    const tag = document.createElement('div');
    tag.textContent = label;
    tag.style.cssText = [
      'position:absolute',
      'left:0',
      'top:-24px',
      'background:#2563eb',
      'color:#fff',
      'font:12px/1.6 -apple-system,BlinkMacSystemFont,sans-serif',
      'padding:2px 8px',
      'border-radius:4px',
      'white-space:nowrap',
      'max-width:320px',
      'overflow:hidden',
      'text-overflow:ellipsis',
    ].join(';');
    overlay.appendChild(tag);
  }

  document.body.appendChild(overlay);
  if (durationMs > 0) {
    setTimeout(() => overlay.remove(), durationMs);
  }

  return { ok: true, data: { handle, highlighted: true, rect: { x: rect.left, y: rect.top, w: rect.width, h: rect.height } } };
}

/** clearHighlights 移除所有指引框。 */
export function clearHighlights(): ToolResult {
  if (typeof document === 'undefined') {
    return toolError('clearHighlights requires a DOM environment');
  }
  const nodes = document.querySelectorAll('[data-ai-highlight]');
  nodes.forEach((n) => n.remove());
  return { ok: true, data: { cleared: nodes.length } };
}

/**
 * writeOutput 向「输出类」元素写入文本。
 *
 * 与 fill 的区别（这是安全边界，不是实现细节）：
 *   - fill 目标是**表单控件**（input/textarea/select），值可能被提交到服务端
 *   - writeOutput 目标是**展示区**（div/span/p/pre/结果区），只影响用户所见
 *
 * 因此 writeOutput 属于 assist 档（可以写"提示"，但不能替用户提交）。
 * 若目标元素是表单控件，直接拒绝 —— 否则会绕过 fill 的信任度要求。
 */
export function writeOutput(
  table: HandleTable,
  handle: string,
  text: string,
  mode: 'replace' | 'append' = 'replace',
): ToolResult {
  const el = table.resolve(handle);
  if (!el) return invalidHandle(handle);

  const tag = el.tagName.toLowerCase();

  // 拒绝表单控件：这些是 fill 的职责，且会被提交。
  // 允许它们会让「assist 档只能写展示内容」的约定失效。
  const formTags = new Set(['input', 'textarea', 'select']);
  if (formTags.has(tag)) {
    return toolError(
      `element ${handle} (${tag}) is a form control; use fill instead of writeOutput`,
    );
  }
  // contenteditable 通常用于富文本输入，同样视为可提交的输入。
  // 不依赖 el.isContentEditable —— 它在 jsdom 与部分场景下不可靠，
  // 直接用属性判断（空字符串或 "true" 都表示可编辑）。
  const ce = el.getAttribute('contenteditable');
  const editable = el.isContentEditable || ce === '' || ce === 'true' || ce === 'plaintext-only';
  if (editable) {
    return toolError(
      `element ${handle} is contenteditable (an editable input); use fill instead of writeOutput`,
    );
  }

  if (mode === 'append') {
    el.textContent = (el.textContent ?? '') + text;
  } else {
    el.textContent = text;
  }

  // 通知宿主框架内容已变化（React/Vue 等若监听 DOM 也能感知）
  el.dispatchEvent(new Event('input', { bubbles: true }));

  return { ok: true, data: { handle, written: text.length, mode } };
}
