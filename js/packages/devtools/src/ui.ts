/**
 * Devtools 的 UI：选中高亮 + 属性面板。
 *
 * # 隔离方式
 *
 * 用 Shadow DOM —— 与 embed 浮层一致。理由：devtools 要塞进任意项目，
 * 宿主页面的 CSS 可能把面板样式弄坏（`* { box-sizing }`、
 * `button { all: unset }` 这类全局规则很常见）。
 *
 * 但**高亮遮罩不能**放进 shadow：它需要跟随页面元素定位，
 * 且要能盖住页面内容，必须直接挂在 body 下（用 fixed 定位）。
 *
 * # 交互模型
 *
 * 激活后：
 *   - 鼠标悬停 → 蓝色虚线框 + 标签
 *   - 点击 → 选中，打开面板
 *   - Esc → 退出选中 / 关闭面板
 *   - 面板里的「选取父级」→ 选中 parentElement（选中子元素时很常用）
 */

import type { ElementContext } from './selection';
import { extractContext } from './selection';
import type { Editor, StyleChange } from './editor';
import { buildPrompt, copyToClipboard } from './prompt';
import type { PromptOptions } from './prompt';

/** 可编辑的样式项定义。 */
interface StyleField {
  key: string;
  label: string;
  /** 用哪种输入控件。 */
  kind: 'color' | 'length' | 'text' | 'select';
  options?: string[];
}

/**
 * 常用样式字段。
 *
 * 只放**改了就有效果、且不会破坏布局**的属性。刻意不含
 * display / position / flex 相关 —— 那些改了容易把页面搞乱，
 * 而且 AI 也很难从"我把 display 改成 grid"推断出源码该怎么改。
 */
const STYLE_FIELDS: StyleField[] = [
  { key: 'color', label: '文字颜色', kind: 'color' },
  { key: 'background-color', label: '背景色', kind: 'color' },
  { key: 'font-size', label: '字号', kind: 'length' },
  { key: 'font-weight', label: '字重', kind: 'select', options: ['400', '500', '600', '700'] },
  { key: 'padding', label: '内边距', kind: 'length' },
  { key: 'margin', label: '外边距', kind: 'length' },
  { key: 'border-radius', label: '圆角', kind: 'length' },
  { key: 'border', label: '边框', kind: 'text' },
  { key: 'box-shadow', label: '阴影', kind: 'text' },
  { key: 'width', label: '宽度', kind: 'length' },
  { key: 'height', label: '高度', kind: 'length' },
  { key: 'text-align', label: '对齐', kind: 'select', options: ['left', 'center', 'right'] },
];

const HOST_ID = 'aib-devtools-host';
const HL_ID = 'aib-devtools-highlight';

/** 面板回调。 */
export interface PanelCallbacks {
  /** 选中父元素。 */
  onSelectParent(): void;
  /** 退出 devtools。 */
  onExit(): void;
}

/** Devtools UI。 */
export interface DevtoolsUI {
  /** 显示悬停高亮。 */
  showHover(el: HTMLElement): void;
  /** 隐藏悬停高亮。 */
  hideHover(): void;
  /** 打开面板编辑指定元素。 */
  openPanel(el: HTMLElement): void;
  /** 关闭面板。 */
  closePanel(): void;
  /** 刷新面板显示（元素被改动后调用）。 */
  refresh(): void;
  /** 显示一条临时提示（如「已复制」）。 */
  toast(msg: string): void;
  /** 销毁全部 DOM 与监听。 */
  destroy(): void;
  /** 当前是否打开面板。 */
  isPanelOpen(): boolean;
}

/**
 * 创建 devtools UI。
 *
 * 面板固定在右侧，高亮层用 fixed 定位跟随元素。
 */
