import type { AiClient, ChatClient } from '@ai-bridge/core';
import { createBridge } from '@ai-bridge/lifecycle';
import type { EmbedConfig } from './config';
import { bindChat, createWidget, dlog, setLogReporter } from './widget';
import type { Widget } from './widget';

/**
 * 形态 C 的主装配：贴一行 <script src=".../embed.js"> 即可工作。
 *
 * 职责：
 *   1. 建立 WS 连接（AiClient）
 *   2. 挂载 DOM 能力（mountAi）—— 让 Agent 能操作宿主页面
 *   3. 注入浮层 UI 并接上 ChatClient
 *
 * 关键点：embed 形态下「DOM 能力」与「聊天能力」在同一个上下文里，
 * 因此不需要 iframe / postMessage 桥接。iframe 形态见 host-bridge.ts。
 */

export interface EmbedHandle {
  /** 运行时注入或更换用户凭证。 */
  connect(opts: { token?: string; userId?: string; credentialType?: EmbedConfig['credentialType'] }): void;
  /** 打开 / 关闭浮层。 */
  open(): void;
  close(): void;
  toggle(): void;
  /** 直接发送一条消息（供宿主程序化调用）。 */
  send(text: string): void;
  /** 销毁：断开连接、移除 UI、解绑。 */
  destroy(): void;
  /** 底层句柄，供高级用法（例如自定义 UI 替换浮层）。 */
  readonly client: AiClient;
  readonly chat: ChatClient;
}

export interface CreateEmbedOptions {
  config: EmbedConfig;
  doc?: Document;
  win?: Window;
  /** 覆盖 WS 构造（测试用）。 */
  socketFactory?: (url: string) => import('@ai-bridge/core').WebSocketLike;
  /** 为 true 时不注入浮层（iframe 场景由外部提供 UI）。 */
  headless?: boolean;
}

export function createEmbed(opts: CreateEmbedOptions): EmbedHandle {
  const doc = opts.doc ?? document;
  const win = opts.win ?? window;
  const config = { ...opts.config };

  // 连接 + 工具注册 + dispose 顺序全部在 @ai-bridge/lifecycle 里，
  // 本文件只负责浮层 UI 与信任度渲染（曾经这里是第三份重复实现）。
  const bridge = createBridge({
    wsUrl: config.wsUrl,
    framework: 'embed',
    clientId: `embed-${Math.random().toString(36).slice(2, 10)}`,
    ...(config.userId ? { userId: config.userId } : {}),
    ...(config.token ? { token: config.token } : {}),
    ...(config.credentialType ? { credentialType: config.credentialType } : {}),
    ...(config.headers ? { credentialHeaders: config.headers } : {}),
    ...(config.site ? { site: config.site } : {}),
    ...(config.trust ? { trustLevel: config.trust as 1 | 2 | 3 } : {}),
    capabilities: ['dom', 'chat'],
    route: win.location?.pathname,
    title: doc.title,
    ...(win.location?.href ? { pageUrl: win.location.href } : {}),
    ...(win.location?.origin ? { pageOrigin: win.location.origin } : {}),
    dom: { root: doc.body },
    ...(opts.socketFactory ? { socketFactory: opts.socketFactory } : {}),
  });

  const client = bridge.client;
  const chat = bridge.chat;

  // 4) 浮层
  let widget: Widget | null = null;
  let unbind: (() => void) | null = null;

  if (!opts.headless) {
    const created = createWidget(config, doc);
    widget = created.widget;
    created.callbacks.onSubmit = (text) => {
      // 新回合：清空上一轮的执行步骤
      widget?.clearSteps();
      widget?.setBusy(true);
      widget?.startAssistant();
      chat.send(text);
    };
    created.callbacks.onCancel = () => chat.cancel();

    // 信任度：把后端门禁与当前档位渲染到 chatbox 内。
    // 用户在这里授权 —— 这是对话的一部分，不属于业务页面。
    const syncTrust = () => {
      const st = client.trustState();
      widget!.setTrustOptions(st.level, st.ceiling);
    };
    created.callbacks.onTrustChange = (level) => {
      dlog('setTrust 请求', { level });
      try {
        client.setTrust(level as 1 | 2 | 3);
        dlog('✓ setTrust 已调用', { state: client.trustState() });
      } catch (err) {
        dlog('❌ setTrust 抛错', { err: String(err) });
      }
    };
    client.onTrustChanged((st) => {
      dlog('收到 trust.changed', st);
      syncTrust();
    });
    // 初次同步（连接后 page.ready 也可能还没到，先渲染未连接态）
    syncTrust();

    // agent 执行步骤 → 折叠面板
    const offTool = chat.on('tool', ({ step }) => widget?.addStep(step));
    const baseUnbind = bindChat(widget, chat);
    unbind = () => {
      offTool();
      baseUnbind();
    };
  } else {
    // headless 模式也要让流式事件可被外部消费，但 busy 状态由外部管理
    unbind = bindChat(
      {
        open: () => {},
        close: () => {},
        toggle: () => {},
        isOpen: () => false,
        startAssistant: () => {},
        appendDelta: () => {},
        finishAssistant: () => {},
        showError: () => {},
        showSystem: () => {},
        setBusy: () => {},
        setTrustOptions: () => {},
        onTrustChange: () => {},
        addStep: () => {},
        clearSteps: () => {},
        destroy: () => {},
      },
      chat,
    );
  }

  // 把 dlog 接到 WS 上报通道，前端日志实时进后端
  setLogReporter((m, d) => client.reportLog(m, d));

  dlog('连接中', { url: config.wsUrl, trust: config.trust });
  bridge.sync();

  return {
    connect(next) {
      bridge.connect(next);
    },
    open: () => widget?.open(),
    close: () => widget?.close(),
    toggle: () => widget?.toggle(),
    send(text) {
      widget?.setBusy(true);
      widget?.startAssistant();
      chat.send(text);
    },
    destroy() {
      unbind?.();
      bridge.dispose();
      widget?.destroy();
    },
    client,
    chat,
  };
}
