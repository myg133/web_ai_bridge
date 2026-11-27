/**
 * 极简 Markdown 渲染器。
 *
 * 为什么自己写而不引入 marked/markdown-it：
 *   - embed.js 要自包含且尽量小（当前 ~56KB，加一个库会翻倍）
 *   - 只需要「对话气泡」这一种场景的常见语法
 *   - 安全边界自己完全可控（不信任模型输出）
 *
 * 支持：标题、粗体/斜体、行内代码、代码块、链接、有序/无序列表、
 *       引用、分割线、换行。
 *
 * **安全原则**：所有文本先转义，再生成标签。绝不让模型输出变成 HTML。
 */

const ESCAPE_MAP: Record<string, string> = {
  '&': '&amp;',
  '<': '&lt;',
  '>': '&gt;',
  '"': '&quot;',
  "'": '&#39;',
};

/** escapeHtml 转义所有 HTML 特殊字符。 */
export function escapeHtml(s: string): string {
  return s.replace(/[&<>"']/g, (c) => ESCAPE_MAP[c] ?? c);
}

/**
 * 只允许安全协议的链接。
 *
 * javascript: / data: / vbscript: 都能执行脚本，必须挡掉。
 * 模型输出被投毒的场景下这是关键防线。
 */
function safeUrl(raw: string): string | null {
  const url = raw.trim();
  // 相对路径与锚点允许
  if (/^[/#?]/.test(url)) return url;
  // 只允许 http/https/mailto
  if (/^https?:/i.test(url) || /^mailto:/i.test(url)) return url;
  return null;
}

/** splitTableRow 把 "| a | b |" 切成 ["a", "b"]。 */
function splitTableRow(line: string): string[] {
  const t = line.trim().replace(/^\|/, '').replace(/\|$/, '');
  return t.split('|').map((c) => c.trim());
}

/** parseAlign 解析分隔行里的对齐标记。 */
function parseAlign(cell: string): string | null {
  const t = cell.trim();
  const left = t.startsWith(':');
  const right = t.endsWith(':');
  if (left && right) return 'center';
  if (right) return 'right';
  if (left) return 'left';
  return null;
}

/** renderInline 处理行内语法（输入必须是已转义的文本）。 */
function renderInline(escaped: string): string {
  let s = escaped;

  // 行内代码优先处理，避免内部内容被后续规则破坏。
  // 用占位符保护，最后还原。
  const codeSlots: string[] = [];
  s = s.replace(/`([^`]+)`/g, (_m, code: string) => {
    codeSlots.push(`<code>${code}</code>`);
    return `\u0000CODE${codeSlots.length - 1}\u0000`;
  });

  // 链接 [text](url) —— url 是已转义的，需要反转义后校验
  s = s.replace(/\[([^\]]+)\]\(([^)]+)\)/g, (_m, text: string, url: string) => {
    const decoded = url
      .replace(/&amp;/g, '&')
      .replace(/&quot;/g, '"')
      .replace(/&#39;/g, "'");
    const safe = safeUrl(decoded);
    if (!safe) return text; // 不安全：只显示文字
    const href = escapeHtml(safe);
    return `<a href="${href}" target="_blank" rel="noopener noreferrer">${text}</a>`;
  });

  // 粗体 / 斜体
  s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/(?<!\*)\*([^*\n]+)\*(?!\*)/g, '<em>$1</em>');
  s = s.replace(/__([^_]+)__/g, '<strong>$1</strong>');

  // 还原行内代码
  s = s.replace(/\u0000CODE(\d+)\u0000/g, (_m, i: string) => codeSlots[Number(i)] ?? '');

  return s;
}

/**
 * renderMarkdown 把 Markdown 文本渲染为安全 HTML。
 *
 * 注意：返回的是 HTML 字符串，调用方需用 innerHTML 写入。
 * 由于所有输入都经过 escapeHtml，标签都是本函数生成的，因此安全。
 */
export function renderMarkdown(src: string): string {
  if (!src) return '';

  const lines = src.replace(/\r\n/g, '\n').split('\n');
  const out: string[] = [];

  let inCode = false;
  let codeLang = '';
  let codeBuf: string[] = [];
  let listType: 'ul' | 'ol' | null = null;
  let inTable = false;
  let tableRows: string[][] = [];
  let tableAlign: (string | null)[] = [];
  let para: string[] = [];

  const flushTable = () => {
    if (!inTable || tableRows.length === 0) {
      inTable = false;
      tableRows = [];
      tableAlign = [];
      return;
    }
    const header = tableRows[0]!;
    const body = tableRows.slice(1);

    const alignAttr = (i: number) => {
      const a = tableAlign[i];
      return a ? ` style="text-align:${a}"` : '';
    };

    out.push('<table>');
    out.push('<thead><tr>');
    header.forEach((h, i) => {
      out.push(`<th${alignAttr(i)}>${renderInline(escapeHtml(h))}</th>`);
    });
    out.push('</tr></thead>');
    if (body.length > 0) {
      out.push('<tbody>');
      for (const row of body) {
        out.push('<tr>');
        // 列数对齐到表头，缺的补空、多的丢弃
        for (let i = 0; i < header.length; i++) {
          out.push(`<td${alignAttr(i)}>${renderInline(escapeHtml(row[i] ?? ''))}</td>`);
        }
        out.push('</tr>');
      }
      out.push('</tbody>');
    }
    out.push('</table>');

    inTable = false;
    tableRows = [];
    tableAlign = [];
  };

  const flushPara = () => {
    if (para.length === 0) return;
    out.push(`<p>${renderInline(escapeHtml(para.join('\n'))).replace(/\n/g, '<br>')}</p>`);
    para = [];
  };

  const closeList = () => {
    if (listType) {
      out.push(`</${listType}>`);
      listType = null;
    }
  };

  const openList = (type: 'ul' | 'ol') => {
    if (listType === type) return;
    closeList();
    out.push(`<${type}>`);
    listType = type;
  };

  for (let li = 0; li < lines.length; li++) {
    const line = lines[li]!;
    // 代码块边界
    const fence = line.match(/^\s*```(\w*)\s*$/);
    if (fence) {
      if (inCode) {
        const cls = codeLang ? ` class="language-${escapeHtml(codeLang)}"` : '';
        out.push(`<pre><code${cls}>${escapeHtml(codeBuf.join('\n'))}</code></pre>`);
        inCode = false;
        codeBuf = [];
        codeLang = '';
      } else {
        flushPara();
        closeList();
        inCode = true;
        codeLang = fence[1] ?? '';
      }
      continue;
    }
    if (inCode) {
      codeBuf.push(line);
      continue;
    }

    // 空行：结束段落
    if (line.trim() === '') {
      flushPara();
      closeList();
      continue;
    }

    // 标题
    const heading = line.match(/^(#{1,6})\s+(.*)$/);
    if (heading) {
      flushPara();
      closeList();
      const level = heading[1]!.length;
      out.push(`<h${level}>${renderInline(escapeHtml(heading[2]!))}</h${level}>`);
      continue;
    }

    // 分割线
    if (/^\s*([-*_])\s*(\1\s*){2,}$/.test(line)) {
      flushPara();
      closeList();
      out.push('<hr>');
      continue;
    }

    // 引用
    const quote = line.match(/^\s*>\s?(.*)$/);
    if (quote) {
      flushPara();
      closeList();
      out.push(`<blockquote>${renderInline(escapeHtml(quote[1]!))}</blockquote>`);
      continue;
    }

    // 表格。
    //
    // 判定顺序很重要：必须「先攒表头，遇到分隔行才确认是表格」。
    // 若先判断当前行的下一行是否为分隔行，会把分隔行本身也当表头行处理
    //（历史 bug：|---| 被渲染成 <th>---</th>）。
    const looksLikeRow = /^\s*\|.*\|\s*$/.test(line);
    const isSep = /^\s*\|[\s:|-]+\|\s*$/.test(line) && /-/.test(line);

    if (isSep) {
      // 分隔行：确认前面攒的那一行是表头
      if (inTable && tableRows.length === 1) {
        tableAlign = splitTableRow(line).map(parseAlign);
        continue;
      }
      // 没有表头就遇到分隔行：不是表格，当普通文本
      flushTable();
    }

    if (looksLikeRow && !inTable) {
      // 可能是表头：先暂存，看下一行是否分隔行
      const nextLine = lines[li + 1] ?? '';
      const nextIsSep = /^\s*\|[\s:|-]+\|\s*$/.test(nextLine) && /-/.test(nextLine);
      if (nextIsSep) {
        flushPara();
        closeList();
        inTable = true;
        tableRows = [splitTableRow(line)];
        continue; // 分隔行由下一次循环处理
      }
    }

    if (looksLikeRow && inTable) {
      tableRows.push(splitTableRow(line));
      continue;
    }

    if (inTable) {
      flushTable();
    }

    // 无序列表
    const ul = line.match(/^\s*[-*+]\s+(.*)$/);
    if (ul) {
      flushPara();
      openList('ul');
      out.push(`<li>${renderInline(escapeHtml(ul[1]!))}</li>`);
      continue;
    }

    // 有序列表
    const ol = line.match(/^\s*\d+[.)]\s+(.*)$/);
    if (ol) {
      flushPara();
      openList('ol');
      out.push(`<li>${renderInline(escapeHtml(ol[1]!))}</li>`);
      continue;
    }

    // 普通段落行
    closeList();
    para.push(line);
  }

  flushTable();

  // 收尾
  if (inCode && codeBuf.length > 0) {
    // 未闭合的代码块：仍然渲染，避免内容丢失
    out.push(`<pre><code>${escapeHtml(codeBuf.join('\n'))}</code></pre>`);
  }
  flushPara();
  closeList();

  return out.join('\n');
}
