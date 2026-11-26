import { describe, expect, it, vi } from 'vitest';
import type { EmbedConfig } from '../src/config';
import { createWidget } from '../src/widget';

const baseConfig: EmbedConfig = {
  site: 'acme',
  wsUrl: 'wss://example.com/ws',
  credentialType: 'bearer',
  position: 'bottom-right',
  title: 'AI 助手',
  autoMount: true,
};

function mount(cfg: Partial<EmbedConfig> = {}) {
  const { widget, callbacks } = createWidget({ ...baseConfig, ...cfg });
  const host = document.getElementById('ai-bridge-widget-host');
  if (!host) throw new Error('widget host not created');
  const shadow = host.shadowRoot!;
  const q = <T extends Element>(sel: string): T => {
    const el = shadow.querySelector<T>(sel);
    if (!el) throw new Error(`missing ${sel}`);
    return el;
  };
  return { widget, callbacks, shadow, q, host };
}

describe('createWidget', () => {
  it('renders a launcher and a hidden panel', () => {
    const { shadow, q } = mount();
    expect(shadow.querySelector('.aib-launcher')).not.toBeNull();
    const panel = q<HTMLElement>('.aib-panel');
    expect(panel.hidden).toBe(true);
  });

  it('uses Shadow DOM so host styles cannot leak in', () => {
    const { host, shadow } = mount();
    expect(host.shadowRoot).toBe(shadow);
    expect(shadow.querySelector('style')).not.toBeNull();
  });

  it('applies position and title from config', () => {
    const { q, shadow } = mount({ position: 'bottom-left', title: '下单助手' });
    expect(q<HTMLElement>('.aib-root').dataset.position).toBe('bottom-left');
    expect(q('.aib-header span').textContent).toBe('下单助手');
    expect(shadow.querySelector('.aib-launcher')?.getAttribute('aria-label')).toBe('下单助手');
  });

  it('launcher toggles the panel open and closed', () => {
    const { q } = mount();
    const launcher = q<HTMLElement>('.aib-launcher');
    const panel = q<HTMLElement>('.aib-panel');

    launcher.click();
    expect(panel.hidden).toBe(false);
    launcher.click();
    expect(panel.hidden).toBe(true);
  });

  it('close button hides the panel', () => {
    const { q, widget } = mount();
    widget.open();
    expect(q<HTMLElement>('.aib-panel').hidden).toBe(false);
    q<HTMLElement>('.aib-close').click();
    expect(q<HTMLElement>('.aib-panel').hidden).toBe(true);
  });

  it('submits trimmed text and clears the input', () => {
    const { q, callbacks, widget } = mount();
    const onSubmit = vi.fn();
    callbacks.onSubmit = onSubmit;

    widget.open();
    const input = q<HTMLTextAreaElement>('.aib-input');
    input.value = '  帮我下单  ';
    input.dispatchEvent(new Event('input'));
    q<HTMLElement>('.aib-send').click();

    expect(onSubmit).toHaveBeenCalledWith('帮我下单');
    expect(input.value).toBe('');
  });

  it('does not submit empty text', () => {
    const { q, callbacks, widget } = mount();
    const onSubmit = vi.fn();
    callbacks.onSubmit = onSubmit;
    widget.open();

    const input = q<HTMLTextAreaElement>('.aib-input');
    input.value = '   ';
    input.dispatchEvent(new Event('input'));
    q<HTMLElement>('.aib-send').click();

    expect(onSubmit).not.toHaveBeenCalled();
  });

  it('Enter submits, Shift+Enter does not', () => {
    const { q, callbacks, widget } = mount();
    const onSubmit = vi.fn();
    callbacks.onSubmit = onSubmit;
    widget.open();
    const input = q<HTMLTextAreaElement>('.aib-input');
    input.value = 'hello';
    input.dispatchEvent(new Event('input'));

    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', shiftKey: true }));
    expect(onSubmit).not.toHaveBeenCalled();

    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter' }));
    expect(onSubmit).toHaveBeenCalledWith('hello');
  });

  it('busy state turns the send button into stop and cancels', () => {
    const { q, callbacks, widget } = mount();
    const onCancel = vi.fn();
    callbacks.onCancel = onCancel;

    widget.setBusy(true);
    const btn = q<HTMLElement>('.aib-send');
    expect(btn.textContent).toBe('停止');
    btn.click();
    expect(onCancel).toHaveBeenCalledTimes(1);
  });

  it('streams assistant deltas into one message', () => {
    const { q, widget } = mount();
    widget.startAssistant();
    widget.appendDelta('下');
    widget.appendDelta('单完成');

    const msgs = q('.aib-messages').querySelectorAll('.aib-msg');
    expect(msgs).toHaveLength(1);
    expect(msgs[0]!.textContent).toBe('下单完成');
  });

  it('appendDelta without startAssistant creates a message', () => {
    const { q, widget } = mount();
    widget.appendDelta('自动创建');
    const msgs = q('.aib-messages').querySelectorAll('.aib-msg');
    expect(msgs).toHaveLength(1);
    expect(msgs[0]!.getAttribute('data-role')).toBe('assistant');
  });

  it('finishAssistant removes the typing cursor and clears busy', () => {
    const { q, widget } = mount();
    widget.setBusy(true);
    widget.startAssistant();
    widget.appendDelta('x');
    widget.finishAssistant('end_turn');

    const msg = q('.aib-messages .aib-msg');
    expect(msg.classList.contains('aib-typing')).toBe(false);
    expect(q<HTMLElement>('.aib-send').textContent).toBe('发送');
  });

  it('showError appends an error bubble and clears busy', () => {
    const { q, widget } = mount();
    widget.setBusy(true);
    widget.showError('出错了');
    const err = q('.aib-messages .aib-msg');
    expect(err.getAttribute('data-role')).toBe('error');
    expect(err.textContent).toBe('出错了');
    expect(q<HTMLElement>('.aib-send').textContent).toBe('发送');
  });

  it('showSystem appends a system notice', () => {
    const { q, widget } = mount();
    widget.showSystem('已停止生成');
    expect(q('.aib-messages .aib-msg').getAttribute('data-role')).toBe('system');
  });

  it('unknown stop reason still finishes cleanly', () => {
    const { widget, q } = mount();
    widget.startAssistant();
    widget.appendDelta('partial');
    widget.finishAssistant('weird_reason');
    expect(q('.aib-messages .aib-msg').textContent).toBe('partial');
  });

  it('destroy removes the host element', () => {
    const { widget } = mount();
    expect(document.getElementById('ai-bridge-widget-host')).not.toBeNull();
    widget.destroy();
    expect(document.getElementById('ai-bridge-widget-host')).toBeNull();
  });

  it('creating twice replaces the previous instance', () => {
    mount();
    mount();
    expect(document.querySelectorAll('#ai-bridge-widget-host')).toHaveLength(1);
  });
});
