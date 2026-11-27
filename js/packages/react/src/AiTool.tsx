import { createContext, useContext, useEffect, useMemo, useRef } from 'react';
import type { ReactNode } from 'react';
import type { Annotations, ToolResult } from '@ai-bridge/core';

/**
 * AI 工具上下文：由 <AiBridgeProvider> 提供。
 *
 * 组件不直接持有 WS 连接，而是从 context 取一个「注册器」，
 * 这样同一棵树里可以挂任意多个 <AiTool>，且便于测试替换。
 */
export interface ToolRegistrar {
  register(spec: {
    name: string;
    title?: string;
    description: string;
    inputSchema: Record<string, unknown>;
    annotations?: Annotations;
  }, handler: (args: Record<string, unknown>) => ToolResult | Promise<ToolResult>): void;
  unregister(name: string): void;
}

export interface AiToolProps {
  /** 全局唯一的工具名，建议 `domain.action` 形式。 */
  name: string;
  /** 给模型看的描述：写清「什么时候该调用」与副作用。 */
  description: string;
  /** 可选的短标题。 */
  title?: string;
  /** 参数的 JSON Schema。 */
  params: Record<string, unknown>;
  /** 副作用提示，供模型判断是否可自动调用。 */
  annotations?: Annotations;
  /**
   * 工具被调用时执行的真实业务逻辑。
   *
   * 这是本组件的核心价值：工具语义 = 业务动作，而不是「模拟点击某个按钮」。
   */
  onInvoke: (args: Record<string, unknown>) => ToolResult | Promise<ToolResult>;
  /**
   * 可选子节点。仅用于把 UI 与工具放在同一处便于阅读；
   * 组件不会对子节点做任何 DOM 操作（不做点击模拟）。
   */
  children?: ReactNode;
}

/**
 * <AiTool> 把一个业务动作声明为 AI 可调用的工具。
 *
 * 用法：
 *
 *   <AiTool
 *     name="order.submit"
 *     description="提交订单。仅当 SKU 与数量都已填写且用户明确要求下单时调用。"
 *     params={{ type: 'object', properties: { sku: { type: 'string' } }, required: ['sku'] }}
 *     onInvoke={async ({ sku }) => {
 *       const r = await api.createOrder({ sku });
 *       return { ok: true, data: { orderId: r.id } };
 *     }}
 *   />
 *
 * 注意：`onInvoke` 必须用 useCallback / useRef 稳定引用，或接受
 * 每次渲染重新注册 —— 组件内部用 ref 持有最新实现，避免频繁重注册。
 */
export function AiTool(props: AiToolProps): null {
  const { name, description, title, params, annotations, onInvoke } = props;

  // 用 ref 持有最新的 onInvoke，使 handler 引用稳定：
  // 避免因父组件重渲染导致工具被反复注销/注册（会造成 tool.register 抖动）。
  const handlerRef = useRef(onInvoke);
  handlerRef.current = onInvoke;

  // params / annotations 常以字面量传入，每次渲染都是新对象。
  // 用序列化后的字符串做依赖，避免无意义的注销/注册抖动。
  const paramsKey = useMemo(() => stableStringify(params), [params]);
  const annotationsKey = useMemo(() => stableStringify(annotations), [annotations]);

  // Context 通过模块级单例注入（见 AiBridgeProvider），
  // 这里通过 useToolRegistrar() 拿到注册器。
  const registrar = useToolRegistrar();

  useEffect(() => {
    if (!registrar) return;
    registrar.register(
      {
        name,
        title,
        description,
        inputSchema: params,
        ...(annotations ? { annotations } : {}),
      },
      (args) => handlerRef.current(args),
    );
    return () => registrar.unregister(name);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [registrar, name, title, description, paramsKey, annotationsKey]);

  // 只做声明，不渲染任何东西 —— 避免在宿主 DOM 里插入无意义的节点。
  return null;
}

/**
 * 取当前生效的工具注册器。
 *
 * 使用模块级变量而非 React context，理由：
 *   - <AiTool> 通常出现在很深的业务组件树里，层层传 context 噪声大；
 *   - 一个页面通常只有一个 AI-Bridge 实例，单例足够；
 *   - 便于在没有 Provider 的场景（如单元测试）直接注入。
 *
 * 若将来需要多实例并存，可改为真正的 Context，代价是每个 <AiTool>
 * 都必须位于某个 Provider 之下。
 */
/** stableStringify 递归排序 key 后序列化，使字面量对象可稳定比较。 */
function stableStringify(value: unknown): string {
  if (value === undefined) return 'undefined';
  const seen = new WeakSet<object>();
  const walk = (v: unknown): unknown => {
    if (v === null || typeof v !== 'object') return v;
    if (seen.has(v as object)) return '[circular]';
    seen.add(v as object);
    if (Array.isArray(v)) return v.map(walk);
    const out: Record<string, unknown> = {};
    for (const k of Object.keys(v as Record<string, unknown>).sort()) {
      out[k] = walk((v as Record<string, unknown>)[k]);
    }
    return out;
  };
  try {
    return JSON.stringify(walk(value));
  } catch {
    return String(value);
  }
}

/**
 * 工具注册器由 <AiBridgeProvider> 通过 Context 提供。
 *
 * 用 Context 而非模块级单例：多个 Provider 并存时（例如同一页面的
 * 两个独立 AI 面板）不会互相覆盖。
 */
export const ToolRegistrarContext = createContext<ToolRegistrar | null>(null);

/** useToolRegistrar 返回当前注册器（可能为 null）。 */
export function useToolRegistrar(): ToolRegistrar | null {
  return useContext(ToolRegistrarContext);
}
