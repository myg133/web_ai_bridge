import type { ScannedElement } from './scanner';

interface HandleEntry {
  el: HTMLElement;
  scanned: ScannedElement;
}

/**
 * HandleTable 维护 handle → 元素 的映射。
 *
 * handle 形如 "h1"、"h2"，按扫描顺序分配。每次 refresh 递增 rev。
 * 元素若已脱离文档（被移除/替换），resolve 返回 undefined，
 * 调用方据此返回 INVALID_HANDLE 让模型重新 read_page。
 */
export class HandleTable {
  private entries = new Map<string, HandleEntry>();
  private currentRev = 0;

  /** refresh 用一次新的扫描结果替换映射表，返回新的 rev。 */
  refresh(scanned: ScannedElement[]): number {
    const next = new Map<string, HandleEntry>();
    scanned.forEach((s, i) => {
      next.set(`h${i + 1}`, { el: s.el, scanned: s });
    });
    this.entries = next;
    this.currentRev += 1;
    return this.currentRev;
  }

  /** resolve 返回 handle 对应的元素；元素已脱离文档则返回 undefined。 */
  resolve(handle: string): HTMLElement | undefined {
    const entry = this.entries.get(handle);
    if (!entry) return undefined;
    if (!entry.el.isConnected) {
      this.entries.delete(handle);
      return undefined;
    }
    return entry.el;
  }

  /** scanned 返回 handle 对应的扫描快照信息。 */
  scanned(handle: string): ScannedElement | undefined {
    return this.entries.get(handle)?.scanned;
  }

  /** rev 返回当前快照版本号。 */
  rev(): number {
    return this.currentRev;
  }

  /** handles 返回全部 handle。 */
  handles(): string[] {
    return [...this.entries.keys()];
  }
}
