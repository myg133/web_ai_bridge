import { beforeEach, describe, expect, it, vi } from 'vitest';
import { HandleTable } from '../src/handle';
import { click, fill, read, scroll, select } from '../src/primitives';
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
