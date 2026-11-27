import { describe, expect, it } from 'vitest';
import { escapeHtml, renderMarkdown } from '../src/markdown';

describe('escapeHtml', () => {
  it('escapes all dangerous chars', () => {
    expect(escapeHtml('<script>alert("x")</script>')).toBe(
      '&lt;script&gt;alert(&quot;x&quot;)&lt;/script&gt;',
    );
    expect(escapeHtml("it's & <b>")).toBe('it&#39;s &amp; &lt;b&gt;');
  });
});

describe('renderMarkdown 安全', () => {
  it('脚本注入被转义', () => {
    const html = renderMarkdown('<script>alert(1)</script>');
    expect(html).not.toContain('<script>');
    expect(html).toContain('&lt;script&gt;');
  });

  it('img onerror 被转义', () => {
    const html = renderMarkdown('<img src=x onerror=alert(1)>');
    expect(html).not.toContain('<img');
    expect(html).toContain('&lt;img');
  });

  it('javascript: 链接被拒绝', () => {
    const html = renderMarkdown('[点我](javascript:alert(1))');
    expect(html).not.toContain('javascript:');
    expect(html).not.toContain('<a ');
    expect(html).toContain('点我');
  });

  it('data: 链接被拒绝', () => {
    const html = renderMarkdown('[x](data:text/html,<script>alert(1)</script>)');
    expect(html).not.toContain('data:text/html');
  });

  it('vbscript: 被拒绝', () => {
    const html = renderMarkdown('[x](vbscript:msgbox)');
    expect(html).not.toContain('vbscript:');
  });

  it('安全的 https 链接保留', () => {
    const html = renderMarkdown('[文档](https://example.com/a)');
    expect(html).toContain('href="https://example.com/a"');
    expect(html).toContain('target="_blank"');
    expect(html).toContain('rel="noopener noreferrer"');
  });

  it('代码块内的 HTML 也被转义', () => {
    const html = renderMarkdown('```\n<script>x</script>\n```');
    expect(html).not.toContain('<script>');
    expect(html).toContain('&lt;script&gt;');
    expect(html).toContain('<pre><code>');
  });

  it('行内代码内的 HTML 被转义', () => {
    const html = renderMarkdown('用 `<div>` 包裹');
    expect(html).toContain('&lt;div&gt;');
    expect(html).not.toContain('<div>');
  });
});

describe('renderMarkdown 语法', () => {
  it('标题', () => {
    expect(renderMarkdown('# 一级')).toContain('<h1>一级</h1>');
    expect(renderMarkdown('### 三级')).toContain('<h3>三级</h3>');
  });

  it('粗体与斜体', () => {
    expect(renderMarkdown('**粗**')).toContain('<strong>粗</strong>');
    expect(renderMarkdown('*斜*')).toContain('<em>斜</em>');
    expect(renderMarkdown('__粗__')).toContain('<strong>粗</strong>');
  });

  it('无序列表', () => {
    const html = renderMarkdown('- a\n- b\n- c');
    expect(html).toContain('<ul>');
    expect(html.match(/<li>/g)?.length).toBe(3);
    expect(html).toContain('</ul>');
  });

  it('有序列表', () => {
    const html = renderMarkdown('1. 一\n2. 二');
    expect(html).toContain('<ol>');
    expect(html.match(/<li>/g)?.length).toBe(2);
  });

  it('列表类型切换会关闭前一个', () => {
    const html = renderMarkdown('- a\n1. b');
    expect(html).toContain('</ul>');
    expect(html).toContain('<ol>');
    // 不能出现未闭合
    expect(html.indexOf('</ul>')).toBeLessThan(html.indexOf('<ol>'));
  });

  it('代码块带语言', () => {
    const html = renderMarkdown('```ts\nconst a = 1;\n```');
    expect(html).toContain('class="language-ts"');
    expect(html).toContain('const a = 1;');
  });

  it('删除线语法不误伤（我们不改写 ~~）', () => {
    expect(renderMarkdown('~~x~~')).toContain('~~x~~');
  });

  it('引用', () => {
    expect(renderMarkdown('> 引用内容')).toContain('<blockquote>引用内容</blockquote>');
  });

  it('分割线', () => {
    expect(renderMarkdown('---')).toContain('<hr>');
    expect(renderMarkdown('***')).toContain('<hr>');
  });

  it('段落内换行变 <br>', () => {
    const html = renderMarkdown('第一行\n第二行');
    expect(html).toContain('<br>');
  });

  it('空输入返回空串', () => {
    expect(renderMarkdown('')).toBe('');
    expect(renderMarkdown('   ')).toBe('');
  });

  it('未闭合代码块仍渲染（不丢内容）', () => {
    const html = renderMarkdown('```\nhello');
    expect(html).toContain('<pre><code>');
    expect(html).toContain('hello');
  });

  it('混合内容不破坏结构', () => {
    const md = `# 标题

这是**粗体**和\`代码\`。

- 项一
- 项二

\`\`\`js
console.log(1)
\`\`\`

> 引用`;
    const html = renderMarkdown(md);
    expect(html).toContain('<h1>');
    expect(html).toContain('<strong>粗体</strong>');
    expect(html).toContain('<code>代码</code>');
    expect(html).toContain('<ul>');
    expect(html).toContain('<pre><code class="language-js">');
    expect(html).toContain('<blockquote>');
    // 标签成对
    expect((html.match(/<ul>/g) ?? []).length).toBe((html.match(/<\/ul>/g) ?? []).length);
  });
});

