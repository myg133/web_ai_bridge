/**
 * 选中元素的上下文提取。
 *
 * # 为什么收集这么多字段
 *
 * 提示词的质量取决于**线索的冗余度**。单一锚点各有缺陷：
 *
 * | 线索 | 缺陷 |
 * |---|---|
 * | id | 大多数元素没有（React/Vue 项目 <10% 覆盖率） |
 * | CSS selector | 编译后结构变化，源码里不存在对应物 |
 * | outerHTML | 太长，且含运行时状态 |
 * | 样式 | 只能描述"长什么样"，不能定位 |
 *
 * 但**文本内容**通常全局唯一（「提交订单」在源码里就一处）——
 * 它是最强的搜索锚点，其次是 class 名，再次是结构路径。
 *
 * 冗余线索让 AI 能交叉验证：一条不准还有别的。
 */

/** 元素在页面中的上下文。 */
export interface ElementContext {
  /** 页面 URL（含 query）。AI 据此定位路由/页面文件。 */
  url: string;
  /** 元素的 CSS 选择器路径（从 body 到该元素）。 */
  selector: string;
  /** 标签名（小写）。 */
  tag: string;
  /** id 属性（可能为空）。 */
  id: string | null;
  /** class 列表。 */
  classes: string[];
  /** 文本内容（截断，去多余空白）。这是最强的搜索锚点。 */
  text: string;
  /** 关键样式（只取常用的，不是全部 computed style）。 */
  styles: Record<string, string>;
  /** 元素尺寸。 */
  rect: { width: number; height: number };
  /** 外层 HTML（截断）。 */
  outerHTML: string;
  /** 在父元素中的序号（从 1 开始）。 */
  indexInParent: number;
  /** 父元素的简要描述（帮助理解上下文）。 */
  parent: string;
}

/** 要提取的样式属性。只取影响外观且 AI 常用的。 */
const STYLE_KEYS = [
  'display',
  'position',
  'width',
  'height',
  'minWidth',
  'maxWidth',
  'margin',
  'padding',
  'color',
  'backgroundColor',
  'fontSize',
  'fontWeight',
  'lineHeight',
  'textAlign',
  'border',
  'borderRadius',
  'boxShadow',
  'opacity',
  'gap',
  'flexDirection',
  'justifyContent',
  'alignItems',
] as const;

/** 文本截断长度。 */
const MAX_TEXT = 200;
/** outerHTML 截断长度。 */
const MAX_HTML = 600;

/**
 * 提取元素上下文。
 *
 * 不抛错：拿不到的字段用安全值（devtools 不能因为某个元素奇怪就崩）。
 */
export function extractContext(el: HTMLElement): ElementContext {
  const doc = el.ownerDocument;
  const win = doc.defaultView;

  const styles: Record<string, string> = {};
  if (win) {
    const cs = win.getComputedStyle(el);
    for (const k of STYLE_KEYS) {
      const v = cs[k as keyof CSSStyleDeclaration];
      if (typeof v === 'string' && v !== '' && v !== 'normal' && v !== 'none' && v !== 'auto') {
        styles[kebab(k)] = v;
      }
    }
  }

  const rect = safeRect(el);

  return {
    url: win?.location?.href ?? '',
    selector: buildSelector(el),
    tag: el.tagName.toLowerCase(),
    id: el.getAttribute('id'),
    classes: Array.from(el.classList),
    text: normalizeText(el.textContent ?? ''),
    styles,
    rect,
    outerHTML: truncate(el.outerHTML, MAX_HTML),
    indexInParent: indexInParent(el),
    parent: describeParent(el),
  };
}

/** 转成 CSS 属性名（backgroundColor → background-color）。 */
function kebab(s: string): string {
  return s.replace(/[A-Z]/g, (m) => '-' + m.toLowerCase());
}

function safeRect(el: HTMLElement): { width: number; height: number } {
  const r = el.getBoundingClientRect?.();
  if (!r) return { width: 0, height: 0 };
  return { width: Math.round(r.width), height: Math.round(r.height) };
}

function normalizeText(raw: string): string {
  const t = raw.replace(/\s+/g, ' ').trim();
  return truncate(t, MAX_TEXT);
}

function truncate(s: string, max: number): string {
  return s.length <= max ? s : s.slice(0, max) + '…';
}

/**
 * 构造 CSS 选择器路径。
 *
 * 优先用 id（最稳），否则用 tag + class，再否则加 :nth-of-type。
 * 不用 nth-child，因为它对兄弟节点变化敏感；nth-of-type 更稳。
 */
export function buildSelector(el: HTMLElement): string {
  const parts: string[] = [];
  let node: HTMLElement | null = el;

  while (node && node.nodeType === 1 && node !== node.ownerDocument.body) {
    const id = node.getAttribute('id');
    if (id && isStableID(id)) {
      parts.unshift('#' + cssEscape(id));
      break; // id 唯一，到此为止
    }

    let part = node.tagName.toLowerCase();
    const cls = Array.from(node.classList).filter(isStableClass).slice(0, 2);
    if (cls.length > 0) {
      part += '.' + cls.map(cssEscape).join('.');
    }
    parts.unshift(part);

    if (parts.length >= 4) break; // 太长的选择器没有信息量
    node = node.parentElement;
  }

  return parts.length > 0 ? parts.join(' > ') : el.tagName.toLowerCase();
}

/** 过滤掉框架生成的动态 id（如 `:r1:`、`radix-xxxx`）。 */
function isStableID(id: string): boolean {
  if (id.length > 60) return false;
  if (/^[:#]/.test(id)) return false;
  // React 的 useId 产物：:r1: / :Ra1:
  if (/^:r/i.test(id)) return false;
  // 连续数字/哈希：radix-3 / headlessui-menu-button-12
  if (/-[0-9a-f]{6,}$/i.test(id)) return false;
  return true;
}

/** 过滤掉工具类（tailwind 的 mt-2、flex 这类对定位无帮助）。 */
function isStableClass(c: string): boolean {
  if (c.length > 40) return false;
  // tailwind 风格：flex / mt-2 / text-sm / hover:bg-blue-500
  if (/^(flex|grid|block|inline|hidden|relative|absolute|fixed|sticky)$/.test(c)) return false;
  if (/^(-?[a-z]+)-(\d+|\[.+\])$/.test(c)) return false;
  if (c.includes(':') || c.includes('/') || c.includes('[')) return false;
  // CSS module 哈希：Button_root__a1b2c
  if (/__[a-z0-9]{5,}$/i.test(c)) return false;
  return true;
}

function cssEscape(s: string): string {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') return CSS.escape(s);
  return s.replace(/([^\w-])/g, '\\$1');
}

function indexInParent(el: HTMLElement): number {
  const parent = el.parentElement;
  if (!parent) return 0;
  const siblings = Array.from(parent.children).filter((c) => c.tagName === el.tagName);
  return siblings.indexOf(el) + 1;
}

/** 父元素的简要描述：「div.card（第 2 个子元素）」。 */
function describeParent(el: HTMLElement): string {
  const p = el.parentElement;
  if (!p) return '';
  let s = p.tagName.toLowerCase();
  const cls = Array.from(p.classList).filter(isStableClass).slice(0, 2);
  if (cls.length > 0) s += '.' + cls.join('.');
  const idx = Array.from(p.parentElement?.children ?? []).indexOf(p) + 1;
  if (idx > 0) s += `（第 ${idx} 个子元素）`;
  return s;
}
