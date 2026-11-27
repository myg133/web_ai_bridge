import type { ChatClient } from '@ai-bridge/core';
import { renderMarkdown } from './markdown';
import type { EmbedConfig } from './config';

/**
 * 浮层 UI：一个浮动按钮 + 可展开的聊天气泡。
 *
 * 设计约束（M4 范围）：
 *   - 最小可用：消息列表、输入框、流式打字、取消、错误提示；
 *   - 不做历史侧栏、markdown 渲染、工具调用可视化（留待 M5）；
 *   - 全部样式内联注入，宿主无需引入 CSS，也不会与宿主样式冲突
 *     （所有类名带 aib- 前缀，使用 Shadow DOM 隔离）。
 */

const HOST_ID = 'ai-bridge-widget-host';

/**
 * dlog 输出前端诊断日志。
 *
 * 同时写 console 与 localStorage（后者便于非技术用户复制粘贴给我）。
 * 只保留最近 100 条，避免占满存储。
 */
let logReporter: ((msg: string, data?: unknown) => void) | null = null;

/** setLogReporter 注入上报器（embed 连上 WS 后设置）。 */
export function setLogReporter(fn: ((msg: string, data?: unknown) => void) | null): void {
  logReporter = fn;
}

export function dlog(msg: string, data?: unknown): void {
  const line = `[AIB] ${msg}` + (data !== undefined ? ' ' + safeJson(data) : '');
  // eslint-disable-next-line no-console
  console.log(line);
  try {
    const key = '__aibLog';
    const prev = JSON.parse(localStorage.getItem(key) ?? '[]') as string[];
    prev.push(`${new Date().toISOString().slice(11, 23)} ${line}`);
    if (prev.length > 100) prev.splice(0, prev.length - 100);
    localStorage.setItem(key, JSON.stringify(prev));
  } catch {
    /* 隐私模式 / 无 localStorage，忽略 */
  }
  // 同步上报到服务端（排查时运维可直接看后端日志）
  try {
    logReporter?.(msg, data);
  } catch {
    /* 上报失败不影响功能 */
  }
}

function safeJson(v: unknown): string {
  try {
    const s = JSON.stringify(v);
    return s && s.length > 300 ? s.slice(0, 300) + '…' : (s ?? String(v));
  } catch {
    return String(v);
  }
}

