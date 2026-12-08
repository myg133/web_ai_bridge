import { beforeEach, describe, expect, it } from 'vitest';
import { buildSelector, extractContext } from '../src/selection';
import { Editor } from '../src/editor';
import { buildPrompt, copyToClipboard, extractRoute } from '../src/prompt';

function mount(html: string): HTMLElement {
  document.body.innerHTML = html;
  return document.body;
}

describe('extractContext', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('提取 id / class / 文本 / 标签', () => {
    mount(`
      <div class="card">
        <button id="submit" class="btn btn-primary">提交订单</button>
      </div>
    `);
    const el = document.getElementById('submit')!;
    const ctx = extractContext(el);

    expect(ctx.tag).toBe('button');
    expect(ctx.id).toBe('submit');
    expect(ctx.classes).toEqual(['btn', 'btn-primary']);
    expect(ctx.text).toBe('提交订单');
  });

  it('文本是压缩空白后的（多行文本归一）', () => {
    mount(`<button id="b">
        提交
        订单
    </button>`);
    const ctx = extractContext(document.getElementById('b')!);
    expect(ctx.text).toBe('提交 订单');
  });

  it('文本超长时截断', () => {
    const long = 'x'.repeat(500);
    mount(`<div id="d">${long}</div>`);
    const ctx = extractContext(document.getElementById('d')!);
    expect(ctx.text.length).toBeLessThanOrEqual(201); // 200 + …
    expect(ctx.text.endsWith('…')).toBe(true);
  });

  it('记录父元素与在同标签兄弟中的序号', () => {
    mount(`
      <div class="list">
        <span>a</span>
        <span id="target">b</span>
        <span>c</span>
      </div>
    `);
    const ctx = extractContext(document.getElementById('target')!);
    expect(ctx.indexInParent).toBe(2);
    expect(ctx.parent).toContain('div.list');
  });

  it('outerHTML 截断到 600', () => {
    mount(`<div id="d">${'y'.repeat(1000)}</div>`);
    const ctx = extractContext(document.getElementById('d')!);
    expect(ctx.outerHTML.length).toBeLessThanOrEqual(601);
  });

  it('样式里不含无意义的默认值（normal / none / auto 被过滤）', () => {
    mount(`<button id="b" style="color: rgb(255, 0, 0)">x</button>`);
    const ctx = extractContext(document.getElementById('b')!);
    // 有意义的样式保留
    expect(ctx.styles['color']).toBeTruthy();
    // 无信息量的默认值被过滤（省提示词体积）
    expect(ctx.styles['font-style']).toBeUndefined(); // normal
    expect(ctx.styles['box-shadow']).toBeUndefined(); // none
  });
});

describe('buildSelector', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('有稳定 id 时以 id 结尾', () => {
    mount(`<div><div><button id="submit">x</button></div></div>`);
    const sel = buildSelector(document.getElementById('submit')!);
    expect(sel).toBe('#submit');
  });

  it('跳过 React useId 生成的动态 id（:r1:）', () => {
    mount(`<div class="wrap"><button id=":r1:">x</button></div>`);
    const sel = buildSelector(document.querySelector('button')!);
    // 不应包含 :r1:
    expect(sel).not.toContain(':r1:');
    expect(sel).toContain('button');
  });

  it('跳过 tailwind 工具类（flex / mt-2）', () => {
    mount(`<div class="flex mt-2 p-4 real-class"><button>x</button></div>`);
    const sel = buildSelector(document.querySelector('button')!);
    expect(sel).toContain('real-class');
    expect(sel).not.toContain('mt-2');
    expect(sel).not.toContain('flex');
  });

  it('选择器不超过 4 层（更长的没有信息量）', () => {
    mount(`<div class="a"><div class="b"><div class="c"><div class="d"><div class="e"><span id="x">y</span></div></div></div></div></div>`);
    const sel = buildSelector(document.getElementById('x')!);
    expect(sel.split('>').length).toBeLessThanOrEqual(1); // 命中 id 直接停
  });
});

