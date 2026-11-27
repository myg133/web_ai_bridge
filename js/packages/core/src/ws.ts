import type { CredentialType, InboundMessage, OutboundMessage, PageInfo, TrustLevel } from './protocol';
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
  /**
   * 是否把 clientId / sessionId 持久化到 localStorage，默认 true。
   *
   * 为什么需要：同一浏览器的多个标签页属于同一个用户、同一个对话。
   * 不持久化的话刷新就换新会话（工具表、历史全丢），
   * 多个标签页各自建会话还会导致「AI 只看到其中一个页面」。
   */
  persistSession?: boolean;
  /** 存储键前缀，默认 "aibridge"。多实例并存时可区分。 */
  storageKey?: string;
  /**
   * 请求的初始信任度。实际生效值会被服务端门禁收敛，
   * 以 page.ready 下发的 trustLevel 为准。
   */
  trustLevel?: TrustLevel;
  socketFactory?: SocketFactory;
  /** 重连初始退避（毫秒），默认 1000。 */
  reconnectBaseMs?: number;
  /** 重连最大退避（毫秒），默认 30000。 */
  reconnectMaxMs?: number;
  /** 心跳间隔（毫秒），默认 20000。 */
  pingIntervalMs?: number;
}

/** TrustState 是当前信任度状态。 */
export interface TrustState {
  /** 实际生效的信任度；未连接时为 null。 */
  level: TrustLevel | null;
  /** 站点门禁允许的最高信任度；未连接时为 null。 */
  ceiling: TrustLevel | null;
}

const TRUST_NAMES: Record<string, TrustLevel> = { guide: 1, assist: 2, act: 3 };

/** parseTrust 把协议里的字符串/数字收敛为 TrustLevel。 */
export function parseTrust(v: unknown): TrustLevel | null {
  if (typeof v === 'number' && v >= 1 && v <= 3) return v as TrustLevel;
  if (typeof v === 'string') {
    const n = TRUST_NAMES[v.trim().toLowerCase()];
    return n ?? null;
  }
  return null;
}

