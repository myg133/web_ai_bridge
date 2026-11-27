import { createContext, useContext, useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { AiClient, ChatClient, ToolHost } from '@ai-bridge/core';
import type { CredentialType, WebSocketLike } from '@ai-bridge/core';
import type { ToolRegistrar } from './AiTool';
import { ToolRegistrarContext } from './AiTool';

export interface AiBridgeProviderProps {
  /** WebSocket 端点，如 wss://ai-bridge.example.com/ws。 */
  wsUrl: string;
  /** 租户站点标识。 */
  site?: string;
  /** 用户标识（会话隔离用）。**不要**把 token 塞这里。 */
  userId?: string;
  /** 凭证值（bearer token 或 cookie 串）。 */
  token?: string;
  credentialType?: CredentialType;
  /** 自定义凭证头（credentialType === 'header' 时使用）。 */
  credentialHeaders?: Record<string, string>;
  /** 页面路由，默认 location.pathname。 */
  route?: string;
  /** 页面标题，默认 document.title。 */
  title?: string;
  /** 覆盖 WS 构造（测试用）。 */
  socketFactory?: (url: string) => WebSocketLike;
  children?: ReactNode;
}

export interface AiBridgeContextValue {
  client: AiClient;
  chat: ChatClient;
  host: ToolHost;
}

/** 连接句柄的 Context（与工具注册器分开：前者可能为 null）。 */
export const AiBridgeContext = createContext<AiBridgeContextValue | null>(null);

/**
 * <AiBridgeProvider> 建立并持有到框架的连接，向下提供工具注册器与聊天句柄。
 *
 * 它只负责「连接 + 工具注册通道」，不渲染任何 UI ——
 * 聊天界面由 <AiChatPanel> 或你自己的组件消费。
 *
 * 关键设计：业务 UI 不因 AI 未连接而消失。连接建立前 children 照常渲染，
 * 只是 <AiTool> 的注册会等到就绪后才生效。
 */
export function AiBridgeProvider(props: AiBridgeProviderProps): ReactNode {
  const {
    wsUrl,
    site,
    userId,
    token,
    credentialType = 'bearer',
    credentialHeaders,
    route,
    title,
    socketFactory,
    children,
  } = props;

  const [ctx, setCtx] = useState<AiBridgeContextValue | null>(null);
  // 用于丢弃过期的连接（快速切换 wsUrl 时的竞态）
  const generation = useRef(0);

  // 对象类型的 props 用序列化做依赖，避免内联字面量导致反复重连
  const headersKey = credentialHeaders ? JSON.stringify(credentialHeaders) : '';

  useEffect(() => {
    const gen = ++generation.current;

    const client = new AiClient({
      url: wsUrl,
      clientId: `react-${Math.random().toString(36).slice(2, 10)}`,
      ...(site ? { site } : {}),
      ...(userId ? { userId } : {}),
      ...(token ? { userToken: token } : {}),
      ...(credentialHeaders ? { credentialHeaders } : {}),
      credentialType,
      capabilities: ['react'],
      page: {
        route: route ?? (typeof location !== 'undefined' ? location.pathname : undefined),
        title: title ?? (typeof document !== 'undefined' ? document.title : undefined),
      },
      ...(socketFactory ? { socketFactory } : {}),
    });

    const host = new ToolHost({ client });
    host.start();
    const chat = new ChatClient({ client });

    client.connect();
    setCtx({ client, chat, host });

    return () => {
      // 先尝试注销本实例注册过的全部工具，再断开连接。
      // 顺序颠倒会让 unregister 帧发不出去，服务端保留幽灵工具。
      // （ToolHost 的卸载由各 <AiTool> 的 effect 触发，但 React 的
      //  父子 effect 清理顺序不保证，因此这里兜底全量注销。）
      for (const name of host.registeredToolNames()) {
        host.removeTool(name);
      }
      host.syncTools();
      client.close();
      // 只清理自己这一代
      if (generation.current === gen) setCtx(null);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [wsUrl, site, userId, token, credentialType, route, title, socketFactory, headersKey]);

  const registrar: ToolRegistrar | null = useMemo(() => ctx
    ? {
        register(spec, handler) {
          ctx.host.defineTool(
            {
              name: spec.name,
              ...(spec.title ? { title: spec.title } : {}),
              description: spec.description,
              inputSchema: spec.inputSchema,
              ...(spec.annotations ? { annotations: spec.annotations } : {}),
            },
            handler,
          );
          // 每次注册后同步，保证服务端看到最新工具表
          ctx.host.syncTools();
        },
        unregister(name) {
          // 用 releaseTool 而非 removeTool：同名工具可能有多个持有者，
          // 只有一个卸载时不应把仍存活的另一个一起摘掉。
          ctx.host.releaseTool(name);
        },
      }
    : null, [ctx]);

  return (
    <AiBridgeContext.Provider value={ctx}>
      <ToolRegistrarContext.Provider value={registrar}>{children}</ToolRegistrarContext.Provider>
    </AiBridgeContext.Provider>
  );
}

/** useAiBridge 返回连接句柄；未连接时为 null。 */
export function useAiBridge(): AiBridgeContextValue | null {
  return useContext(AiBridgeContext);
}