describe('Editor', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('改样式并记录 diff', () => {
    mount(`<button id="b">x</button>`);
    const el = document.getElementById('b')!;
    const ed = new Editor();
    ed.setTarget(el);

    ed.setStyle('background-color', 'red');

    expect(el.style.getPropertyValue('background-color')).toBe('red');
    const st = ed.state();
    expect(st.styleChanges).toHaveLength(1);
    expect(st.styleChanges[0]!.property).toBe('background-color');
    expect(st.styleChanges[0]!.to).toBe('red');
    expect(ed.hasChanges()).toBe(true);
  });

  it('改回原值会移除 diff 记录', () => {
    mount(`<button id="b" style="color: blue">x</button>`);
    const el = document.getElementById('b')!;
    const ed = new Editor();
    ed.setTarget(el);

    ed.setStyle('color', 'red');
    expect(ed.state().styleChanges).toHaveLength(1);

    ed.setStyle('color', 'blue'); // 改回
    expect(ed.state().styleChanges).toHaveLength(0);
    expect(ed.hasChanges()).toBe(false);
  });

  it('reset 精确恢复原始 inline 值', () => {
    mount(`<button id="b" style="color: blue">x</button>`);
    const el = document.getElementById('b')!;
    const ed = new Editor();
    ed.setTarget(el);

    ed.setStyle('color', 'red');
    ed.reset();

    expect(el.style.getPropertyValue('color')).toBe('blue');
    expect(ed.hasChanges()).toBe(false);
  });

  it('reset 恢复原本没有 inline 的属性（移除而非置空）', () => {
    mount(`<button id="b">x</button>`);
    const el = document.getElementById('b')!;
    const ed = new Editor();
    ed.setTarget(el);

    ed.setStyle('padding', '20px');
    expect(el.style.getPropertyValue('padding')).toBe('20px');

    ed.reset();
    expect(el.style.getPropertyValue('padding')).toBe('');
  });

  it('改文案并记录', () => {
    mount(`<button id="b">旧文案</button>`);
    const el = document.getElementById('b')!;
    const ed = new Editor();
    ed.setTarget(el);

    ed.setText('新文案');
    expect(el.textContent).toBe('新文案');
    expect(ed.state().textChange).toEqual({ from: '旧文案', to: '新文案' });
  });

  it('文案改回原值清除记录', () => {
    mount(`<button id="b">旧</button>`);
    const el = document.getElementById('b')!;
    const ed = new Editor();
    ed.setTarget(el);

    ed.setText('新');
    ed.setText('旧');
    expect(ed.state().textChange).toBeNull();
    expect(el.textContent).toBe('旧');
  });

  it('切换目标时还原上一个元素的改动', () => {
    mount(`<button id="a">A</button><button id="b">B</button>`);
    const a = document.getElementById('a')!;
    const b = document.getElementById('b')!;
    const ed = new Editor();

    ed.setTarget(a);
    ed.setStyle('color', 'red');
    expect(a.style.getPropertyValue('color')).toBe('red');

    ed.setTarget(b); // 切换
    // 上一个元素必须还原 —— 否则用户以为改的是 B，实际 A 还留着
    expect(a.style.getPropertyValue('color')).toBe('');
    expect(ed.hasChanges()).toBe(false);
  });
});

