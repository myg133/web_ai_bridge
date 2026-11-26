export interface ScannedElement {
  el: HTMLElement;
  tag: string;
  role?: string;
  label?: string;
  text?: string;
  value?: string;
  options?: string[];
  enabled: boolean;
  visible: boolean;
}

export interface ScanOptions {
  /** 最多返回多少个元素，默认 200。 */
  maxElements?: number;
}

const INTERACTIVE_SELECTOR = [
  'button',
  'a[href]',
  'input:not([type="hidden"]):not([type="password"])',
  'select',
  'textarea',
  '[role="button"]',
  '[role="link"]',
  '[role="checkbox"]',
  '[role="radio"]',
  '[role="tab"]',
  '[role="menuitem"]',
  '[contenteditable="true"]',
].join(',');

/**
 * 判断元素是否对用户可见。
 *
 * 必须沿着祖先链检查：`getComputedStyle` 在 jsdom（以及真实浏览器里
 * 部分属性）不会把祖先的 display:none 继承到子元素上，只看自身会
 * 让「隐藏容器里的按钮」泄漏进快照，模型随后就能点击一个用户看不到的控件。
 */
function isVisible(el: HTMLElement): boolean {
  if (!el.isConnected) return false;

  const doc = el.ownerDocument;
  const view = doc.defaultView;

  for (let node: HTMLElement | null = el; node; node = node.parentElement) {
    if (node.hidden) return false;
    if (node.hasAttribute('aria-hidden') && node.getAttribute('aria-hidden') === 'true') {
      return false;
    }
    // 祖先也被 data-ai-block 屏蔽时，整棵子树都不可操作
    if (node.hasAttribute('data-ai-block')) return false;

    const style = view?.getComputedStyle(node);
    if (style) {
      if (style.display === 'none') return false;
      if (style.visibility === 'hidden' || style.visibility === 'collapse') return false;
      if (style.opacity === '0') return false;
    }
  }
  return true;
}

/** 属性选择器里的 id 转义，兼容缺少 CSS.escape 的环境（如部分 jsdom 版本）。 */
function escapeAttrValue(value: string): string {
  const cssApi = (globalThis as { CSS?: { escape?: (v: string) => string } }).CSS;
  if (typeof cssApi?.escape === 'function') return cssApi.escape(value);
  return value.replace(/["\\]/g, '\\$&');
}

/** 从 label[for] / 祖先 label / aria-label / placeholder / name 依次推断标签。 */
function inferLabel(el: HTMLElement): string | undefined {
  const doc = el.ownerDocument;
  const id = el.getAttribute('id');
  if (id) {
    const labelEl = doc.querySelector(`label[for="${escapeAttrValue(id)}"]`);
    if (labelEl?.textContent) return labelEl.textContent.trim();
  }
  const ancestorLabel = el.closest('label');
  if (ancestorLabel?.textContent) {
    return ancestorLabel.textContent.trim();
  }
  return (
    el.getAttribute('aria-label')?.trim() ||
    el.getAttribute('placeholder')?.trim() ||
    el.getAttribute('name')?.trim() ||
    undefined
  );
}

function inferRole(el: HTMLElement): string | undefined {
  const explicit = el.getAttribute('role');
  if (explicit) return explicit;
  const tag = el.tagName.toLowerCase();
  switch (tag) {
    case 'button':
    case 'a':
      return 'button';
    case 'select':
      return 'combobox';
    case 'textarea':
      return 'textbox';
    case 'input': {
      const type = (el as HTMLInputElement).type;
      if (type === 'checkbox') return 'checkbox';
      if (type === 'radio') return 'radio';
      return 'textbox';
    }
    default:
      return undefined;
  }
}

function readValue(el: HTMLElement): string | undefined {
  const tag = el.tagName.toLowerCase();
  if (tag === 'select') {
    // select 的 value 对外表现为当前选中项的可见文本，便于模型理解
    const sel = el as HTMLSelectElement;
    const selected = sel.selectedOptions[0];
    return selected?.textContent?.trim() ?? sel.value;
  }
  if (tag === 'input' || tag === 'textarea') {
    return (el as HTMLInputElement).value;
  }
  return undefined;
}

function readOptions(el: HTMLElement): string[] | undefined {
  if (el.tagName.toLowerCase() !== 'select') return undefined;
  const sel = el as HTMLSelectElement;
  return Array.from(sel.options).map((o) => o.textContent?.trim() ?? '');
}

function readText(el: HTMLElement): string | undefined {
  const tag = el.tagName.toLowerCase();
  if (tag === 'input' || tag === 'select' || tag === 'textarea') return undefined;
  const t = el.textContent?.trim();
  return t ? t.slice(0, 120) : undefined;
}

/**
 * 扫描根节点下的可交互元素。
 *
 * 筛选规则：
 *   - 命中 INTERACTIVE_SELECTOR
 *   - 带 data-ai-block 的元素整体跳过
 *   - 不可见的跳过
 *   - password 类型跳过
 */
export function scanInteractive(root: ParentNode, opts: ScanOptions = {}): ScannedElement[] {
  const max = opts.maxElements ?? 200;
  const nodes = Array.from(root.querySelectorAll<HTMLElement>(INTERACTIVE_SELECTOR));
  const out: ScannedElement[] = [];

  for (const el of nodes) {
    if (out.length >= max) break;
    if (el.hasAttribute('data-ai-block')) continue;
    if (el.closest('[data-ai-block]')) continue;
    if (isVisible(el) === false) continue;
    if (el.tagName.toLowerCase() === 'input' && (el as HTMLInputElement).type === 'password') continue;

    out.push({
      el,
      tag: el.tagName.toLowerCase(),
      role: inferRole(el),
      label: inferLabel(el),
      text: readText(el),
      value: readValue(el),
      options: readOptions(el),
      enabled: !(el as HTMLButtonElement).disabled && el.getAttribute('aria-disabled') !== 'true',
      visible: true,
    });
  }
  return out;
}
