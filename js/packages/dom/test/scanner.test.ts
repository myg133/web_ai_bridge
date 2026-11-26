import { describe, expect, it } from 'vitest';
import { scanInteractive } from '../src/scanner';

function setup(html: string): HTMLElement {
  document.body.innerHTML = html;
  return document.body;
}

describe('scanInteractive', () => {
  it('finds inputs with associated labels', () => {
    const root = setup(`
      <label for="sku">SKU</label>
      <input id="sku" type="text" value="A-102" />
    `);
    const els = scanInteractive(root);
    expect(els).toHaveLength(1);
    expect(els[0]!.tag).toBe('input');
    expect(els[0]!.label).toBe('SKU');
    expect(els[0]!.value).toBe('A-102');
  });

  it('finds buttons by text', () => {
    const root = setup(`<button>提交订单</button>`);
    const els = scanInteractive(root);
    expect(els).toHaveLength(1);
    expect(els[0]!.text).toBe('提交订单');
    expect(els[0]!.role).toBe('button');
  });

  it('finds selects and reports options', () => {
    const root = setup(`
      <label for="ship">配送方式</label>
      <select id="ship">
        <option value="std">标准</option>
        <option value="exp" selected>加急</option>
      </select>
    `);
    const els = scanInteractive(root);
    expect(els[0]!.options).toEqual(['标准', '加急']);
    expect(els[0]!.value).toBe('加急');
  });

  it('skips hidden elements', () => {
    const root = setup(`<button style="display:none">隐藏</button>`);
    expect(scanInteractive(root)).toHaveLength(0);
  });

  it('skips disabled-by-attribute elements but keeps them visible', () => {
    const root = setup(`<button disabled>禁用</button>`);
    const els = scanInteractive(root);
    expect(els).toHaveLength(1);
    expect(els[0]!.enabled).toBe(false);
  });

  it('skips elements marked data-ai-block', () => {
    const root = setup(`<button data-ai-block>危险操作</button>`);
    expect(scanInteractive(root)).toHaveLength(0);
  });

  it('skips password inputs', () => {
    const root = setup(`<input type="password" />`);
    expect(scanInteractive(root)).toHaveLength(0);
  });

  it('uses aria-label when no visible label exists', () => {
    const root = setup(`<button aria-label="关闭对话框">×</button>`);
    const els = scanInteractive(root);
    expect(els[0]!.label).toBe('关闭对话框');
  });

  it('respects maxElements', () => {
    const many = Array.from({ length: 10 }, (_, i) => `<button>b${i}</button>`).join('');
    const root = setup(many);
    expect(scanInteractive(root, { maxElements: 3 })).toHaveLength(3);
  });
});

describe('scanInteractive 隐藏祖先', () => {
  it('跳过隐藏容器内的元素', () => {
    document.body.innerHTML = `<div style="display:none"><button>隐藏</button></div>`;
    expect(scanInteractive(document.body)).toHaveLength(0);
  });

  it('跳过 visibility:hidden 祖先内的元素', () => {
    document.body.innerHTML = `<div style="visibility:hidden"><button>隐藏</button></div>`;
    expect(scanInteractive(document.body)).toHaveLength(0);
  });

  it('跳过 opacity:0 祖先内的元素', () => {
    document.body.innerHTML = `<div style="opacity:0"><button>隐藏</button></div>`;
    expect(scanInteractive(document.body)).toHaveLength(0);
  });

  it('跳过 hidden 属性祖先内的元素', () => {
    document.body.innerHTML = `<div hidden><button>隐藏</button></div>`;
    expect(scanInteractive(document.body)).toHaveLength(0);
  });

  it('跳过 aria-hidden 祖先内的元素', () => {
    document.body.innerHTML = `<div aria-hidden="true"><button>隐藏</button></div>`;
    expect(scanInteractive(document.body)).toHaveLength(0);
  });

  it('深层嵌套隐藏也跳过', () => {
    document.body.innerHTML = `<div style="display:none"><section><div><button>深隐藏</button></div></section></div>`;
    expect(scanInteractive(document.body)).toHaveLength(0);
  });

  it('可见祖先内的元素仍然保留', () => {
    document.body.innerHTML = `<div><section><button>可见</button></section></div>`;
    expect(scanInteractive(document.body)).toHaveLength(1);
  });
});