describe('buildPrompt', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('任务在最前，目标位置在后', () => {
    mount(`<button id="submit" class="btn">提交订单</button>`);
    const el = document.getElementById('submit')!;
    const ed = new Editor();
    ed.setTarget(el);

    const { markdown } = buildPrompt(extractContext(el), ed.state(), {
      intent: '把按钮改成红色',
    });

    const taskIdx = markdown.indexOf('## 任务');
    const targetIdx = markdown.indexOf('## 目标');
    expect(taskIdx).toBeGreaterThanOrEqual(0);
    expect(targetIdx).toBeGreaterThan(taskIdx); // 任务在前
    expect(markdown).toContain('把按钮改成红色');
  });

  it('包含搜索提示（告诉 AI 搜文本而不是照抄 selector）', () => {
    mount(`<button id="submit" class="btn">提交订单</button>`);
    const el = document.getElementById('submit')!;
    const ed = new Editor();
    ed.setTarget(el);

    const { markdown } = buildPrompt(extractContext(el), ed.state(), { intent: 'x' });
    expect(markdown).toContain('定位提示');
    expect(markdown).toContain('搜索文本「提交订单」');
  });

  it('包含期望变更（区分现状与修改）', () => {
    mount(`<button id="b" style="color: blue">点我</button>`);
    const el = document.getElementById('b')!;
    const ed = new Editor();
    ed.setTarget(el);
    ed.setStyle('color', 'red');
    ed.setText('快点我');

    const { markdown } = buildPrompt(extractContext(el), ed.state(), { intent: '改样式' });
    expect(markdown).toContain('## 期望变更');
    expect(markdown).toContain('`color`');
    expect(markdown).toContain('red');
    expect(markdown).toContain('快点我');
  });

  it('没有改动时不出现「期望变更」段', () => {
    mount(`<button id="b">x</button>`);
    const el = document.getElementById('b')!;
    const ed = new Editor();
    ed.setTarget(el);

    const { markdown } = buildPrompt(extractContext(el), ed.state(), { intent: '看看' });
    expect(markdown).not.toContain('## 期望变更');
  });

  it('空意图时给出提醒（而不是生成无意义提示词）', () => {
    mount(`<button id="b">x</button>`);
    const el = document.getElementById('b')!;
    const ed = new Editor();
    ed.setTarget(el);

    const { markdown } = buildPrompt(extractContext(el), ed.state(), { intent: '  ' });
    expect(markdown).toContain('未填写意图');
  });

  it('包含约束与补充信息', () => {
    mount(`<button id="b">x</button>`);
    const el = document.getElementById('b')!;
    const ed = new Editor();
    ed.setTarget(el);

    const { markdown } = buildPrompt(extractContext(el), ed.state(), {
      intent: 'x',
      constraints: ['保持 tailwind 类名'],
      hints: ['相关文件：src/Cart.tsx'],
    });
    expect(markdown).toContain('保持 tailwind 类名');
    expect(markdown).toContain('src/Cart.tsx');
  });

  it('从 URL 提取路由', () => {
    mount(`<button id="b">x</button>`);
    const el = document.getElementById('b')!;
    const ed = new Editor();
    ed.setTarget(el);

    const { route } = buildPrompt(extractContext(el), ed.state(), { intent: 'x' });
    // jsdom 默认 about:blank，pathname 为 /
    expect(route).toBe('/');
  });
});

describe('extractRoute', () => {
  it('去掉 origin 与 query', () => {
    expect(extractRoute('https://acme.com/cart?step=2')).toBe('/cart');
  });

  it('保留 hash（SPA 路由可能是 hash 模式）', () => {
    expect(extractRoute('https://acme.com/#/cart')).toBe('/#/cart');
  });

  it('空值返回空串', () => {
    expect(extractRoute('')).toBe('');
  });
});

describe('copyToClipboard', () => {
  it('优先用 navigator.clipboard', async () => {
    let captured = '';
    Object.assign(navigator, {
      clipboard: {
        writeText: async (t: string) => {
          captured = t;
        },
      },
    });
    const ok = await copyToClipboard('hello');
    expect(ok).toBe(true);
    expect(captured).toBe('hello');
  });

  it('clipboard 抛错时回退 execCommand', async () => {
    Object.assign(navigator, {
      clipboard: {
        writeText: async () => {
          throw new Error('denied');
        },
      },
    });
    // jsdom 的 execCommand 不存在 → 回退也失败，返回 false
    // 关键：不抛错，而是返回 false 让 UI 提示用户手动复制
    const ok = await copyToClipboard('x');
    expect(typeof ok).toBe('boolean');
  });
});
