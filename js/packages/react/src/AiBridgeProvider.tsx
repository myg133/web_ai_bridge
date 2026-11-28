'use client';

import { createContext, useContext, useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import type { AiBridgeHandle } from '@ai-bridge/lifecycle';
import { createBridge } from '@ai-bridge/lifecycle';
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
  credentialType?: 'bearer' | 'cookie' | 'header';
  /** 自定义凭证头（credentialType === 'header' 时使用）。 */
  credentialHeaders?: Record<string, string>;
  /** 页面路由，默认 location.pathname。 */
  route?: string;
  /** 页面标题，默认 document.title。 */
  title?: string;
  /** 覆盖 WS 构造（测试用）。 */
  socketFactory?: (url: string) => WebSocketLike;
  /** 是否跳过 DOM 能力挂载（只要声明式工具时用）。 */
  headless?: boolean;
  children?: ReactNode;
}

/** 与 core 的 WebSocketLike 对齐（此处避免额外 import 影响 tree-shaking）。 */
type WebSocketLike = {
  send(data: string): void;
  close(): void;
  onopen: ((ev: unknown) => void) | null;
  onclose: ((ev: unknown) => void) | null;
  onerror: ((ev: unknown) => void) | null;
  onmessage: ((ev: { data: string }) => void) | null;
};

/** AiBridgeContextValue 是向下提供的连接句柄。 */
export interface AiBridgeContextValue {
  /** 框架无关的句柄；连接逻辑在 @ai-bridge/lifecycle。 */
  handle: AiBridgeHandle;
  /** 兼容旧 API：client / chat / host 仍可直接取用。 */
  client: AiBridgeHandle['client'];
  chat: AiBridgeHandle['chat'];
  host: AiBridgeHandle['host'];
}

export const AiBridgeContext = createContext<AiBridgeContextValue | null>(null);

/**
 * <AiBridgeProvider> 建立连接并向下提供工具注册器与聊天句柄。
 *
 * 它只负责「连接 + 工具注册通道」，不渲染任何 UI ——
 * 聊天界面由 <AiChatPanel> 或你自己的组件消费。
 *
 * 连接逻辑本身在 @ai-bridge/lifecycle（框架无关），
 * 本组件只做 React 生命周期绑定。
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
    headless,
    children,
  } = props;

  const [ctx, setCtx] = useState<AiBridgeContextValue | null>(null);
  // 用于丢弃过期的连接（快速切换 wsUrl 时的竞态）
  const generation = useRef(0);

  // 对象类型的 props 用序列化做依赖，避免内联字面量导致反复重连
  const headersKey = credentialHeaders ? JSON.stringify(credentialHeaders) : '';

  useEffect(() => {
    const gen = ++generation.current;

    // 连接、工具注册、dispose 顺序全部在 lifecycle 里实现，
    // 本组件不重复这些逻辑（曾经的重复实现各自踩过同样的坑）。
    const handle = createBridge({
      wsUrl,
      framework: 'react',
      ...(site ? { site } : {}),
      ...(userId ? { userId } : {}),
      ...(token ? { token } : {}),
      ...(credentialHeaders ? { credentialHeaders } : {}),
      credentialType,
      route,
      title,
      ...(socketFactory ? { socketFactory } : {}),
      ...(headless !== undefined ? { headless } : {}),
    });

    setCtx({ handle, client: handle.client, chat: handle.chat, host: handle.host });

    return () => {
      // handle.dispose 内部已是幂等且保证「先注销工具再断开」
      handle.dispose();
      // 只清理自己这一代
      if (generation.current === gen) setCtx(null);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [wsUrl, site, userId, token, credentialType, route, title, socketFactory, headless, headersKey]);

  const registrar: ToolRegistrar | null = useMemo(() => {
    if (!ctx) return null;
    // releases 存在 useMemo 作用域内，而非模块级 ——
    // 多 Provider 并存时各自的工具表互不干扰。
    const releases = new Map<string, () => void>();
    return {
      register(spec, handler) {
        // handle.defineTool 返回幂等的撤销函数（内部走引用计数，
        // 同名工具被多个组件声明时先卸载的不会连坐）。
        const release = ctx.handle.defineTool(
          {
            name: spec.name,
            ...(spec.title ? { title: spec.title } : {}),
            description: spec.description,
            inputSchema: spec.inputSchema,
            ...(spec.annotations ? { annotations: spec.annotations } : {}),
          },
          handler,
        );
        releases.set(spec.name, release);
      },
      unregister(name) {
        const release = releases.get(name);
        if (release) {
          release();
          releases.delete(name);
          return;
        }
        // 兜底：没有记录时按引用计数释放
        ctx.host.releaseTool(name);
        ctx.host.syncTools();
      },
    };
  }, [ctx]);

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
