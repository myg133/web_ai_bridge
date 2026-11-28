import { AiClient, ChatClient, ToolHost } from '@ai-bridge/core';
import type {
  CredentialType,
  PageToolSpec,
  ToolResult,
  TrustLevel,
  TrustState,
  WebSocketLike,
} from '@ai-bridge/core';
import type { MountedAi, MountOptions } from '@ai-bridge/dom';
import { mountAi } from '@ai-bridge/dom';

/**
 * AiBridgeConfig 是**框架无关**的接入配置。
 *
 * 所有 UI 框架适配包（react / svelte / vue / solid …）都从这里出发，
 * 各自只负责「把 handle 接到自己的生命周期上」，不再重复实现连接逻辑。
 */
export interface AiBridgeConfig {
  /** WebSocket 端点，如 wss://ai-bridge.example.com/ws。 */
  wsUrl: string;
  /** 租户站点标识。服务端仍以 HTTP Origin 为主判据，此处是反向代理下的显式声明。 */
  site?: string;
  /** 用户标识（会话隔离用）。**不要**把 token 塞这里。 */
  userId?: string;
  /** 凭证值（bearer token 或 cookie 串）。 */
  token?: string;
  credentialType?: CredentialType;
  credentialHeaders?: Record<string, string>;
  /** 能力标签，随 page.hello 上报。适配包会自动追加自己的框架名。 */
  capabilities?: string[];
  /** 页面路由，默认 location.pathname。 */
  route?: string;
  /** 页面标题，默认 document.title。 */
  title?: string;
  /** 页面 URL / origin（外链嵌入场景需要显式声明）。 */
  pageUrl?: string;
  pageOrigin?: string;
  /**
   * 这一项适配包会自动填成框架名（'react' / 'svelte' / …），
   * 也可显式覆盖。
   */
  framework?: string;
  /** 自定义 clientId；省略时自动生成 `aib-<随机>`。 */
  clientId?: string;
  /** 覆盖 WS 构造（测试 / SSR 注入）。 */
  socketFactory?: (url: string) => WebSocketLike;
  /** 是否持久化 clientId / sessionId，默认 true。 */
  persistSession?: boolean;
  /** 存储键前缀。 */
  storageKey?: string;
  /** 初始信任度请求值（服务端会收敛）。 */
  trustLevel?: TrustLevel;
  /**
   * 是否跳过 DOM 能力挂载，默认 false。
   *
   * true 时只提供「声明式工具」通道（defineTool / <AiTool>），
   * 不注入 click/fill 这类原子原语 —— 适合纯业务语义化的项目。
   */
  headless?: boolean;
  /** DOM 能力相关（headless 为 false 时生效）。 */
  dom?: Pick<
    MountOptions,
    'root' | 'maxElements' | 'observe' | 'observeDebounceMs' | 'reportSnapshot' | 'epoch'
  >;
}

/** AiBridgeState 是 UI 通常关心的三件事。 */
export interface AiBridgeState {
  /** 是否已收到 page.ready。 */
  ready: boolean;
  /** 当前信任度。 */
  trust: TrustState;
  /** 最近一次错误消息；无错误为 null。 */
  error: string | null;
}

/** AiBridgeHandle 是框架无关的连接句柄。 */
export interface AiBridgeHandle {
  client: AiClient;
  chat: ChatClient;
  host: ToolHost;
  /** DOM 能力；headless 时为 null。 */
  dom: MountedAi | null;
  /** state 取当前状态快照。 */
  state(): AiBridgeState;
  /**
   * subscribe 订阅状态变化，返回取消订阅函数。
   *
   * 契约：订阅时**立即推送一次**当前状态 —— 这样 Svelte 的 writable、
   * React 的 useState 初始化、Vue 的 ref 初始化都能用同一套写法。
   */
  subscribe(fn: (s: AiBridgeState) => void): () => void;
  /** trustOptions 返回门禁内可选档位。 */
  trustOptions(): TrustLevel[];
  /** setTrust 用户主动授权（服务端会再收敛到门禁内）。 */
  setTrust(level: TrustLevel): void;
  /** onTrust 订阅信任度变化。 */
  onTrust(fn: (s: TrustState) => void): () => void;
  /** sync 重新扫描 DOM 并同步工具表。 */
  sync(): void;
  /**
   * defineTool 注册一个工具，返回撤销函数。
   *
   * 与 host.defineTool 的区别：这里返回值是幂等的撤销函数，
   * 适配包只需在组件卸载时调用它，无需自己判断引用计数。
   */
  defineTool(spec: PageToolSpec, handler: ToolHandler): () => void;
  /**
   * connect 运行时更换凭证并重连。
   *
   * 外链嵌入场景用：宿主应用在 SPA 内登录后 token 才就绪，
   * 此时需要更新凭证 —— 只改本地字段不重连的话 page.hello 不会带上新值。
   */
  connect(next: {
    token?: string;
    userId?: string;
    credentialType?: CredentialType;
  }): void;
  /** dispose 断开连接并清理全部工具（幂等）。 */
  dispose(): void;
}

export type ToolHandler = (args: Record<string, unknown>) => ToolResult | Promise<ToolResult>;

const CLOSED_MARKER = Symbol('aib-disposed');

/**
 * createBridge 创建框架无关的桥接句柄。
 *
 * 这是所有适配包的唯一入口。设计要点：
 *
 * 1. **同步返回** —— 连接在后台建立，未连上时工具注册会排队
 *    （AiClient 内部有 pending 缓冲）。
 * 2. **dispose 幂等** —— 适配包的清理逻辑可能被触发多次
 *    （React 严格模式双调用、Svelte 热更新等）。
 * 3. **dispose 先注销工具再断开** —— 顺序颠倒会让 unregister 帧
 *    发不出去，服务端保留幽灵工具（三处独立实现都踩过这个坑）。
 */
