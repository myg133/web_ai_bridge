import type { ChatClient } from '@ai-bridge/core';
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
  const titleEl = doc.createElement('span');
  titleEl.textContent = config.title;
  const closeBtn = doc.createElement('button');
  closeBtn.className = 'aib-close';
  closeBtn.type = 'button';
  closeBtn.setAttribute('aria-label', '关闭');
  closeBtn.textContent = '✕';
  header.append(titleEl, closeBtn);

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

  panel.append(header, messages, composer);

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
  const callbacks: WidgetCallbacks = {
    onSubmit: () => {},
    onCancel: () => {},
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
    el.textContent = text;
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
      currentAssistant.classList.add('aib-typing');
    },
    appendDelta(text: string) {
      if (!currentAssistant) currentAssistant = appendMessage('assistant', '');
      currentAssistant.textContent = (currentAssistant.textContent ?? '') + text;
      currentAssistant.classList.add('aib-typing');
      messages.scrollTop = messages.scrollHeight;
    },
    finishAssistant() {
      if (currentAssistant) currentAssistant.classList.remove('aib-typing');
      currentAssistant = null;
      busy = false;
      updateSendState();
    },
    showError(message: string) {
      if (currentAssistant) currentAssistant.classList.remove('aib-typing');
      currentAssistant = null;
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
