import { useCallback, useEffect, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import type { StopReason } from '@ai-bridge/core';
import { useAiBridge } from './AiBridgeProvider';

export interface ChatMessage {
  id: string;
  role: 'user' | 'assistant' | 'error' | 'system';
  text: string;
  /** 仅 assistant 消息：是否仍在流式生成。 */
  streaming?: boolean;
  stopReason?: StopReason;
}

export interface AiChatPanelProps {
  /** 面板标题。 */
  title?: string;
  /** 触发按钮文案（收起时显示）。 */
  launcherLabel?: string;
  /** 输入框占位文案。 */
  placeholder?: string;
  /** 是否默认展开。 */
  defaultOpen?: boolean;
  /**
   * 自定义类名前缀，便于宿主覆盖样式。
   * 默认 `aib`，生成 `.aib-panel` 等类名。
   */
  classPrefix?: string;
  /** 首条系统提示（可选）。 */
  greeting?: string;
}

/**
 * <AiChatPanel> 是一个开箱可用的聊天面板。
 *
 * 它消费 <AiBridgeProvider> 提供的连接，渲染消息列表、输入框与流式文本。
 * 样式为内联注入（`<style>` 元素），类名带前缀，避免污染宿主样式。
 *
 * 若需要完全自定义 UI，不要用本组件 —— 直接用 `useAiBridge()` 拿 chat 句柄。
 */
export function AiChatPanel(props: AiChatPanelProps): ReactNode {
  const {
    title = 'AI 助手',
    launcherLabel = '💬',
    placeholder = '输入消息…',
    defaultOpen = false,
    classPrefix = 'aib',
    greeting,
  } = props;

  const bridge = useAiBridge();
  const [open, setOpen] = useState(defaultOpen);
  const [messages, setMessages] = useState<ChatMessage[]>(() =>
    greeting ? [{ id: 'greeting', role: 'system', text: greeting }] : [],
  );
  const [input, setInput] = useState('');
  const [busy, setBusy] = useState(false);
  const listRef = useRef<HTMLDivElement>(null);
  const seq = useRef(0);

  const nextId = () => `m${++seq.current}`;

  // 订阅流式事件
  useEffect(() => {
    if (!bridge) return;
    const { chat } = bridge;

    const offDelta = chat.on('delta', (d) => {
      setMessages((prev) => {
        const last = prev[prev.length - 1];
        if (last && last.role === 'assistant' && last.streaming) {
          const copy = [...prev];
          copy[copy.length - 1] = { ...last, text: last.text + d.text };
          return copy;
        }
        return [...prev, { id: nextId(), role: 'assistant', text: d.text, streaming: true }];
      });
    });

    const offDone = chat.on('done', (d) => {
      setBusy(false);
      setMessages((prev) => {
        const copy = [...prev];
        const last = copy[copy.length - 1];
        if (last && last.role === 'assistant') {
          copy[copy.length - 1] = { ...last, streaming: false, stopReason: d.stopReason };
        }
        if (d.stopReason === 'cancelled') {
          copy.push({ id: nextId(), role: 'system', text: '已停止生成' });
        }
        return copy;
      });
    });

    const offError = chat.on('error', (e) => {
      setBusy(false);
      setMessages((prev) => [...prev, { id: nextId(), role: 'error', text: e.message }]);
    });

    return () => {
      offDelta();
      offDone();
      offError();
    };
  }, [bridge]);

  // 自动滚到底
  useEffect(() => {
    if (listRef.current) listRef.current.scrollTop = listRef.current.scrollHeight;
  }, [messages, open]);

  const submit = useCallback(() => {
    const text = input.trim();
    if (!text || !bridge) return;
    setInput('');
    setBusy(true);
    setMessages((prev) => [...prev, { id: nextId(), role: 'user', text }]);
    bridge.chat.send(text);
  }, [input, bridge]);

  const stop = useCallback(() => {
    bridge?.chat.cancel();
  }, [bridge]);

  const p = classPrefix;
  const notReady = bridge === null;

  return (
    <div className={`${p}-root`}>
      <style>{panelStyles(p)}</style>

      {open && (
        <div className={`${p}-panel`} role="dialog" aria-label={title}>
          <div className={`${p}-header`}>
            <span>{title}</span>
            <button
              type="button"
              className={`${p}-close`}
              aria-label="关闭"
              onClick={() => setOpen(false)}
            >
              ✕
            </button>
          </div>

          <div className={`${p}-messages`} ref={listRef} role="log" aria-live="polite">
            {messages.map((m) => (
              <div key={m.id} className={`${p}-msg`} data-role={m.role}>
                {m.text}
                {m.streaming && <span className={`${p}-caret`}>▋</span>}
              </div>
            ))}
            {notReady && <div className={`${p}-msg`} data-role="system">正在连接…</div>}
          </div>

          <div className={`${p}-composer`}>
            <textarea
              className={`${p}-input`}
              rows={1}
              placeholder={placeholder}
              value={input}
              onChange={(e) => setInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && !e.shiftKey) {
                  e.preventDefault();
                  submit();
                }
              }}
            />
            {busy ? (
              <button type="button" className={`${p}-send`} data-busy="true" onClick={stop}>
                停止
              </button>
            ) : (
              <button
                type="button"
                className={`${p}-send`}
                disabled={input.trim() === '' || notReady}
                onClick={submit}
              >
                发送
              </button>
            )}
          </div>
        </div>
      )}

      <button
        type="button"
        className={`${p}-launcher`}
        aria-label={title}
        onClick={() => setOpen((v) => !v)}
      >
        {launcherLabel}
      </button>
    </div>
  );
}

