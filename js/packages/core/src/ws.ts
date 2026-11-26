import type { CredentialType, InboundMessage, OutboundMessage, PageInfo } from './protocol';
import { MessageType } from './protocol';

/** 最小 WebSocket 抽象，便于测试时注入替身。 */
export interface WebSocketLike {
  send(data: string): void;
  close(code?: number, reason?: string): void;
  onopen: ((ev: unknown) => void) | null;
  onclose: ((ev: unknown) => void) | null;
  onerror: ((ev: unknown) => void) | null;
  onmessage: ((ev: { data: string }) => void) | null;
}

export type SocketFactory = (url: string) => WebSocketLike;

export interface AiClientOptions {
  url: string;
  clientId: string;
  /** 指定会话；为空则加入该用户当前活动会话。 */
  sessionId?: string;
  userToken?: string;
  credentialType?: CredentialType;
  capabilities?: string[];
  page?: PageInfo;
  socketFactory?: SocketFactory;
  /** 重连初始退避（毫秒），默认 1000。 */
  reconnectBaseMs?: number;
  /** 重连最大退避（毫秒），默认 30000。 */
  reconnectMaxMs?: number;
  /** 心跳间隔（毫秒），默认 20000。 */
  pingIntervalMs?: number;
}

export interface AiClientHandlers {
  onReady?: (msg: OutboundMessage) => void;
  onInvoke?: (msg: OutboundMessage) => void | Promise<void>;
  onMessage?: (msg: OutboundMessage) => void;
  onClose?: () => void;
  /** 服务端请求重推快照时调用。 */
  onSnapshotRequest?: (msg: OutboundMessage) => void;
}

const defaultSocketFactory: SocketFactory = (url) =>
  new WebSocket(url) as unknown as WebSocketLike;

/**
 * AiClient 维护到框架的 WebSocket 连接：
 * 负责 page.hello 握手、心跳、指数退避重连与消息分发。
 */
export class AiClient {
  private readonly opts: AiClientOptions;
  private readonly factory: SocketFactory;
  private socket: WebSocketLike | null = null;
  private closed = false;
  private attempt = 0;
  private pingTimer: ReturnType<typeof setInterval> | null = null;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;

  /** onInvoke 由 ToolHost 注入，用于处理下发的工具调用。 */
  onInvoke?: (msg: OutboundMessage) => void | Promise<void>;

  private readonly handlers: AiClientHandlers;
  private reregisterHooks: Array<() => void> = [];
  /** subscribers 是 onMessage 的订阅集合，供协议扩展（如 ChatClient）复用同一条连接。 */
  private readonly subscribers = new Set<(msg: OutboundMessage) => void>();

  constructor(options: AiClientOptions, handlers: AiClientHandlers = {}) {
    this.opts = options;
    this.factory = options.socketFactory ?? defaultSocketFactory;
    this.handlers = handlers;
    this.onInvoke = handlers.onInvoke;
  }

  /** connect 建立连接并发送 page.hello。 */
  connect(): void {
    if (this.closed) return;
    const socket = this.factory(this.opts.url);
    this.socket = socket;

    socket.onopen = () => {
      this.attempt = 0;
      this.send({
        type: MessageType.PageHello,
        clientId: this.opts.clientId,
        sessionId: this.opts.sessionId,
        userToken: this.opts.userToken,
        credentialType: this.opts.credentialType,
        capabilities: this.opts.capabilities ?? [],
        page: this.opts.page,
      });
      this.startPing();
      // 重连后服务端已重置该页面的工具表，必须重新注册。
      for (const hook of this.reregisterHooks) hook();
    };

    socket.onmessage = (ev) => {
      let msg: OutboundMessage;
      try {
        msg = JSON.parse(ev.data) as OutboundMessage;
      } catch {
        return;
      }
      if (msg.type === MessageType.PageReady) {
        // 服务端可能分配/纠正 sessionId，记录下来供重连使用
        if (msg.sessionId) this.opts.sessionId = msg.sessionId;
        this.handlers.onReady?.(msg);
      } else if (msg.type === MessageType.ToolInvoke) {
        void this.onInvoke?.(msg);
      } else if (msg.type === MessageType.SnapshotRequest) {
        this.handlers.onSnapshotRequest?.(msg);
      }
      this.handlers.onMessage?.(msg);
      this.subscribers.forEach((fn) => fn(msg));
    };

    socket.onclose = () => {
      this.stopPing();
      this.handlers.onClose?.();
      if (!this.closed) this.scheduleReconnect();
    };

    socket.onerror = () => {
      // onclose 紧随其后，重连统一在那里处理
    };
  }

  /** close 主动断开，不再重连。 */
  close(): void {
    this.closed = true;
    this.stopPing();
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    this.socket?.close();
    this.socket = null;
  }

  /** send 发送一条上行消息。 */
  send(msg: InboundMessage): void {
    this.socket?.send(JSON.stringify(msg));
  }

  /**
   * onMessage 订阅全部下行消息，返回取消订阅函数。
   *
   * 与构造参数里的 handlers.onMessage 不同，订阅者可以有多个。
   */
  onMessage(fn: (msg: OutboundMessage) => void): () => void {
    this.subscribers.add(fn);
    return () => {
      this.subscribers.delete(fn);
    };
  }

  /**
   * setReregister 注册重连后的回调。
   *
   * 多个模块可能都需要在重连后做事（ToolHost 要重发 tool.register，
   * 网页挂载层还要重扫 DOM 并上报快照），因此这里累加而不是覆盖。
   */
  setReregister(fn: (() => void) | undefined): void {
    if (!fn) {
      this.reregisterHooks = [];
      return;
    }
    this.reregisterHooks.push(fn);
  }

  /**
   * onSnapshotRequest 注册快照重推回调（可后置设置）。
   *
   * 服务端发 snapshot.request 时调用，页面应重新扫描并上报 snapshot.update。
   */
  onSnapshotRequest(fn: ((msg: OutboundMessage) => void) | undefined): void {
    this.handlers.onSnapshotRequest = fn;
  }

  /** connected 返回当前是否持有连接对象。 */
  connected(): boolean {
    return this.socket !== null;
  }

  private startPing(): void {
    this.stopPing();
    const interval = this.opts.pingIntervalMs ?? 20_000;
    this.pingTimer = setInterval(() => {
      this.send({ type: MessageType.Ping, ts: Date.now() });
    }, interval);
  }

  private stopPing(): void {
    if (this.pingTimer) {
      clearInterval(this.pingTimer);
      this.pingTimer = null;
    }
  }

  private scheduleReconnect(): void {
    const base = this.opts.reconnectBaseMs ?? 1000;
    const max = this.opts.reconnectMaxMs ?? 30_000;
    const delay = Math.min(base * 2 ** this.attempt, max);
    this.attempt += 1;
    this.reconnectTimer = setTimeout(() => this.connect(), delay);
  }
}
