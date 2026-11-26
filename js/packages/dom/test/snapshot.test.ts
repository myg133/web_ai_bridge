import { describe, expect, it } from 'vitest';
import { HandleTable } from '../src/handle';
import { scanInteractive } from '../src/scanner';
import { buildSnapshot } from '../src/snapshot';

describe('buildSnapshot', () => {
  it('produces protocol-shaped snapshot', () => {
    document.body.innerHTML = `
      <label for="sku">SKU</label>
      <input id="sku" value="A-102" />
      <button>提交订单</button>
    `;
    const table = new HandleTable();
    const scanned = scanInteractive(document.body);
    const rev = table.refresh(scanned);
    const snap = buildSnapshot(scanned, rev, { route: '/orders/1', title: '订单详情' });

    expect(snap.rev).toBe(1);
    expect(snap.route).toBe('/orders/1');
    expect(snap.title).toBe('订单详情');
    expect(snap.elements).toHaveLength(2);
    expect(snap.elements[0]).toMatchObject({ handle: 'h1', tag: 'input', label: 'SKU', value: 'A-102' });
    expect(snap.elements[1]).toMatchObject({ handle: 'h2', tag: 'button', text: '提交订单' });
  });

  it('serializes select options', () => {
    document.body.innerHTML = `
      <select><option>标准</option><option selected>加急</option></select>
    `;
    const table = new HandleTable();
    const scanned = scanInteractive(document.body);
    const snap = buildSnapshot(scanned, table.refresh(scanned), {});
    expect(snap.elements[0]!.options).toEqual(['标准', '加急']);
  });

  it('omits undefined fields', () => {
    document.body.innerHTML = `<button>b</button>`;
    const table = new HandleTable();
    const scanned = scanInteractive(document.body);
    const snap = buildSnapshot(scanned, table.refresh(scanned), {});
    const el = snap.elements[0]!;
    expect(el.value).toBeUndefined();
    expect(el.options).toBeUndefined();
    expect(el.label).toBeUndefined();
  });

  it('handles empty page', () => {
    document.body.innerHTML = `<div>纯展示</div>`;
    const table = new HandleTable();
    const scanned = scanInteractive(document.body);
    const snap = buildSnapshot(scanned, table.refresh(scanned), {});
    expect(snap.elements).toEqual([]);
  });
});
