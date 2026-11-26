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