function panelStyles(p: string): string {
  return `
.${p}-root { position: relative; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; font-size: 14px; line-height: 1.5; }
.${p}-launcher { width: 52px; height: 52px; border-radius: 50%; border: none; cursor: pointer; background: #2563eb; color: #fff; font-size: 20px; box-shadow: 0 4px 16px rgba(0,0,0,.18); }
.${p}-panel { position: absolute; bottom: 64px; right: 0; width: 360px; max-width: calc(100vw - 40px); height: 460px; background: #fff; border: 1px solid #e5e7eb; border-radius: 12px; box-shadow: 0 8px 32px rgba(0,0,0,.18); display: flex; flex-direction: column; overflow: hidden; }
.${p}-header { padding: 12px 16px; border-bottom: 1px solid #e5e7eb; display: flex; align-items: center; justify-content: space-between; font-weight: 600; background: #f9fafb; }
.${p}-close { border: none; background: none; cursor: pointer; font-size: 16px; color: #6b7280; }
.${p}-messages { flex: 1; overflow-y: auto; padding: 12px 16px; display: flex; flex-direction: column; gap: 10px; }
.${p}-msg { max-width: 85%; padding: 8px 12px; border-radius: 10px; white-space: pre-wrap; word-break: break-word; }
.${p}-msg[data-role="user"] { align-self: flex-end; background: #2563eb; color: #fff; }
.${p}-msg[data-role="assistant"] { align-self: flex-start; background: #f3f4f6; }
.${p}-msg[data-role="error"] { align-self: stretch; background: #fef2f2; color: #b91c1c; font-size: 13px; }
.${p}-msg[data-role="system"] { align-self: center; color: #9ca3af; font-size: 12px; }
.${p}-caret { animation: ${p}-blink 1s step-end infinite; }
@keyframes ${p}-blink { 50% { opacity: 0; } }
.${p}-composer { border-top: 1px solid #e5e7eb; padding: 10px 12px; display: flex; gap: 8px; align-items: flex-end; }
.${p}-input { flex: 1; resize: none; min-height: 38px; max-height: 96px; padding: 8px 10px; border: 1px solid #d1d5db; border-radius: 8px; font: inherit; box-sizing: border-box; }
.${p}-send { border: none; border-radius: 8px; cursor: pointer; padding: 9px 14px; font: inherit; font-weight: 500; color: #fff; background: #2563eb; }
.${p}-send[data-busy="true"] { background: #dc2626; }
.${p}-send:disabled { background: #9ca3af; cursor: not-allowed; }
`.trim();
}