export function createBridge(config: AiBridgeConfig): AiBridgeHandle {
  const {
    wsUrl,
    site,
    userId,
    token,
    credentialType = 'bearer',
    credentialHeaders,
    capabilities = [],
    route,
    title,
    framework,
    clientId,
    socketFactory,
    persistSession,
    storageKey,
    trustLevel,
    headless = false,
    dom: domOpts,
  } = config;

  const client = new AiClient({
    url: wsUrl,
    clientId: clientId ?? `aib-${Math.random().toString(36).slice(2, 10)}`,
    ...(site ? { site } : {}),
    ...(userId ? { userId } : {}),
    ...(token ? { userToken: token } : {}),
    ...(credentialHeaders ? { credentialHeaders } : {}),
    credentialType,
    // 框架名进 capabilities，服务端可据此裁剪工具表或做路由决策
    capabilities: framework ? [...capabilities, framework] : capabilities,
    page: {
      route: route ?? (typeof location !== 'undefined' ? location.pathname : undefined),
      title: title ?? (typeof document !== 'undefined' ? document.title : undefined),
      ...(config.pageUrl ?? (typeof location !== 'undefined' ? location.href : undefined)
        ? { url: config.pageUrl ?? location.href }
        : {}),
      ...(config.pageOrigin ?? (typeof location !== 'undefined' ? location.origin : undefined)
        ? { origin: config.pageOrigin ?? location.origin }
        : {}),
    },
    ...(persistSession !== undefined ? { persistSession } : {}),
    ...(storageKey !== undefined ? { storageKey } : {}),
    ...(trustLevel !== undefined ? { trustLevel } : {}),
    ...(socketFactory ? { socketFactory } : {}),
  });

  const host = new ToolHost({ client });
  host.start();
  const chat = new ChatClient({ client });

  let dom: MountedAi | null = null;
  if (!headless) {
    dom = mountAi({
      client,
      host,
      ...(domOpts?.root !== undefined
        ? { root: domOpts.root }
        : typeof document !== 'undefined'
          ? { root: document.body }
          : {}),
      ...(domOpts?.maxElements !== undefined ? { maxElements: domOpts.maxElements } : {}),
      ...(route !== undefined ? { route } : {}),
      ...(title !== undefined ? { title } : {}),
      ...(domOpts?.epoch !== undefined ? { epoch: domOpts.epoch } : {}),
      ...(domOpts?.observe !== undefined ? { observe: domOpts.observe } : {}),
      ...(domOpts?.observeDebounceMs !== undefined
        ? { observeDebounceMs: domOpts.observeDebounceMs }
        : {}),
      ...(domOpts?.reportSnapshot !== undefined
        ? { reportSnapshot: domOpts.reportSnapshot }
        : {}),
    } as MountOptions);
  }

  // ---- 状态跟踪 ----
  let state: AiBridgeState = { ready: false, trust: client.trustState(), error: null };
  const listeners = new Set<(s: AiBridgeState) => void>();

  const emit = (patch: Partial<AiBridgeState>): void => {
    state = { ...state, ...patch };
    listeners.forEach((fn) => fn(state));
  };

  const unsubTrust = client.onTrustChanged((t) => emit({ trust: t }));
  const unsubMsg = client.onMessage((msg) => {
    if (msg.type === 'page.ready') emit({ ready: true, error: null });
    else if (msg.type === 'chat.error') emit({ error: msg.message });
  });

  client.connect();

  let disposed = false;

  const handle: AiBridgeHandle = {
    client,
    chat,
    host,
    dom,
    state() {
      return state;
    },
    subscribe(fn) {
      listeners.add(fn);
      fn(state); // 立即推一次当前值
      return () => {
        listeners.delete(fn);
      };
    },
    trustOptions() {
      return client.trustOptions();
    },
    setTrust(level) {
      if (disposed) return;
      client.setTrust(level);
    },
    onTrust(fn) {
      return client.onTrustChanged(fn);
    },
    sync() {
      if (disposed) return;
      dom?.sync();
    },
    connect(next) {
      if (disposed) return;
      if (next.token !== undefined) client.setUserToken(next.token);
      if (next.userId !== undefined) client.setUserId(next.userId);
      if (next.credentialType !== undefined) client.setCredentialType(next.credentialType);
      // 凭证变化需重连才能生效（page.hello 携带 token）
      client.reconnect();
    },
    defineTool(spec, handler) {
      if (disposed) return () => {};
      // acquireTool 而非 defineTool：每次调用都计一次引用，
      // 这样两个组件声明同名工具时，先卸载的一方不会连坐。
      const release = host.acquireTool(spec, handler);
      host.syncTools();
      return () => {
        release();
        if (!disposed) host.syncTools();
      };
    },
    dispose() {
      // 幂等：React 严格模式下 effect 清理会双调用
      if (disposed) return;
      disposed = true;

      unsubTrust();
      unsubMsg();
      listeners.clear();

      // 顺序关键：先注销工具再断开，否则 unregister 帧发不出去
      for (const name of host.registeredToolNames()) host.removeTool(name);
      host.syncTools();

      dom?.dispose();
      client.close();
    },
  };

  // 供测试断言 dispose 幂等
  Object.defineProperty(handle, CLOSED_MARKER, { value: () => disposed });
  return handle;
}

/** isDisposed 是测试辅助：判断句柄是否已释放。 */
export function isDisposed(handle: AiBridgeHandle): boolean {
  const fn = (handle as unknown as Record<symbol, () => boolean>)[CLOSED_MARKER];
  return typeof fn === 'function' ? fn() : false;
}
