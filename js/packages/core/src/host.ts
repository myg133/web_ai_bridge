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

  constructor(options: ToolHostOptions) {
    this.client = options.client;
  }

  /** defineTool 注册（或覆盖）一个页面工具。 */
  defineTool(spec: PageToolSpec, handler: ToolHandler): void {
    this.specs.set(spec.name, spec);
    this.handlers.set(spec.name, handler);
  }

  /** removeTool 移除一个页面工具，并通知服务端撤销。 */
  removeTool(name: string): void {
    this.specs.delete(name);
    this.handlers.delete(name);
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