export function createUI(
  doc: Document,
  editor: Editor,
  callbacks: PanelCallbacks,
): DevtoolsUI {
  // ---- 高亮层（直接挂 body，不进 shadow）----
  const hl = doc.createElement('div');
  hl.id = HL_ID;
  hl.style.cssText = [
    'position:fixed', 'pointer-events:none', 'z-index:2147483646',
    'border:2px dashed #3b82f6', 'background:rgba(59,130,246,.08)',
    'transition:all .06s ease-out', 'display:none', 'box-sizing:border-box',
    'border-radius:2px',
  ].join(';');

  const hlLabel = doc.createElement('div');
  hlLabel.style.cssText = [
    'position:absolute', 'top:-22px', 'left:-2px',
    'background:#3b82f6', 'color:#fff', 'font:11px/1.6 ui-monospace,monospace',
    'padding:0 6px', 'border-radius:3px 3px 0 0', 'white-space:nowrap',
  ].join(';');
  hl.appendChild(hlLabel);
  doc.body.appendChild(hl);

  // ---- 面板（Shadow DOM 隔离）----
  const old = doc.getElementById(HOST_ID);
  if (old) old.remove();
  const host = doc.createElement('div');
  host.id = HOST_ID;
  host.style.cssText = 'position:fixed;inset:0;pointer-events:none;z-index:2147483647;';
  const shadow = host.attachShadow({ mode: 'open' });

  const style = doc.createElement('style');
  style.textContent = PANEL_CSS;
  shadow.appendChild(style);

  const panel = doc.createElement('div');
  panel.className = 'panel';
  shadow.appendChild(panel);

  const toastEl = doc.createElement('div');
  toastEl.className = 'toast';
  shadow.appendChild(toastEl);

  doc.body.appendChild(host);

  let current: HTMLElement | null = null;
  let toastTimer: ReturnType<typeof setTimeout> | null = null;

  // ---- 高亮定位 ----
  function placeHighlight(el: HTMLElement): void {
    const r = el.getBoundingClientRect();
    hl.style.display = 'block';
    hl.style.left = r.left + 'px';
    hl.style.top = r.top + 'px';
    hl.style.width = r.width + 'px';
    hl.style.height = r.height + 'px';
    const ctx = describeForLabel(el);
    hlLabel.textContent = ctx;
  }

  function describeForLabel(el: HTMLElement): string {
    let s = el.tagName.toLowerCase();
    const id = el.getAttribute('id');
    if (id) s += '#' + id;
    const cls = Array.from(el.classList).slice(0, 2);
    if (cls.length) s += '.' + cls.join('.');
    const r = el.getBoundingClientRect();
    s += `  ${Math.round(r.width)}×${Math.round(r.height)}`;
    return s;
  }

  // ---- 面板渲染 ----
  function renderPanel(): void {
    const el = current;
    if (!el) {
      panel.innerHTML = '';
      return;
    }
    const ctx = extractContext(el);
    const st = editor.state();
    const ctxMap = new Map(Object.entries(ctx.styles));

    panel.innerHTML = '';

    // 头部
    const head = doc.createElement('div');
    head.className = 'head';
    head.innerHTML = `
      <span class="title">选中元素</span>
      <button class="icon" data-act="exit" title="退出 (Esc)">✕</button>
    `;
    panel.appendChild(head);

    // 元素信息
    const meta = doc.createElement('div');
    meta.className = 'meta';
    meta.textContent = `<${ctx.tag}${ctx.id ? '#' + ctx.id : ''}>「${truncate(ctx.text, 40)}」`;
    panel.appendChild(meta);

    // 工具行
    const tools = doc.createElement('div');
    tools.className = 'tools';
    const parentBtn = doc.createElement('button');
    parentBtn.className = 'btn';
    parentBtn.textContent = '选父级';
    parentBtn.dataset.act = 'parent';
    tools.appendChild(parentBtn);

    const resetBtn = doc.createElement('button');
    resetBtn.className = 'btn';
    resetBtn.textContent = '重置改动';
    resetBtn.dataset.act = 'reset';
    resetBtn.disabled = !editor.hasChanges();
    tools.appendChild(resetBtn);
    panel.appendChild(tools);

    // 文案编辑
    const textGroup = doc.createElement('div');
    textGroup.className = 'group';
    textGroup.innerHTML = '<div class="gt">文案</div>';
    const textInput = doc.createElement('textarea');
    textInput.className = 'input textarea';
    textInput.value = st.textChange ? st.textChange.to : (el.textContent ?? '');
    textInput.rows = 2;
    textInput.dataset.field = '__text__';
    textGroup.appendChild(textInput);
    panel.appendChild(textGroup);

    // 样式字段
    const styleGroup = doc.createElement('div');
    styleGroup.className = 'group';
    styleGroup.innerHTML = '<div class="gt">样式</div>';

    for (const f of STYLE_FIELDS) {
      const change = st.styleChanges.find((c) => c.property === f.key);
      const current = change ? change.to : (ctxMap.get(f.key) ?? '');
      const row = doc.createElement('div');
      row.className = 'row';

      const label = doc.createElement('label');
      label.className = 'lbl';
      label.textContent = f.label;
      row.appendChild(label);

      let input: HTMLInputElement | HTMLSelectElement;
      if (f.kind === 'select') {
        const sel = doc.createElement('select');
        sel.className = 'input';
        const empty = doc.createElement('option');
        empty.value = '';
        empty.textContent = '（默认）';
        sel.appendChild(empty);
        for (const opt of f.options ?? []) {
          const o = doc.createElement('option');
          o.value = opt;
          o.textContent = opt;
          sel.appendChild(o);
        }
        sel.value = current;
        input = sel;
      } else {
        const inp = doc.createElement('input');
        inp.className = 'input';
        inp.type = f.kind === 'color' ? 'color' : 'text';
        if (f.kind === 'color') {
          inp.value = toHexColor(current) || '#000000';
        } else {
          inp.value = current;
          inp.placeholder = '如 12px';
        }
        input = inp;
      }
      input.dataset.field = f.key;
      row.appendChild(input);

      if (change) {
        const dot = doc.createElement('span');
        dot.className = 'dot';
        dot.title = `原值：${change.from || '(默认)'}`;
        row.appendChild(dot);
      }
      styleGroup.appendChild(row);
    }
    panel.appendChild(styleGroup);

    // 提示词区
    const promptGroup = doc.createElement('div');
    promptGroup.className = 'group';
    promptGroup.innerHTML = '<div class="gt">生成提示词</div>';
    const intentInput = doc.createElement('textarea');
    intentInput.className = 'input textarea';
    intentInput.rows = 3;
    intentInput.placeholder = '描述你想要的修改，如：把按钮改成警告色并加圆角';
    intentInput.dataset.field = '__intent__';
    promptGroup.appendChild(intentInput);

    const actions = doc.createElement('div');
    actions.className = 'tools';
    const previewBtn = doc.createElement('button');
    previewBtn.className = 'btn';
    previewBtn.textContent = '预览';
    previewBtn.dataset.act = 'preview';
    actions.appendChild(previewBtn);

    const copyBtn = doc.createElement('button');
    copyBtn.className = 'btn primary';
    copyBtn.textContent = '复制提示词';
    copyBtn.dataset.act = 'copy';
    actions.appendChild(copyBtn);
    promptGroup.appendChild(actions);
    panel.appendChild(promptGroup);

    // 预览区（默认折叠）
    const preview = doc.createElement('pre');
    preview.className = 'preview';
    preview.style.display = 'none';
    panel.appendChild(preview);

    // ---- 事件绑定（事件委托，避免每次渲染重复绑定）----
    panel.onclick = (ev) => {
      const target = ev.target as HTMLElement;
      const act = target.dataset?.act;
      if (!act) return;

      if (act === 'exit') {
        callbacks.onExit();
      } else if (act === 'parent') {
        callbacks.onSelectParent();
      } else if (act === 'reset') {
        editor.reset();
        refresh();
      } else if (act === 'preview' || act === 'copy') {
        const intent = (panel.querySelector('[data-field="__intent__"]') as HTMLTextAreaElement | null)?.value ?? '';
        const result = buildPrompt(extractContext(el), editor.state(), { intent });
        if (act === 'preview') {
          preview.style.display = preview.style.display === 'none' ? 'block' : 'none';
          preview.textContent = result.markdown;
        } else {
          void copyToClipboard(result.markdown).then((ok) => {
            toast(ok ? '✓ 已复制到剪贴板' : '✗ 复制失败，请用「预览」手动复制');
          });
        }
      }
    };

    panel.oninput = (ev) => {
      const el2 = ev.target as HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement;
      const field = el2.dataset?.field;
      if (!field) return;

      if (field === '__text__') {
        editor.setText(el2.value);
      } else if (field === '__intent__') {
        // 意图不触发重渲染（否则输入会被打断）
        return;
      } else {
        editor.setStyle(field, el2.value);
      }
      // 样式改动后刷新高亮尺寸（可能变大了）
      const t = editor.target();
      if (t) placeHighlight(t);
    };
  }

  function refresh(): void {
    if (current) renderPanel();
  }

  function toast(msg: string): void {
    toastEl.textContent = msg;
    toastEl.classList.add('show');
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => {
      toastEl.classList.remove('show');
      toastTimer = null;
    }, 2000);
  }

  return {
    showHover(el) {
      // 面板已打开时不再跟随悬停，避免闪烁
      if (current) return;
      placeHighlight(el);
    },
    hideHover() {
      if (current) return;
      hl.style.display = 'none';
    },
    openPanel(el) {
      current = el;
      editor.setTarget(el);
      placeHighlight(el);
      renderPanel();
    },
    closePanel() {
      current = null;
      hl.style.display = 'none';
      panel.innerHTML = '';
    },
    refresh,
    toast,
    isPanelOpen: () => current !== null,
    destroy() {
      if (toastTimer) clearTimeout(toastTimer);
      hl.remove();
      host.remove();
    },
  };
}