const STYLE = `
:host { all: initial; }
.aib-root {
  position: fixed;
  z-index: 2147483000;
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "Helvetica Neue", Arial, sans-serif;
  font-size: 14px;
  line-height: 1.5;
  color: #1f2328;
}
.aib-root[data-position="bottom-right"] { right: 20px; bottom: 20px; }
.aib-root[data-position="bottom-left"]  { left: 20px;  bottom: 20px; }

.aib-launcher {
  width: 56px; height: 56px; border-radius: 50%;
  border: none; cursor: pointer;
  background: #2563eb; color: #fff;
  box-shadow: 0 4px 16px rgba(0,0,0,.18);
  font-size: 22px; display: flex; align-items: center; justify-content: center;
  transition: transform .15s ease;
}
.aib-launcher:hover { transform: scale(1.06); }
.aib-launcher:active { transform: scale(.98); }

.aib-panel {
  position: absolute; bottom: 72px;
  width: 360px; max-width: calc(100vw - 40px);
  height: 480px; max-height: calc(100vh - 120px);
  background: #fff; border-radius: 12px;
  box-shadow: 0 8px 32px rgba(0,0,0,.2);
  display: flex; flex-direction: column; overflow: hidden;
  border: 1px solid #e5e7eb;
}
.aib-root[data-position="bottom-right"] .aib-panel { right: 0; }
.aib-root[data-position="bottom-left"]  .aib-panel { left: 0; }
.aib-panel[hidden] { display: none; }

.aib-header {
  padding: 12px 16px; border-bottom: 1px solid #e5e7eb;
  display: flex; align-items: center; justify-content: space-between;
  font-weight: 600; background: #f9fafb;
}
.aib-steps-toggle {
  border: none; background: none; cursor: pointer; font: inherit; font-size: 12px;
  color: #6b7280; padding: 2px 6px; border-radius: 4px; margin-right: 6px;
}
.aib-steps-toggle:hover { background: #eef2f7; color: #374151; }
.aib-steps-toggle[data-has-steps="true"] { color: #2563eb; font-weight: 500; }
/* 步骤面板：从左侧滑出，覆盖在消息区上方 */
.aib-steps {
  position: absolute; left: 0; top: 48px; bottom: 0; width: 0;
  overflow: hidden; transition: width .18s ease;
  background: #f8fafc; border-right: 1px solid #e5e7eb; font-size: 12px; z-index: 5;
}
/* 关闭时不接收指针事件，避免遮挡下方按钮 */
.aib-steps { pointer-events: none; }
.aib-steps[data-open="true"] {
  width: 78%; overflow-y: auto; box-shadow: 2px 0 8px rgba(0,0,0,.08);
  pointer-events: auto;
}
.aib-steps-title {
  padding: 8px 12px; font-weight: 600; color: #334155; font-size: 12px;
  border-bottom: 1px solid #e5e7eb; background: #f1f5f9; white-space: nowrap;
}
.aib-step {
  padding: 6px 12px; border-bottom: 1px solid #eef2f7; display: flex; gap: 8px;
  align-items: baseline; color: #475569;
}
.aib-step:last-child { border-bottom: none; }
.aib-step-icon { flex: 0 0 auto; }
.aib-step-name { font-weight: 500; color: #1e293b; }
.aib-step-detail { color: #94a3b8; font-size: 11px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.aib-steps-empty { padding: 10px 12px; color: #9ca3af; white-space: nowrap; }
.aib-trust {
  display: flex; gap: 4px; padding: 8px 16px; border-bottom: 1px solid #e5e7eb;
  background: #fafbfc; align-items: center; font-size: 12px;
}
.aib-trust-label { color: #6b7280; margin-right: 4px; }
.aib-trust-btn {
  flex: 1; padding: 5px 6px; border: 1px solid #d1d5db; border-radius: 6px;
  background: #fff; cursor: pointer; font: inherit; font-size: 12px; color: #374151;
  white-space: nowrap;
}
.aib-trust-btn[aria-pressed="true"] { background: #2563eb; color: #fff; border-color: #2563eb; }
.aib-trust-btn:disabled { opacity: .3; cursor: not-allowed; }
.aib-trust-hint {
  padding: 0 16px 8px; font-size: 11px; color: #9ca3af; background: #fafbfc;
  border-bottom: 1px solid #e5e7eb; line-height: 1.5;
}
.aib-close {
  border: none; background: none; cursor: pointer;
  font-size: 18px; color: #6b7280; line-height: 1; padding: 4px;
}
.aib-close:hover { color: #111827; }

.aib-messages {
  flex: 1; overflow-y: auto; padding: 12px 16px;
  display: flex; flex-direction: column; gap: 10px;
}
.aib-msg {
  max-width: 85%; padding: 8px 12px; border-radius: 10px;
  white-space: pre-wrap; word-break: break-word;
}
.aib-msg[data-role="user"] { align-self: flex-end; background: #2563eb; color: #fff; }
.aib-msg[data-role="assistant"] { align-self: flex-start; background: #f3f4f6; color: #1f2328; }
.aib-msg[data-role="error"] { align-self: stretch; background: #fef2f2; color: #b91c1c; font-size: 13px; }
.aib-msg[data-role="system"] { align-self: center; color: #9ca3af; font-size: 12px; }

/* 助手消息内的 markdown 排版（用户消息保持原样，避免误解其内容为格式） */
.aib-msg[data-role="assistant"] > :first-child { margin-top: 0; }
.aib-msg[data-role="assistant"] > :last-child { margin-bottom: 0; }
.aib-msg[data-role="assistant"] p { margin: 0 0 8px; }
.aib-msg[data-role="assistant"] h1,
.aib-msg[data-role="assistant"] h2,
.aib-msg[data-role="assistant"] h3,
.aib-msg[data-role="assistant"] h4 {
  margin: 10px 0 6px; font-size: 1.05em; line-height: 1.35;
}
.aib-msg[data-role="assistant"] h1 { font-size: 1.15em; }
.aib-msg[data-role="assistant"] ul,
.aib-msg[data-role="assistant"] ol { margin: 6px 0; padding-left: 20px; }
.aib-msg[data-role="assistant"] li { margin: 2px 0; }
.aib-msg[data-role="assistant"] code {
  background: rgba(0,0,0,.06); padding: 1px 5px; border-radius: 4px;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: .92em;
}
.aib-msg[data-role="assistant"] pre {
  background: #0f172a; color: #e2e8f0; padding: 10px 12px; border-radius: 8px;
  overflow-x: auto; margin: 8px 0; font-size: 12px; line-height: 1.5;
}
.aib-msg[data-role="assistant"] pre code { background: none; padding: 0; color: inherit; }
.aib-msg[data-role="assistant"] blockquote {
  margin: 8px 0; padding: 4px 12px; border-left: 3px solid #cbd5e1; color: #475569;
}
.aib-msg[data-role="assistant"] table {
  border-collapse: collapse; margin: 8px 0; font-size: 12px;
  width: 100%; display: block; overflow-x: auto;
}
.aib-msg[data-role="assistant"] th,
.aib-msg[data-role="assistant"] td {
  border: 1px solid #e5e7eb; padding: 5px 8px; text-align: left;
}
.aib-msg[data-role="assistant"] th { background: #f3f4f6; font-weight: 600; }
.aib-msg[data-role="assistant"] tbody tr:nth-child(even) { background: #fafbfc; }
.aib-msg[data-role="assistant"] a { color: #2563eb; text-decoration: underline; }
.aib-msg[data-role="assistant"] hr { border: none; border-top: 1px solid #d1d5db; margin: 10px 0; }

.aib-typing::after {
  content: "▋"; animation: aib-blink 1s step-end infinite;
}
@keyframes aib-blink { 50% { opacity: 0; } }

.aib-composer {
  border-top: 1px solid #e5e7eb; padding: 10px 12px;
  display: flex; gap: 8px; align-items: flex-end; background: #fff;
}
.aib-input {
  flex: 1; resize: none; max-height: 96px; min-height: 38px;
  padding: 8px 10px; border: 1px solid #d1d5db; border-radius: 8px;
  font: inherit; color: inherit; box-sizing: border-box;
}
.aib-input:focus { outline: 2px solid #2563eb; outline-offset: -1px; border-color: transparent; }

.aib-send, .aib-send[data-busy="true"] {
  border: none; border-radius: 8px; cursor: pointer;
  padding: 9px 14px; font: inherit; font-weight: 500; color: #fff;
  background: #2563eb; white-space: nowrap;
}
.aib-send[data-busy="true"] { background: #dc2626; }
.aib-send:disabled { background: #9ca3af; cursor: not-allowed; }
`;

