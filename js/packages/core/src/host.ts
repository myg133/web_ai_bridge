import type { InboundMessage, OutboundMessage, PageToolSpec, ToolResult } from './protocol';
import { ErrorCode, MessageType } from './protocol';
import type { AiClient } from './ws';

export type ToolHandler = (args: Record<string, unknown>) => ToolResult | Promise<ToolResult>;

export interface ToolHostOptions {
  client: AiClient;
}

/**
 * ToolHost 在浏览器侧承载页面工具：
 * 维护本地工具表，响应框架下发的 tool.invoke，并把结果回传。
 */
export class ToolHost {
  private readonly client: AiClient;
  private readonly handlers = new Map<string, ToolHandler>();
  private readonly specs = new Map<string, PageToolSpec>();
  /**
   * 同名工具的引用计数。
   *
   * 多个组件可能声明同名工具（例如同一工具在页面多处出现）。
   * 若不做引用计数，其中一个卸载就会把仍存活的另一个一起摘掉。
   */
  private readonly refcount = new Map<string, number>();

  constructor(options: ToolHostOptions) {
    this.client = options.client;
  }

  /** defineTool 注册（或覆盖）一个页面工具。 */
  defineTool(spec: PageToolSpec, handler: ToolHandler): void {
    // 首次注册才累加；重复定义（同一持有者重渲染）不应重复计数。
    if (!this.handlers.has(spec.name)) {
      this.refcount.set(spec.name, (this.refcount.get(spec.name) ?? 0) + 1);
    }
    this.specs.set(spec.name, spec);
    this.handlers.set(spec.name, handler);
  }

  /**
   * releaseTool 减少同名工具的引用计数；归零时才真正移除。
   *
   * 与 removeTool 的区别：removeTool 是强制移除（用于明确的清理），
   * releaseTool 用于组件卸载 —— 只有当没有其他持有者时才下掉工具。
   */
  releaseTool(name: string): void {
    const n = (this.refcount.get(name) ?? 1) - 1;
    if (n > 0) {
      this.refcount.set(name, n);
      return;
    }
    this.refcount.delete(name);
    this.removeTool(name);
  }

  /** removeTool 移除一个页面工具，并通知服务端撤销。 */
  removeTool(name: string): void {
    this.specs.delete(name);
    this.handlers.delete(name);
    this.refcount.delete(name);
    this.client.send({ type: MessageType.ToolUnregister, names: [name] });
  }

  /** registeredToolNames 返回已注册的工具名。 */
  registeredToolNames(): string[] {
    return [...this.handlers.keys()];
  }

  /** start 开始响应框架下发的工具调用，并注册重连后的自动重新注册。 */
  start(): void {
    this.client.onInvoke = (msg) => this.handleInvoke(msg);
    // 重连后服务端分配新 pageId、工具表被重置，必须重发 tool.register。
    // 放在 core 里，让直接使用 AiClient + ToolHost 的接入方也自动生效。
    this.client.setReregister(() => this.syncTools());
  }

  /** syncTools 把当前注册的工具同步给框架。 */
  syncTools(): void {
    this.client.send({
      type: MessageType.ToolRegister,
      tools: [...this.specs.values()],
    });
  }

  private async handleInvoke(msg: OutboundMessage): Promise<void> {
    const invokeId = msg.invokeId;
    if (!invokeId) return;

    const name = msg.name ?? '';
    const handler = this.handlers.get(name);
    if (!handler) {
      this.reply(invokeId, {
        ok: false,
        error: {
          code: ErrorCode.InvalidTool,
          message: `no handler for tool ${name}`,
          retriable: false,
        },
      });
      return;
    }

    try {
      const args = (msg.args ?? {}) as Record<string, unknown>;
      const result = await handler(args);
      this.reply(invokeId, result);
    } catch (err) {
      this.reply(invokeId, {
        ok: false,
        error: {
          code: ErrorCode.ToolError,
          message: err instanceof Error ? err.message : String(err),
          retriable: false,
        },
      });
    }
  }

  private reply(invokeId: string, result: ToolResult): void {
    const msg: InboundMessage = { type: MessageType.ToolResult, invokeId, result };
    this.client.send(msg);
  }
}
