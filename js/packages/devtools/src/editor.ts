/**
 * 页面元素的运行时编辑（样式 / 文案）。
 *
 * # 定位：只做预览，不写回源码
 *
 * 编辑改的是**运行时 DOM**（`el.style.xxx` / `el.textContent`），
 * 刷新即丢失。真正改代码靠 AI 按生成的提示词去改源码。
 *
 * 为什么不做"写回"：页面在浏览器里，写回源码需要文件系统访问
 * （只有 dev server 能提供），且要处理格式化、冲突、语法树改写 ——
 * 那是另一个产品。本工具的价值是**把「我要改什么」表达清楚**，
 * 交给编码 AI 去改。
 *
 * # 为什么记录 diff
 *
 * 提示词必须区分「当前是什么」和「我要改成什么」。只给最终状态的话，
 * AI 不知道哪些是用户改的、哪些是原本就有的。
 */

/** 一次样式修改。 */
export interface StyleChange {
  /** CSS 属性名（kebab-case，如 font-size）。 */
  property: string;
  /** 修改前的值（来自 computed style）。 */
  from: string;
  /** 修改后的值。 */
  to: string;
}

/** 一次文案修改。 */
export interface TextChange {
  from: string;
  to: string;
}

/** 编辑器状态快照。 */
export interface EditorState {
  el: HTMLElement | null;
  styleChanges: StyleChange[];
  textChange: TextChange | null;
}

/**
 * Editor 管理对**单个**元素的编辑。
 *
 * 切换元素时清空改动记录 —— 不同元素的改动不能混在同一个提示词里。
 */
export class Editor {
  private el: HTMLElement | null = null;

  /** 原始 inline 值，用于 reset 精确恢复（'' 表示原本没有 inline）。 */
  private originalInline = new Map<string, string>();
  /** 原始 computed 值，用于 diff 的 from。 */
  private computedBaseline = new Map<string, string>();

  private originalText: string | null = null;
  private styleChanges: StyleChange[] = [];
  private textChange: TextChange | null = null;

  /** target 返回当前编辑的元素。 */
  target(): HTMLElement | null {
    return this.el;
  }

  /** setTarget 切换目标元素并清空改动。 */
  setTarget(el: HTMLElement | null): void {
    this.revertAll();
    this.el = el;
    this.originalText = el ? (el.textContent ?? '') : null;
  }

  /** hasChanges 报告是否有未提交的改动。 */
  hasChanges(): boolean {
    return this.styleChanges.length > 0 || this.textChange !== null;
  }

  /** reset 撤销所有改动，恢复原样。 */
  reset(): void {
    this.revertAll();
    // 保持当前元素，只清改动
    if (this.el) {
      this.originalText = this.el.textContent ?? '';
    }
  }

  /**
   * revertAll 把所有改动还原到原始状态并清空记录。
   *
   * 与 reset 的区别：reset 保留当前选中元素，revertAll 只做还原。
   */
  private revertAll(): void {
    const el = this.el;
    if (el) {
      for (const [prop, value] of this.originalInline) {
        if (value === '') {
          el.style.removeProperty(prop);
        } else {
          el.style.setProperty(prop, value);
        }
      }
      if (this.textChange && this.originalText !== null) {
        el.textContent = this.originalText;
      }
    }
    this.originalInline.clear();
    this.computedBaseline.clear();
    this.styleChanges = [];
    this.textChange = null;
  }

  /** setStyle 修改一个样式属性（支持 kebab-case 与 camelCase）。 */
  setStyle(property: string, value: string): void {
    const el = this.el;
    if (!el) return;

    const prop = toKebab(property);

    // 首次改该属性：同时记录 inline 原值（reset 用）与 computed 基线（diff 用）
    if (!this.originalInline.has(prop)) {
      const win = el.ownerDocument.defaultView;
      this.originalInline.set(prop, el.style.getPropertyValue(prop));
      const computed = win ? win.getComputedStyle(el).getPropertyValue(prop).trim() : '';
      this.computedBaseline.set(prop, computed);
    }

    const baseline = this.computedBaseline.get(prop) ?? '';
    const inlineOrig = this.originalInline.get(prop) ?? '';

    // 改回原值：移除记录并恢复 inline 原值。
    //
    // 两个条件都要判，因为两者格式可能不同：
    //   inline 原值   "blue"
    //   computed 基线 "rgb(0, 0, 255)"   ← 浏览器规范化了
    // 用户输入 "blue" 时只比较 baseline 会不等，diff 永远消不掉
    // （实测踩到：改回原色后「重置改动」按钮仍是亮着的）。
    if (value === '' || value === baseline || value === inlineOrig) {
      this.styleChanges = this.styleChanges.filter((c) => c.property !== prop);
      const orig = this.originalInline.get(prop) ?? '';
      if (orig === '') {
        el.style.removeProperty(prop);
      } else {
        el.style.setProperty(prop, orig);
      }
      return;
    }

    el.style.setProperty(prop, value);

    const existing = this.styleChanges.find((c) => c.property === prop);
    if (existing) {
      existing.to = value;
    } else {
      this.styleChanges.push({ property: prop, from: baseline, to: value });
    }
  }

  /** setText 修改文本内容。 */
  setText(value: string): void {
    const el = this.el;
    if (!el) return;

    // 改回原值 → 清除记录
    if (value === this.originalText) {
      if (this.originalText !== null) el.textContent = this.originalText;
      this.textChange = null;
      return;
    }

    if (!this.textChange) {
      this.textChange = { from: this.originalText ?? '', to: value };
    } else {
      this.textChange.to = value;
    }
    el.textContent = value;
  }

  /** state 返回当前状态快照。 */
  state(): EditorState {
    return {
      el: this.el,
      styleChanges: this.styleChanges.map((c) => ({ ...c })),
      textChange: this.textChange ? { ...this.textChange } : null,
    };
  }
}

function toKebab(s: string): string {
  return s.includes('-') ? s : s.replace(/[A-Z]/g, (m) => '-' + m.toLowerCase());
}