export interface WidgetCallbacks {
  onSubmit(text: string): void;
  onCancel(): void;
  onTrustChange(level: number): void;
}

export interface Widget {
  open(): void;
  close(): void;
  toggle(): void;
  isOpen(): boolean;
  /** appendDelta 追加流式文本；startAssistant 开始一条新的助手消息。 */
  startAssistant(): void;
  appendDelta(text: string): void;
  finishAssistant(stopReason: string): void;
  showError(message: string): void;
  showSystem(message: string): void;
  setBusy(busy: boolean): void;
  /**
   * setTrustOptions 渲染信任度选择器。
   *
   * 只显示门禁允许的档位 —— 超出的禁用并置灰。
   * 这是「漏斗」的前端呈现：后端是门禁，这里只展示被允许的选项。
   */
  setTrustOptions(level: number | null, ceiling: number | null): void;
  /** addStep 追加一条 agent 执行步骤。 */
  addStep(step: { phase: string; name: string; args?: string; ok?: boolean; summary?: string }): void;
  /** clearSteps 清空步骤（新回合开始时调用）。 */
  clearSteps(): void;
  /** onTrustChange 注册用户点击档位时的回调。 */
  onTrustChange(fn: (level: number) => void): void;
  destroy(): void;
}

/**
 * 创建浮层。返回控制句柄，调用方负责把它接到 ChatClient 上。
 *
 * 使用 Shadow DOM 隔离样式，避免与宿主页面的 CSS 互相污染 ——
 * 这是嵌入形态必须做到的，否则任何宿主样式都可能把浮层弄坏。
 */