/** trustName 返回可读名称（供 UI 显示）。 */
export function trustName(level: TrustLevel): string {
  switch (level) {
    case 1:
      return 'guide';
    case 2:
      return 'assist';
    case 3:
      return 'act';
  }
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
  /** 本会话实际生效的信任度（由 page.ready / trust.changed 更新）。 */
  private trustLevel: TrustLevel | null = null;
  /** 站点门禁允许的最高信任度。 */
  private maxTrustLevel: TrustLevel | null = null;
  private trustListeners = new Set<(state: TrustState) => void>();

  private reregisterHooks: Array<() => void> = [];
  private superseding = false;
  /** pending 是连接建立前缓冲的上行消息。 */
  private pending: InboundMessage[] = [];
  /** subscribers 是 onMessage 的订阅集合，供协议扩展（如 ChatClient）复用同一条连接。 */
  private readonly subscribers = new Set<(msg: OutboundMessage) => void>();

  constructor(options: AiClientOptions, handlers: AiClientHandlers = {}) {
    this.opts = { ...options };
    this.factory = options.socketFactory ?? defaultSocketFactory;
    this.handlers = handlers;
    this.onInvoke = handlers.onInvoke;
    this.restoreSession();
  }

  /** storage() 返回可用的 localStorage（隐私模式/SSR 下可能没有）。 */
  private storage(): Storage | null {
    if (this.opts.persistSession === false) return null;
    try {
      if (typeof localStorage === 'undefined') return null;
      return localStorage;
    } catch {
      return null;
    }
  }

  /** tagStorage 返回本标签页独占的 storage（sessionStorage）。 */
  private tagStorage(): Storage | null {
    if (this.opts.persistSession === false) return null;
    try {
      if (typeof sessionStorage === 'undefined') return null;
      return sessionStorage;
    } catch {
      return null;
    }
  }

  private key(name: string): string {
    return `${this.opts.storageKey ?? 'aibridge'}.${name}`;
  }

  /**
   * restoreSession 从 localStorage 恢复 clientId 与 sessionId。
   *
   * clientId 必须稳定：服务端用它识别「同一个浏览器页面重连」，
   * 从而保留 pageId 与工具绑定。每次生成新 clientId 会让重连
   * 变成「新页面加入会话」，累积出一堆僵尸页面。
   */
  private restoreSession(): void {
    const st = this.storage();
    if (!st) return;
    try {
      // clientId 用 sessionStorage：每个标签页是独立的「页面」，
      // 共用 clientId 会让服务端把新标签页当成「同一页面重连」，
      // 后连的覆盖先连的，导致前一个标签页的工具失效。
      const ss = this.tagStorage();
      const savedClient = ss?.getItem(this.key('clientId'));
      if (savedClient) {
        this.opts.clientId = savedClient;
      } else {
        ss?.setItem(this.key('clientId'), this.opts.clientId);
      }
      // 显式传入的 sessionId 优先于存储值（用于「恢复历史对话」场景）
      if (!this.opts.sessionId) {
        const savedSession = st.getItem(this.key('sessionId'));
        if (savedSession) this.opts.sessionId = savedSession;
      }
    } catch {
      /* 忽略存储异常 */
    }
  }

  /** saveSession 持久化会话 id（page.ready 时调用）。 */
  private saveSession(sessionId: string): void {
    const st = this.storage();
    if (!st || !sessionId) return;
    try {
      st.setItem(this.key('sessionId'), sessionId);
    } catch {
      /* 忽略 */
    }
  }

  /**
   * clearSession 清除持久化的会话（用于「新建对话」）。
   *
   * 下次连接会自动新建会话。clientId 保留 —— 它标识「这个浏览器页面」。
   */
  clearSession(): void {
    const st = this.storage();
    if (!st) return;
    try {
      st.removeItem(this.key('sessionId'));
    } catch {
      /* 忽略 */
    }
    this.opts.sessionId = undefined;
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
        ...(this.opts.trustLevel ? { trustLevel: trustName(this.opts.trustLevel) } : {}),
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
        if (msg.sessionId) {
          this.opts.sessionId = msg.sessionId;
          this.saveSession(msg.sessionId);
        }
        this.applyTrust(msg.trustLevel, msg.maxTrustLevel);
        this.handlers.onReady?.(msg);
      } else if (msg.type === MessageType.ToolInvoke) {
        void this.onInvoke?.(msg);
      } else if (msg.type === MessageType.TrustChanged) {
        this.applyTrust(msg.trustLevel, msg.maxTrustLevel);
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

  /**
   * reportLog 把诊断信息上报到服务端（仅排查用）。
   *
   * 前端日志只在浏览器里，用户复制粘贴成本高；
   * 上报到服务端后运维可直接在日志里看到完整链路。
   */
  reportLog(msg: string, data?: unknown): void {
    this.send({
      type: MessageType.ClientLog,
      logMsg: msg,
      logData: data === undefined ? '' : String(JSON.stringify(data)).slice(0, 500),
    });
  }

  /** trustState 返回当前信任度状态（未连接时为 null 值）。 */
  trustState(): TrustState {
    return { level: this.trustLevel, ceiling: this.maxTrustLevel };
  }

  /**
   * options 返回门禁范围内可选的信任度档位。
   *
   * 这是「漏斗」的前端一侧：后端是门禁，前端只展示被允许的选项。
   * 例如门禁为 assist 时，只返回 guide/assist，act 不会出现在列表里。
   */
  trustOptions(): TrustLevel[] {
    const ceiling = this.maxTrustLevel ?? 3;
    const all: TrustLevel[] = [1, 2, 3];
    return all.filter((l) => l <= ceiling);
  }

  /**
   * setTrust 请求调整信任度（用户主动授权）。
   *
   * 服务端会再次收敛到门禁内，实际结果通过 onTrustChanged 回调返回。
   */
  setTrust(level: TrustLevel): void {
    // eslint-disable-next-line no-console
    console.log('[AIB] AiClient.setTrust', { level, before: this.trustState() });
    // 乐观更新：立即反映到本地状态并通知 UI。
    //
    // 不这样做的话，用户点按钮后到服务端回执之间会有一段「没反应」的窗口
    // （首次回合可能几百毫秒），体验上像按钮坏了。
    // 服务端随后回的 trust.changed 会以真实值校正（可能被门禁压低）。
    const clamped = Math.min(level, this.maxTrustLevel ?? 3) as TrustLevel;
    if (clamped !== this.trustLevel) {
      this.trustLevel = clamped;
      const state = this.trustState();
      this.trustListeners.forEach((fn) => fn(state));
    }
    const ok = this.rawSend({ type: MessageType.TrustSet, trustLevel: level });
    // eslint-disable-next-line no-console
    console.log('[AIB] trust.set 已发送', { ok, state: this.trustState() });
  }

  /** rawSend 发送并返回是否真的写入 socket（诊断用）。 */
  private rawSend(msg: InboundMessage): boolean {
    const socket = this.socket;
    if (!socket) {
      // eslint-disable-next-line no-console
      console.warn('[AIB] rawSend: socket 为空，消息被缓冲', msg.type);
      this.pending.push(msg);
      return false;
    }
    const rs = (socket as unknown as { readyState?: number }).readyState;
    if (rs === 0) {
      // eslint-disable-next-line no-console
      console.warn('[AIB] rawSend: socket CONNECTING，消息被缓冲', msg.type);
      this.pending.push(msg);
      return false;
    }
    socket.send(JSON.stringify(msg));
    return true;
  }

  /** onTrustChanged 订阅信任度变化，返回取消订阅函数。 */
  onTrustChanged(fn: (state: TrustState) => void): () => void {
    this.trustListeners.add(fn);
    return () => {
      this.trustListeners.delete(fn);
    };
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

  /** applyTrust 更新本地信任度状态并广播。 */
  private applyTrust(level: unknown, ceiling: unknown): void {
    const parsedLevel = parseTrust(level);
    const parsedCeiling = parseTrust(ceiling);
    let changed = false;
    if (parsedLevel !== null && parsedLevel !== this.trustLevel) {
      this.trustLevel = parsedLevel;
      changed = true;
    }
    if (parsedCeiling !== null && parsedCeiling !== this.maxTrustLevel) {
      this.maxTrustLevel = parsedCeiling;
      changed = true;
    }
    if (changed) {
      const state = this.trustState();
      this.trustListeners.forEach((fn) => fn(state));
    }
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
