import { beforeEach, describe, expect, it, vi } from 'vitest';
import { HandleTable } from '../src/handle';
import { clearHighlights, click, fill, highlight, read, scroll, select } from '../src/primitives';
import { scanInteractive } from '../src/scanner';

function mkTable() {
  const table = new HandleTable();
  table.refresh(scanInteractive(document.body));
  return table;
}

describe('primitives', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('click dispatches a real click event', () => {
    document.body.innerHTML = `<button id="b">提交</button>`;
    const spy = vi.fn();
    document.getElementById('b')!.addEventListener('click', spy);
    const table = mkTable();

    const out = click(table, 'h1');
    expect(out.ok).toBe(true);
    expect(spy).toHaveBeenCalledTimes(1);
  });

  it('click on disabled element fails with TOOL_ERROR', () => {
    document.body.innerHTML = `<button disabled>禁用</button>`;
    const table = mkTable();
    const out = click(table, 'h1');
    expect(out.ok).toBe(false);
    expect(out.error?.code).toBe('TOOL_ERROR');
  });

  it('click on stale handle reports INVALID_HANDLE', () => {
    document.body.innerHTML = `<button id="b">x</button>`;
    const table = mkTable();
    document.getElementById('b')!.remove();
    const out = click(table, 'h1');
    expect(out.ok).toBe(false);
    expect(out.error?.code).toBe('INVALID_HANDLE');
    expect(out.error?.retriable).toBe(true);
  });

  it('fill sets input value and fires input+change', () => {
    document.body.innerHTML = `<input id="i" />`;
    const input = document.getElementById('i') as HTMLInputElement;
    const onInput = vi.fn();
    const onChange = vi.fn();
    input.addEventListener('input', onInput);
    input.addEventListener('change', onChange);
    const table = mkTable();

    const out = fill(table, 'h1', 'A-102');
    expect(out.ok).toBe(true);
    expect(input.value).toBe('A-102');
    expect(onInput).toHaveBeenCalledTimes(1);
    expect(onChange).toHaveBeenCalledTimes(1);
  });

  it('fill on non-input fails', () => {
    document.body.innerHTML = `<button>x</button>`;
    const table = mkTable();
    const out = fill(table, 'h1', 'v');
    expect(out.ok).toBe(false);
    expect(out.error?.code).toBe('TOOL_ERROR');
  });

  it('select by visible text', () => {
    document.body.innerHTML = `
      <select id="s"><option value="std">标准</option><option value="exp">加急</option></select>
    `;
    const sel = document.getElementById('s') as HTMLSelectElement;
    const spy = vi.fn();
    sel.addEventListener('change', spy);
    const table = mkTable();

    const out = select(table, 'h1', '加急');
    expect(out.ok).toBe(true);
    expect(sel.value).toBe('exp');
    expect(spy).toHaveBeenCalledTimes(1);
  });

  it('select by option value', () => {
    document.body.innerHTML = `<select id="s"><option value="a">A</option><option value="b">B</option></select>`;
    const sel = document.getElementById('s') as HTMLSelectElement;
    const table = mkTable();
    expect(select(table, 'h1', 'b').ok).toBe(true);
    expect(sel.value).toBe('b');
  });

  it('select with unknown option fails', () => {
    document.body.innerHTML = `<select id="s"><option value="a">A</option></select>`;
    const table = mkTable();
    const out = select(table, 'h1', 'nonexistent');
    expect(out.ok).toBe(false);
    expect(out.error?.code).toBe('TOOL_ERROR');
  });

  it('read returns element state', () => {
    document.body.innerHTML = `<button>提交订单</button>`;
    const table = mkTable();
    const out = read(table, 'h1');
    expect(out.ok).toBe(true);
    expect(out.data).toMatchObject({ tag: 'button', text: '提交订单', enabled: true });
  });

  it('scroll calls scrollIntoView', () => {
    document.body.innerHTML = `<button id="b">x</button>`;
    const el = document.getElementById('b')!;
    const spy = vi.fn();
    el.scrollIntoView = spy;
    const table = mkTable();
    const out = scroll(table, 'h1');
    expect(out.ok).toBe(true);
    expect(spy).toHaveBeenCalledTimes(1);
  });
});

describe('highlight（指引）', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('画出一个不拦截点击的覆盖层', () => {
    document.body.innerHTML = `<button id="b">提交</button>`;
    const table = mkTable();

    const out = highlight(table, 'h1', '点这里');
    expect(out.ok).toBe(true);

    const overlay = document.querySelector('[data-ai-highlight]') as HTMLElement;
    expect(overlay).toBeTruthy();
    expect(overlay.style.pointerEvents).toBe('none'); // 关键：不挡用户
    expect(overlay.textContent).toBe('点这里');
  });

  it('不修改页面结构（只加浮层）', () => {
    document.body.innerHTML = `<button id="b">提交</button>`;
    const table = mkTable();
    const before = document.body.innerHTML;

    highlight(table, 'h1');
    // 原按钮仍在，未被替换或包裹
    expect(document.getElementById('b')).toBeTruthy();
    expect(document.body.innerHTML.startsWith(before)).toBe(true);
  });

  it('指引后业务事件仍可触发（不改状态）', () => {
    document.body.innerHTML = `<button id="b">提交</button>`;
    const clicked = vi.fn();
    document.getElementById('b')!.addEventListener('click', clicked);
    const table = mkTable();

    highlight(table, 'h1');
    // 模拟用户点击（浮层 pointer-events:none，不拦截）
    document.getElementById('b')!.click();
    expect(clicked).toHaveBeenCalledTimes(1);
  });

  it('clearHighlights 移除全部覆盖层', () => {
    document.body.innerHTML = `<button>a</button><button>b</button>`;
    const table = mkTable();
    highlight(table, 'h1');
    highlight(table, 'h2');
    expect(document.querySelectorAll('[data-ai-highlight]')).toHaveLength(2);

    clearHighlights();
    expect(document.querySelectorAll('[data-ai-highlight]')).toHaveLength(0);
  });

  it('无效 handle 返回 INVALID_HANDLE', () => {
    const table = mkTable();
    const out = highlight(table, 'h999');
    expect(out.ok).toBe(false);
    expect(out.error?.code).toBe('INVALID_HANDLE');
  });

  it('durationMs 到期后自动移除', async () => {
    vi.useFakeTimers();
    document.body.innerHTML = `<button>b</button>`;
    const table = mkTable();
    highlight(table, 'h1', undefined, 100);
    expect(document.querySelectorAll('[data-ai-highlight]')).toHaveLength(1);

    vi.advanceTimersByTime(150);
    expect(document.querySelectorAll('[data-ai-highlight]')).toHaveLength(0);
    vi.useRealTimers();
  });
});
