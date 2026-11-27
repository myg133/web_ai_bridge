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
  /**
   * 租户站点标识。
   *
   * 服务端仍以 HTTP Origin 为主判据（见设计 §5.3）；本字段用于
   * 反向代理场景下 Origin 不可靠时的显式声明，作为参考值上行。
   */
  site?: string;
  /** 用户标识（会话隔离用）。与 userToken 分离，不要把 token 塞这里。 */
  userId?: string;
  userToken?: string;
  credentialType?: CredentialType;
  /** credentialType === 'header' 时的自定义头。 */
  credentialHeaders?: Record<string, string>;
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
  private superseding = false;
  /** pending 是连接建立前缓冲的上行消息。 */
  private pending: InboundMessage[] = [];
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
        site: this.opts.site,
        userId: this.opts.userId,
        userToken: this.opts.userToken,
        credentialType: this.opts.credentialType,
        credentialHeaders: this.opts.credentialHeaders,
        capabilities: this.opts.capabilities ?? [],
        page: this.opts.page,
      });
      this.startPing();
      // 先冲刷连接前缓冲的消息（多数是 page.hello 与 tool.register）
      this.flushPending();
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
      // 主动重连时旧 socket 已解除回调，这条分支不会被触发；
      // 若仍被触发（例如底层实现强行回调），靠此判断避免重复建连。
      if (this.socket !== socket) return;
      this.stopPing();
      this.handlers.onClose?.();
      // 连上又断开：缓冲里可能残留未发消息。清空以免在下次连接
      // 乱序重放（reregister 钩子会重新生成当前状态）。
      this.pending = [];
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
  /**
   * send 发送一条上行消息。
   *
   * 连接尚未 OPEN 时（CONNECTING）**缓冲**而不是直接写 socket：
   * 浏览器规范要求 CONNECTING 状态下 send() 抛 InvalidStateError，
   * 而调用方（React effect、mountAi 的 sync、embed 的自动挂载）
   * 往往在 connect() 之后立刻 send。若不缓冲，这会在 React effect 里
   * 抛错并卸载整棵组件树，或让一行 <script> 接入直接失效。
   */
  send(msg: InboundMessage): void {
    const socket = this.socket;
    if (!socket) {
      // 尚未 connect()：缓冲，等 onopen 后统一冲刷
      this.pending.push(msg);
      return;
    }
    // 浏览器 WebSocket 在 CONNECTING 时 send 会抛；FakeSocket 无此限制。
    const state = (socket as unknown as { readyState?: number }).readyState;
    if (state === 0 /* CONNECTING */) {
      this.pending.push(msg);
      return;
    }
    socket.send(JSON.stringify(msg));
  }

  /** flushPending 在 onopen 后把缓冲的消息按序冲刷出去。 */
  private flushPending(): void {
    const socket = this.socket;
    if (!socket) return;
    const queued = this.pending;
    this.pending = [];
    for (const msg of queued) {
      try {
        socket.send(JSON.stringify(msg));
      } catch {
        // 极端情况（刚 open 又立刻关闭）：停止冲刷，剩余消息丢弃。
        // 重连后调用方会通过 reregister 钩子重建状态。
        break;
      }
    }
  }

  /** setUserToken 更新凭证值（下次连接生效）。 */
  setUserToken(token: string | undefined): void {
    this.opts.userToken = token;
  }

  /** setUserId 更新用户标识（下次连接生效）。 */
  setUserId(userId: string | undefined): void {
    this.opts.userId = userId;
  }

  /** setCredentialType 更新凭证类型（下次连接生效）。 */
  setCredentialType(type: CredentialType | undefined): void {
    this.opts.credentialType = type;
  }

  /**
   * reconnect 主动断开并立即重连。
   *
   * 用于凭证变更等需要重新握手（page.hello 携带 token）的场景。
   * 与断线自动重连不同，这里不累加退避计数。
   */
  reconnect(): void {
    if (this.closed) return;
    this.stopPing();

    // 先把旧连接摘干净再建新连接。
    // 只调 socket.close() 是不够的：它的 onclose 是异步投递的，
    // 届时会触发 scheduleReconnect() 再开一条，导致两条连接并存
    // （流式文本因此重复渲染）。这里显式解除回调并标记为主动关闭。
    const old = this.socket;
    this.socket = null;
    this.superseding = old !== null;
    if (old) {
      old.onopen = null;
      old.onclose = null;
      old.onerror = null;
      old.onmessage = null;
      old.close();
    }
    this.superseding = false;

    this.attempt = 0;
    this.connect();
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