export function createWidget(
  config: EmbedConfig,
  doc: Document = document,
): { widget: Widget; callbacks: WidgetCallbacks } {
  const old = doc.getElementById(HOST_ID);
  if (old) old.remove();

  const host = doc.createElement('div');
  host.id = HOST_ID;
  const shadow = host.attachShadow({ mode: 'open' });

  const style = doc.createElement('style');
  style.textContent = STYLE;
  shadow.appendChild(style);

  const root = doc.createElement('div');
  root.className = 'aib-root';
  root.dataset.position = config.position;
  shadow.appendChild(root);

  // --- 面板 ---
  const panel = doc.createElement('div');
  panel.className = 'aib-panel';
  panel.hidden = true;

  const header = doc.createElement('div');
  header.className = 'aib-header';
  const leftGroup = doc.createElement('span');
  leftGroup.style.display = 'flex';
  leftGroup.style.alignItems = 'center';

  const stepsToggle = doc.createElement('button');
  stepsToggle.type = 'button';
  stepsToggle.className = 'aib-steps-toggle';
  stepsToggle.textContent = '▸ 步骤';
  stepsToggle.setAttribute('aria-label', '展开 agent 执行步骤');

  const titleEl = doc.createElement('span');
  titleEl.textContent = config.title;
  leftGroup.append(stepsToggle, titleEl);
  const closeBtn = doc.createElement('button');
  closeBtn.className = 'aib-close';
  closeBtn.type = 'button';
  closeBtn.setAttribute('aria-label', '关闭');
  closeBtn.textContent = '✕';
  header.append(leftGroup, closeBtn);

  // --- 执行步骤面板（折叠）---
  const stepsPane = doc.createElement('div');
  stepsPane.className = 'aib-steps';
  stepsPane.dataset.open = 'false';
  const stepsTitle = doc.createElement('div');
  stepsTitle.className = 'aib-steps-title';
  stepsTitle.textContent = '执行步骤';
  stepsPane.appendChild(stepsTitle);
  const stepsEmpty = doc.createElement('div');
  stepsEmpty.className = 'aib-steps-empty';
  stepsEmpty.textContent = '暂无步骤。agent 调用工具时会显示在这里。';
  stepsPane.appendChild(stepsEmpty);

  // --- 信任度选择（在 chatbox 内，因为这是用户对 AI 的授权决定）---
  const trustBar = doc.createElement('div');
  trustBar.className = 'aib-trust';
  const trustLabel = doc.createElement('span');
  trustLabel.className = 'aib-trust-label';
  trustLabel.textContent = '授权';
  trustBar.appendChild(trustLabel);

  const TRUST_LEVELS = [
    { level: 1, name: '指引', tip: '只看不碰' },
    { level: 2, name: '提示', tip: '可代填' },
    { level: 3, name: '提交', tip: '可代操作' },
  ] as const;
  const trustButtons = TRUST_LEVELS.map(({ level, name }) => {
    const b = doc.createElement('button');
    b.type = 'button';
    b.className = 'aib-trust-btn';
    b.dataset.trust = String(level);
    b.textContent = name;
    b.addEventListener('click', (ev) => {
      dlog('按钮点击', { level, disabled: b.disabled, trusted: ev.isTrusted, readOnly: !!(ev.currentTarget as HTMLElement) });
      const hasCallback = typeof callbacks.onTrustChange === 'function';
      dlog('回调检查', { hasCallback });

      // 检查点击目标是否真的落在按钮上（排查遮挡）
      try {
        const rect = b.getBoundingClientRect();
        const cx = rect.left + rect.width / 2;
        const cy = rect.top + rect.height / 2;
        const topEl = doc.elementFromPoint(cx, cy);
        const hit = topEl === b || b.contains(topEl as Node);
        dlog('命中检测', { hit, topEl: topEl?.className || topEl?.tagName, rect: { x: Math.round(rect.x), y: Math.round(rect.y), w: Math.round(rect.width), h: Math.round(rect.height) } });
      } catch (e) {
        dlog('命中检测失败', { err: String(e) });
      }
      if (!hasCallback) {
        dlog('❌ 回调未注册，点击无效');
        return;
      }
      try {
        callbacks.onTrustChange(level);
        dlog('✓ 已调用 onTrustChange', { level });
      } catch (err) {
        dlog('❌ onTrustChange 抛错', { err: String(err) });
      }
    });
    trustBar.appendChild(b);
    return b;
  });

  const trustHint = doc.createElement('div');
  trustHint.className = 'aib-trust-hint';
  trustHint.textContent = '选择 AI 能替你做到哪一步';

  const messages = doc.createElement('div');
  messages.className = 'aib-messages';
  messages.setAttribute('role', 'log');
  messages.setAttribute('aria-live', 'polite');

  const composer = doc.createElement('div');
  composer.className = 'aib-composer';
  const input = doc.createElement('textarea');
  input.className = 'aib-input';
  input.rows = 1;
  input.placeholder = '输入消息…';
  const sendBtn = doc.createElement('button');
  sendBtn.className = 'aib-send';
  sendBtn.type = 'button';
  sendBtn.textContent = '发送';
  composer.append(input, sendBtn);

  panel.append(header, stepsPane, trustBar, trustHint, messages, composer);

  // --- 启动按钮 ---
  const launcher = doc.createElement('button');
  launcher.className = 'aib-launcher';
  launcher.type = 'button';
  launcher.setAttribute('aria-label', config.title);
  launcher.textContent = '💬';

  root.append(panel, launcher);
  doc.body.appendChild(host);

  // --- 状态 ---
  let open = false;
  let busy = false;
  let currentAssistant: HTMLElement | null = null;
  /** assistantRaw 是助手消息的原始 markdown 累积（渲染前）。 */
  let assistantRaw = '';
  let lastRenderAt = 0;
  let renderTimer: ReturnType<typeof setTimeout> | null = null;
  const callbacks: WidgetCallbacks = {
    onSubmit: () => {},
    onCancel: () => {},
    onTrustChange: () => {},
  };

  const setOpen = (next: boolean) => {
    open = next;
    panel.hidden = !next;
    if (next) {
      input.focus();
      messages.scrollTop = messages.scrollHeight;
    }
  };

  const updateSendState = () => {
    // 保持 class 稳定（.aib-send），通过 data-busy 与文案区分行为。
    // 换 class 会让外部选择器 / 宿主自定义样式失效。
    sendBtn.disabled = busy ? false : input.value.trim() === '';
    sendBtn.textContent = busy ? '停止' : '发送';
    sendBtn.dataset.busy = busy ? 'true' : 'false';
  };

  const submit = () => {
    if (busy) {
      callbacks.onCancel();
      return;
    }
    const text = input.value.trim();
    if (!text) return;
    input.value = '';
    input.style.height = 'auto';
    appendMessage('user', text);
    updateSendState();
    callbacks.onSubmit(text);
  };

  let stepsOpen = false;
  let stepCount = 0;
  stepsToggle.addEventListener('click', () => {
    stepsOpen = !stepsOpen;
    stepsPane.dataset.open = String(stepsOpen);
    stepsToggle.textContent = (stepsOpen ? '▾' : '▸') + ' 步骤' + (stepCount ? ` ${stepCount}` : '');
  });

  launcher.addEventListener('click', () => setOpen(!open));
  closeBtn.addEventListener('click', () => setOpen(false));
  sendBtn.addEventListener('click', submit);
  input.addEventListener('input', () => {
    updateSendState();
    input.style.height = 'auto';
    input.style.height = `${Math.min(input.scrollHeight, 96)}px`;
  });
  input.addEventListener('keydown', (ev) => {
    // Enter 发送，Shift+Enter 换行
    if (ev.key === 'Enter' && !ev.shiftKey) {
      ev.preventDefault();
      submit();
    }
  });

  const appendMessage = (role: 'user' | 'assistant' | 'error' | 'system', text: string): HTMLElement => {
    const el = doc.createElement('div');
    el.className = 'aib-msg';
    el.dataset.role = role;
    // 只有助手消息走 markdown。用户消息 / 错误 / 系统提示保持纯文本 ——
    // 用户输入里的 * - # 不应被当成格式，错误信息也应是原文。
    if (role === 'assistant') {
      el.innerHTML = renderMarkdown(text);
    } else {
      el.textContent = text;
    }
    messages.appendChild(el);
    messages.scrollTop = messages.scrollHeight;
    return el;
  };

  updateSendState();

  const widget: Widget = {
    open: () => setOpen(true),
    close: () => setOpen(false),
    toggle: () => setOpen(!open),
    isOpen: () => open,
    startAssistant() {
      currentAssistant = appendMessage('assistant', '');
      assistantRaw = '';
      currentAssistant.classList.add('aib-typing');
    },
    appendDelta(text: string) {
      if (!currentAssistant) {
        currentAssistant = appendMessage('assistant', '');
        assistantRaw = '';
      }
      // 累积原始 markdown 文本，整体重渲染。
      // 逐字符插入 HTML 会破坏未闭合的语法（比如 ** 只到一半），
      // 因此必须「攒完整内容 → 一次渲染」。
      assistantRaw += text;

      // 流式期间节流渲染：每 80ms 最多一次，避免高频 innerHTML 重排。
      const now = Date.now();
      const render = () => {
        if (currentAssistant) {
          currentAssistant.innerHTML = renderMarkdown(assistantRaw);
        }
        messages.scrollTop = messages.scrollHeight;
      };
      if (now - lastRenderAt >= 80) {
        lastRenderAt = now;
        render();
      } else {
        if (renderTimer !== null) clearTimeout(renderTimer);
        renderTimer = setTimeout(() => {
          renderTimer = null;
          lastRenderAt = Date.now();
          render();
        }, 80);
      }

      currentAssistant.classList.add('aib-typing');
    },
    finishAssistant() {
      // 冲刷未执行的节流渲染，确保最终内容完整
      if (renderTimer !== null) {
        clearTimeout(renderTimer);
        renderTimer = null;
      }
      if (currentAssistant) {
        currentAssistant.innerHTML = renderMarkdown(assistantRaw);
        currentAssistant.classList.remove('aib-typing');
      }
      currentAssistant = null;
      assistantRaw = '';
      busy = false;
      updateSendState();
    },
    showError(message: string) {
      if (renderTimer !== null) {
        clearTimeout(renderTimer);
        renderTimer = null;
      }
      if (currentAssistant) currentAssistant.classList.remove('aib-typing');
      currentAssistant = null;
      assistantRaw = '';
      appendMessage('error', message);
      busy = false;
      updateSendState();
    },
    showSystem(message: string) {
      appendMessage('system', message);
    },
    setBusy(next: boolean) {
      busy = next;
      updateSendState();
    },
    addStep(step) {
      // 脱敏：工具参数与结果可能含服务器路径、内部标识。
      // 只保留对用户有意义的部分（工具名 + 简短状态），不展示原始内容。
      const safeDetail = (raw?: string) => {
        if (!raw) return '';
        // 去掉绝对路径（Windows / POSIX 都覆盖）
        const noPath = raw
          .replace(/[A-Za-z]:[\/][^\s"',;)\]}]*/g, '…')
          .replace(/\/(?:home|tmp|var|usr|opt|root)\/[^\s"',;)\]}]*/g, '…');
        return noPath.length > 60 ? noPath.slice(0, 60) + '…' : noPath;
      };

      if (step.phase === 'start') {
        stepCount += 1;
        if (stepsEmpty.parentNode) stepsEmpty.remove();
        const row = doc.createElement('div');
        row.className = 'aib-step';
        row.dataset.phase = 'start';
        row.dataset.name = step.name;

        const icon = doc.createElement('span');
        icon.className = 'aib-step-icon';
        icon.textContent = '⏳';

        const name = doc.createElement('span');
        name.className = 'aib-step-name';
        name.textContent = step.name;

        const detail = doc.createElement('span');
        detail.className = 'aib-step-detail';
        detail.textContent = safeDetail(step.args);

        row.append(icon, name, detail);
        stepsPane.appendChild(row);
        stepsPane.scrollTop = stepsPane.scrollHeight;
      } else {
        // 找到同名且仍为 start 的最后一行，更新为完成态
        const rows = Array.from(stepsPane.querySelectorAll('.aib-step')) as HTMLElement[];
        for (let i = rows.length - 1; i >= 0; i--) {
          const r = rows[i]!;
          if (r.dataset.name === step.name && r.dataset.phase === 'start') {
            r.dataset.phase = 'end';
            const icon = r.querySelector('.aib-step-icon');
            if (icon) icon.textContent = step.ok === false ? '✗' : '✓';
            const detail = r.querySelector('.aib-step-detail');
            if (detail) {
              detail.textContent = safeDetail(step.summary);
            }
            break;
          }
        }
      }
      stepsToggle.dataset.hasSteps = 'true';
      stepsToggle.textContent =
        (stepsOpen ? '▾' : '▸') + ' 步骤' + (stepCount ? ` ${stepCount}` : '');
    },
    clearSteps() {
      stepCount = 0;
      stepsPane.innerHTML = '';
      stepsEmpty.textContent = '暂无步骤。agent 调用工具时会显示在这里。';
      stepsPane.appendChild(stepsEmpty);
      stepsToggle.textContent = (stepsOpen ? '▾' : '▸') + ' 步骤';
      stepsToggle.dataset.hasSteps = 'false';
    },
    setTrustOptions(level, ceiling) {
      const hintFor = (n: number) => {
        const found = TRUST_LEVELS.find((t) => t.level === n);
        return found ? found.tip : '';
      };
      for (const b of trustButtons) {
        const lv = Number(b.dataset.trust);
        // 超出门禁的档位禁用 —— 漏斗的可视化
        b.disabled = ceiling !== null && lv > ceiling;
        b.setAttribute('aria-pressed', String(level === lv));
      }
      if (level !== null) {
        const name = TRUST_LEVELS.find((t) => t.level === level)?.name ?? '';
        trustHint.textContent = `当前：${name}（${hintFor(level)}）` +
          (ceiling !== null && ceiling < 3 ? `　·　最高可到「${TRUST_LEVELS.find((t) => t.level === ceiling)?.name ?? ''}」` : '');
      } else {
        trustHint.textContent = '选择 AI 能替你做到哪一步';
      }
    },
    onTrustChange(fn) {
      callbacks.onTrustChange = fn;
    },
    destroy() {
      host.remove();
    },
  };

  return { widget, callbacks };
}

/**
 * 把 ChatClient 接到浮层上。返回解绑函数。
 *
 * 这是 embed 与 core 的唯一耦合点 —— 保持薄，使浮层可被替换。
 */
export function bindChat(widget: Widget, chat: ChatClient): () => void {
  const offDelta = chat.on('delta', (d) => widget.appendDelta(d.text));
  const offDone = chat.on('done', (d) => {
    widget.finishAssistant(d.stopReason);
    if (d.stopReason === 'cancelled') widget.showSystem('已停止生成');
  });
  const offError = chat.on('error', (e) => widget.showError(e.message));

  return () => {
    offDelta();
    offDone();
    offError();
  };
}
