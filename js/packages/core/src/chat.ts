import type { Attachment, OutboundMessage, StopReason } from './protocol';
import { MessageType } from './protocol';
import type { AiClient } from './ws';

export interface ChatDelta {
  turnId: string;
  text: string;
}

export interface ChatDone {
  turnId: string;
  text: string;
  stopReason: StopReason;
}

export interface ChatErrorEvent {
  turnId: string;
  message: string;
}

export interface ChatEvents {
  delta: ChatDelta;
  done: ChatDone;
  error: ChatErrorEvent;
  /** agent 的工具调用步骤（执行过程可视化）。 */
  tool: { turnId: string; step: import('./protocol').ToolStep };
}

type Listener<K extends keyof ChatEvents> = (payload: ChatEvents[K]) => void;

/**
 * ChatClient 是浏览器侧对话客户端：
 * 发送用户消息、累积流式增量、在回合结束时回调完整文本。
 *
 * 它不负责 UI 渲染 —— 那是上层的事。
 */
export class ChatClient {
  private readonly client: AiClient;
  private readonly listeners = new Map<string, Set<(p: never) => void>>();
  private buffers = new Map<string, string>();
  private activeTurnId: string | null = null;

  constructor(opts: { client: AiClient }) {
    this.client = opts.client;
    this.client.onMessage((msg) => this.dispatch(msg));
  }

  /** send 发送一条用户消息。返回可选的附件透传。 */
  send(text: string, attachments?: Attachment[]): void {
    this.buffers.clear();
    this.client.send({
      type: MessageType.ChatMessage,
      text,
      ...(attachments ? { attachments } : {}),
    });
  }

  /** cancel 取消当前回合。需传入发起时拿到的 turnId。 */
  cancel(turnId?: string): void {
    const target = turnId ?? this.activeTurnId;
    if (!target) return;
    this.client.send({ type: MessageType.ChatCancel, turnId: target });
  }

  /** on 订阅事件，返回取消订阅函数。 */
  on<K extends keyof ChatEvents>(event: K, fn: Listener<K>): () => void {
    const set = this.listeners.get(event) ?? new Set();
    set.add(fn as (p: never) => void);
    this.listeners.set(event, set);
    return () => set.delete(fn as (p: never) => void);
  }

  private emit<K extends keyof ChatEvents>(event: K, payload: ChatEvents[K]): void {
    this.listeners.get(event)?.forEach((fn) => (fn as Listener<K>)(payload));
  }

  private dispatch(msg: OutboundMessage): void {
    const turnId = msg.turnId ?? '';
    switch (msg.type) {
      case MessageType.TurnStarted: {
        // 回合已开始：记住 turnId，让 cancel() 在首个 delta 之前
        // 也能正确取消（否则「停止」按钮是静默无效的）。
        if (turnId) this.activeTurnId = turnId;
        return;
      }
      case MessageType.ChatDelta: {
        if (turnId) {
          this.activeTurnId = turnId;
          this.buffers.set(turnId, (this.buffers.get(turnId) ?? '') + (msg.text ?? ''));
        }
        this.emit('delta', { turnId, text: msg.text ?? '' });
        return;
      }
      case MessageType.ChatDone: {
        const text = this.buffers.get(turnId) ?? '';
        this.buffers.delete(turnId);
        if (this.activeTurnId === turnId) this.activeTurnId = null;
        this.emit('done', {
          turnId,
          text,
          stopReason: (msg.stopReason as StopReason) ?? 'end_turn',
        });
        return;
      }
      case MessageType.ChatTool: {
        if (msg.tool) {
          this.emit('tool', { turnId, step: msg.tool });
        }
        return;
      }
      case MessageType.ChatError: {
        this.buffers.delete(turnId);
        if (this.activeTurnId === turnId) this.activeTurnId = null;
        this.emit('error', { turnId, message: msg.message ?? 'unknown error' });
        return;
      }
      default:
        return;
    }
  }
}
