import { AiClient, ChatClient, ToolHost } from '@ai-bridge/core';
import type { CredentialType, WebSocketLike, TrustState, TrustLevel } from '@ai-bridge/core';
import type { MountedAi, MountOptions } from '@ai-bridge/dom';
import { mountAi } from '@ai-bridge/dom';

export interface AiBridgeOptions extends Partial<MountOptions> {
  /** WebSocket 端点。 */
  wsUrl: string;
  /** 站点标识。 */
  site?: string;
  /** 用户标识（会话隔离用）。不要把 token 塞这里。 */
  userId?: string;
  /** 凭证值（bearer token 或 cookie 串）。 */
  token?: string;
  credentialType?: CredentialType;
  credentialHeaders?: Record<string, string>;
  capabilities?: string[];
  /** 覆盖 WS 构造（测试用）。 */
  socketFactory?: (url: string) => WebSocketLike;
  /** 自定义 clientId（多实例并存时用）。 */
  clientId?: string;
  /**
   * 是否跳过 DOM 能力挂载，默认 false。
   *
   * true 时只提供「声明式工具」通道（<AiTool> / defineTool），
   * 不注入 click/fill 这类原子原语 —— 适合纯业务语义化的项目。
   */
  headless?: boolean;
}

/**
 * AiBridgeHandle 是 Svelte 集成的主入口对象。
 *
 * 与 React 版的差异：Svelte 没有「Provider + context」这种隐式依赖注入，
 * 因此这里返回一个**显式句柄**，由调用方放进 store / rune / 模块单例。
 * 好处是 SSR 友好（不依赖组件树）且易测试。
 */
export interface AiBridgeHandle {
  client: AiClient;
  chat: ChatClient;
  host: ToolHost;
  /** dom 能力（形态 B）；headless 为 false 时可用。 */
  dom: MountedAi | null;
  /** trustState 当前信任度。 */
  trust(): TrustState;
  /** setTrust 用户主动授权（服务端会再收敛到门禁内）。 */
  setTrust(level: TrustLevel): void;
  /** onTrust 订阅信任度变化。 */
  onTrust(fn: (s: TrustState) => void): () => void;
  /** sync 重新扫描 DOM 并同步工具表。 */
  sync(): void;
  /** dispose 断开连接并清理全部工具。 */
  dispose(): void;
}

export interface ConnectResult extends AiBridgeHandle {}

/**
 * connect 建立到框架的连接，并可选挂载 DOM 能力。
 *
 * 典型用法（Svelte 5）：
 *   const ai = $state(connect({ wsUrl, userId, token }))
 *   onDestroy(() => ai.dispose())
 *
 * 注意 connect 是**同步**返回的：连接在后台建立，未连上时工具注册会排队
 * （AiClient 内部有 pending 缓冲）。这与 React 版行为一致。
 */
export function connect(opts: AiBridgeOptions): AiBridgeHandle {
  const {
    wsUrl,
    site,
    userId,
    token,
    credentialType = 'bearer',
    credentialHeaders,
    capabilities = ['svelte'],
    socketFactory,
    clientId,
    // MountOptions 部分
    root,
    maxElements,
    route,
    title,
    epoch,
    observe,
    observeDebounceMs,
    reportSnapshot,
    headless = false,
  } = opts;

  const client = new AiClient({
    url: wsUrl,
    clientId: clientId ?? `svelte-${Math.random().toString(36).slice(2, 10)}`,
    ...(site ? { site } : {}),
    ...(userId ? { userId } : {}),
    ...(token ? { userToken: token } : {}),
    ...(credentialHeaders ? { credentialHeaders } : {}),
    credentialType,
    capabilities,
    page: {
      route: route ?? (typeof location !== 'undefined' ? location.pathname : undefined),
      title: title ?? (typeof document !== 'undefined' ? document.title : undefined),
    },
    ...(socketFactory ? { socketFactory } : {}),
  });

  const host = new ToolHost({ client });
  host.start();
  const chat = new ChatClient({ client });

  let dom: MountedAi | null = null;
  if (!headless && root !== null) {
    dom = mountAi({
      client,
      host,
      root: root ?? (typeof document !== 'undefined' ? document.body : undefined),
      ...(maxElements !== undefined ? { maxElements } : {}),
      ...(route !== undefined ? { route } : {}),
      ...(title !== undefined ? { title } : {}),
      ...(epoch !== undefined ? { epoch } : {}),
      ...(observe !== undefined ? { observe } : {}),
      ...(observeDebounceMs !== undefined ? { observeDebounceMs } : {}),
      ...(reportSnapshot !== undefined ? { reportSnapshot } : {}),
    });
  }

  client.connect();

  return {
    client,
    chat,
    host,
    dom,
    trust() {
      return client.trustState();
    },
    setTrust(level) {
      client.setTrust(level);
    },
    onTrust(fn) {
      return client.onTrustChanged(fn);
    },
    sync() {
      dom?.sync();
    },
    dispose() {
      // 顺序：先注销工具再断开，否则 unregister 帧发不出去，
      // 服务端会保留幽灵工具（与 React 版踩过同一个坑）。
      for (const name of host.registeredToolNames()) host.removeTool(name);
      host.syncTools();
      dom?.dispose();
      client.close();
    },
  };
}