function toHexColor(v: string): string {
  if (!v) return '';
  if (v.startsWith('#')) return v;
  const m = v.match(/rgba?\((\d+),\s*(\d+),\s*(\d+)/);
  if (!m) return '';
  const hex = (n: string) => Number(n).toString(16).padStart(2, '0');
  return '#' + hex(m[1]!) + hex(m[2]!) + hex(m[3]!);
}

function truncate(s: string, max: number): string {
  const t = s.replace(/\s+/g, ' ').trim();
  return t.length <= max ? t : t.slice(0, max) + '…';
}

/** 面板样式。 */
const PANEL_CSS = `
:host { all: initial; }
* { box-sizing: border-box; }
.panel {
  position: fixed; top: 12px; right: 12px; width: 340px;
  max-height: calc(100vh - 24px); overflow-y: auto;
  background: #fff; border: 1px solid #e5e7eb; border-radius: 8px;
  box-shadow: 0 8px 32px rgba(0,0,0,.18);
  font: 12px/1.5 ui-sans-serif, system-ui, sans-serif;
  color: #111827; pointer-events: auto; padding: 10px;
}
.head { display: flex; align-items: center; justify-content: space-between; margin-bottom: 6px; }
.title { font-weight: 600; font-size: 13px; }
.icon {
  border: 0; background: transparent; cursor: pointer; font-size: 14px;
  color: #6b7280; padding: 2px 6px; border-radius: 4px;
}
.icon:hover { background: #f3f4f6; }
.meta {
  font: 11px/1.5 ui-monospace, monospace; color: #4b5563;
  background: #f9fafb; border-radius: 4px; padding: 4px 6px; margin-bottom: 8px;
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.tools { display: flex; gap: 6px; margin-bottom: 8px; }
.btn {
  flex: 1; padding: 5px 8px; border: 1px solid #d1d5db; border-radius: 4px;
  background: #fff; cursor: pointer; font: inherit; color: #374151;
}
.btn:hover:not(:disabled) { background: #f9fafb; }
.btn:disabled { opacity: .4; cursor: not-allowed; }
.btn.primary { background: #2563eb; border-color: #2563eb; color: #fff; }
.btn.primary:hover { background: #1d4ed8; }
.group { margin-bottom: 10px; }
.gt { font-weight: 600; color: #6b7280; margin-bottom: 4px; font-size: 11px; text-transform: uppercase; }
.row { display: flex; align-items: center; gap: 6px; margin-bottom: 4px; }
.lbl { width: 62px; flex: none; color: #4b5563; font-size: 11px; }
.input {
  flex: 1; min-width: 0; padding: 3px 6px; border: 1px solid #d1d5db;
  border-radius: 3px; font: inherit; background: #fff; color: #111827;
}
.input.textarea { width: 100%; resize: vertical; font-family: inherit; }
input[type="color"].input { padding: 1px; height: 24px; }
.dot { width: 6px; height: 6px; border-radius: 50%; background: #f59e0b; flex: none; }
.preview {
  background: #1f2937; color: #e5e7eb; border-radius: 4px; padding: 8px;
  font: 11px/1.5 ui-monospace, monospace; white-space: pre-wrap;
  word-break: break-word; max-height: 240px; overflow-y: auto; margin: 0;
}
.toast {
  position: fixed; bottom: 24px; right: 24px; padding: 8px 14px;
  background: #111827; color: #fff; border-radius: 6px; font-size: 12px;
  opacity: 0; transform: translateY(8px); transition: all .2s; pointer-events: none;
}
.toast.show { opacity: 1; transform: translateY(0); }
`;