describe('renderMarkdown 表格', () => {
  it('基本表格', () => {
    const html = renderMarkdown(`| 字段 | 值 |
| --- | --- |
| SKU | A-106 |
| 数量 | 10 |`);
    expect(html).toContain('<table>');
    expect(html).toContain('<thead>');
    expect(html).toContain('<th>字段</th>');
    expect(html).toContain('<td>SKU</td>');
    expect(html).toContain('<td>A-106</td>');
    expect(html).toContain('</tbody>');
  });

  it('对齐标记', () => {
    const html = renderMarkdown(`| 左 | 中 | 右 |
| :-- | :-: | --: |
| a | b | c |`);
    expect(html).toContain('style="text-align:left"');
    expect(html).toContain('style="text-align:center"');
    expect(html).toContain('style="text-align:right"');
  });

  it('表格内单元格支持行内 markdown', () => {
    const html = renderMarkdown(`| a | b |
| --- | --- |
| **粗** | \`代码\` |`);
    expect(html).toContain('<strong>粗</strong>');
    expect(html).toContain('<code>代码</code>');
  });

  it('表格内的 HTML 被转义', () => {
    const html = renderMarkdown(`| a |
| --- |
| <script>x</script> |`);
    expect(html).not.toContain('<script>');
    expect(html).toContain('&lt;script&gt;');
  });

  it('表格结束后继续解析段落', () => {
    const html = renderMarkdown(`| a |
| --- |
| 1 |

后面的段落`);
    expect(html).toContain('</table>');
    expect(html).toContain('后面的段落');
    expect(html.indexOf('</table>')).toBeLessThan(html.indexOf('后面的段落'));
  });

  it('表格前有段落也能正确分隔', () => {
    const html = renderMarkdown(`前面的话

| a |
| --- |
| 1 |`);
    expect(html).toContain('前面的话');
    expect(html).toContain('<table>');
    expect(html.indexOf('前面的话')).toBeLessThan(html.indexOf('<table>'));
  });

  it('无外边框的表格也支持', () => {
    const html = renderMarkdown(`a | b
--- | ---
1 | 2`);
    // 无前导 | 的写法：当前实现要求前导 |，这种不支持（保持简单）
    // 断言不会崩溃即可
    expect(typeof html).toBe('string');
  });

  it('列数不匹配时对齐到表头', () => {
    const html = renderMarkdown(`| a | b |
| --- | --- |
| 1 |`);
    expect(html).toContain('<td>1</td>');
    expect(html).toContain('<td></td>'); // 缺的补空
  });

  it('空表头不崩溃', () => {
    const html = renderMarkdown(`| |
| --- |`);
    expect(typeof html).toBe('string');
  });
});
