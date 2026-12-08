import { describe, expect, it } from 'vitest';
import { devtoolsPlugin, injectSourceLocations } from '../src/vite-plugin';

describe('injectSourceLocations', () => {
  it('给 JSX 小写标签注入源码位置', () => {
    const code = `export const A = () => (
  <div className="card">
    <button>提交</button>
  </div>
);`;
    const out = injectSourceLocations(code, '/repo/src/A.tsx', 'data-aib-src');

    expect(out).toContain('data-aib-src="src/A.tsx:2"'); // <div className="card">
    expect(out).toContain('data-aib-src="src/A.tsx:3"'); // <button>
    // 第 4 行是 </div> 闭合标签，不应注入
    expect(out).not.toContain('data-aib-src="src/A.tsx:4"');
    expect(out).toContain('</div>');
  });

  it('不给大写组件注入（会变成 props，触发未知 prop 警告）', () => {
    const code = `const A = () => <Card title="x" />;`;
    const out = injectSourceLocations(code, '/repo/src/A.tsx', 'data-aib-src');
    // Card 是大写开头 → 不注入
    expect(out).not.toContain('<Card data-aib-src');
  });

  it('不重复注入已有属性', () => {
    const code = `<div data-aib-src="src/A.tsx:1">x</div>`;
    const out = injectSourceLocations(code, '/repo/src/A.tsx', 'data-aib-src');
    const count = (out.match(/data-aib-src=/g) ?? []).length;
    expect(count).toBe(1);
  });

  it('跳过 template / script / style 等块标签', () => {
    const code = `<template><div>x</div></template>`;
    const out = injectSourceLocations(code, '/repo/src/C.vue', 'data-aib-src');
    expect(out).not.toContain('<template data-aib-src');
    expect(out).toContain('<div data-aib-src'); // div 仍要注入
  });

  it('路径压成 src/ 相对形式（不暴露本机绝对路径）', () => {
    const code = `<div>a</div>`;
    const out = injectSourceLocations(code, 'C:/Users/dev/proj/src/App.tsx', 'data-aib-src');
    expect(out).toContain('src/App.tsx');
    expect(out).not.toContain('C:/Users/dev');
  });

  it('Vite 的 query 后缀被去掉', () => {
    const code = `<div>a</div>`;
    const out = injectSourceLocations(code, '/repo/src/App.tsx?v=123', 'data-aib-src');
    expect(out).toContain('src/App.tsx:1');
    expect(out).not.toContain('?v=123');
  });

  it('自闭合标签也能注入', () => {
    const code = `<img src="a.png" />`;
    const out = injectSourceLocations(code, '/repo/src/A.tsx', 'data-aib-src');
    expect(out).toContain('<img data-aib-src=');
  });

  it('多行文件的行号正确', () => {
    const code = `line1
line2
<div>target</div>
line4`;
    const out = injectSourceLocations(code, '/repo/src/A.tsx', 'data-aib-src');
    expect(out).toContain('src/A.tsx:3');
  });
});

describe('devtoolsPlugin', () => {
  it('apply = serve（生产构建完全不参与）', () => {
    const p = devtoolsPlugin();
    // 这是"生产自动关闭"的核心机制：插件只在 dev server 生效
    expect(p.apply).toBe('serve');
  });

  it('enforce = pre（在框架编译器之前注入）', () => {
    expect(devtoolsPlugin().enforce).toBe('pre');
  });

  it('跳过 node_modules 与虚拟模块', () => {
    const p = devtoolsPlugin();
    const transform = p.transform as (code: string, id: string) => unknown;

    expect(transform('<div>x</div>', '/repo/node_modules/lib/index.js')).toBeNull();
    expect(transform('<div>x</div>', '\0virtual:foo')).toBeNull();
  });

  it('跳过非目标扩展名', () => {
    const p = devtoolsPlugin();
    const transform = p.transform as (code: string, id: string) => unknown;
    expect(transform('<div>x</div>', '/repo/src/a.css')).toBeNull();
  });

  it('无标签可注入时返回 null（不产生空 sourcemap）', () => {
    const p = devtoolsPlugin();
    const transform = p.transform as (code: string, id: string) => unknown;
    expect(transform('export const x = 1;', '/repo/src/a.ts')).toBeNull();
  });

  it('可自定义属性名与匹配范围', () => {
    const p = devtoolsPlugin({ attribute: 'data-loc', include: /\.jsx$/ });
    const transform = p.transform as (code: string, id: string) => { code: string } | null;

    const r = transform('<div>x</div>', '/repo/src/a.jsx');
    expect(r?.code).toContain('data-loc=');

    // 非 .jsx 被排除
    expect(transform('<div>x</div>', '/repo/src/a.tsx')).toBeNull();
  });
});
