import { mountAi } from '@ai-bridge/dom';
import type { HandleTable } from '@ai-bridge/dom';
import type { Snapshot, ToolResult } from '@ai-bridge/core';

/**
 * 宿主 Bridge：iframe（跨域）形态下，在**宿主页面**里运行，
 * 向 iframe 内的聊天 UI 提供页面能力（快照 + 原子原语）。
 *
 * 为什么需要它：iframe 是跨域隔离的，框架的聊天 UI 跑在 iframe 里，
 * 无法直接访问宿主 DOM。因此宿主页面需要一段桥接脚本，把「读页面 / 点击 /
 * 填写」等能力通过 postMessage 暴露给 iframe。
 *
 * 安全模型：
 *   - 只接受来自 `allowedOrigins` 白名单内的消息，其余一律丢弃；
 *   - 只处理 `aib:` 前缀的消息类型，避免与其他 postMessage 集成冲突；
 *   - **不**执行任意脚本、不返回 DOM 节点、只返回可序列化数据。
 */

export interface HostBridgeOptions {
  /** 允许通信的 iframe origin 白名单（必填，不支持 '*'）。 */
  allowedOrigins: string[];
  /**
   * iframe 的 WindowProxy；省略时用 window.parent。
   * 显式传入更安全（可避免向非预期窗口回包）。
   */
  target?: Window;
  /** 扫描根节点，默认 document.body。 */
  root?: HTMLElement;
  /** 页面路由，默认 location.pathname。 */
  route?: string;
  /** 页面标题，默认 document.title。 */
  title?: string;
}

export interface HostBridge {
  /** 销毁监听。 */
  destroy(): void;
  /** 手动推送一次快照给 iframe。 */
  pushSnapshot(): void;
}

/** iframe → 宿主的消息 */
interface BridgeRequest {
  channel: 'aib';
  kind: 'request';
  id: string;
  method: 'snapshot' | 'click' | 'fill' | 'select' | 'read' | 'scroll';
  params?: Record<string, unknown>;
}

/** 宿主 → iframe 的消息 */
interface BridgeResponse {
  channel: 'aib';
  kind: 'response';
  id: string;
  result: ToolResult;
}

interface BridgePush {
  channel: 'aib';
  kind: 'push';
  method: 'snapshot';
  snapshot: Snapshot;
}

export const BRIDGE_CHANNEL = 'aib';

function isBridgeRequest(data: unknown): data is BridgeRequest {
  if (!data || typeof data !== 'object') return false;
  const d = data as Record<string, unknown>;
  return (
    d.channel === BRIDGE_CHANNEL &&
    d.kind === 'request' &&
    typeof d.id === 'string' &&
    typeof d.method === 'string'
  );
}

const VALID_METHODS = new Set(['snapshot', 'click', 'fill', 'select', 'read', 'scroll']);

export function createHostBridge(opts: HostBridgeOptions): HostBridge {
  if (!Array.isArray(opts.allowedOrigins) || opts.allowedOrigins.length === 0) {
    throw new Error('createHostBridge: allowedOrigins is required (wildcards are not supported)');
  }
  // 严格校验每一项：必须是一个具体的 scheme://host[:port]。
  // 通配符（'*'、'*.a.com'）会让白名单失去意义，直接拒绝而不是静默忽略 ——
  // 静默忽略会导致 bridge 永久无响应且难以排查。
  const allowed = new Set<string>();
  for (const raw of opts.allowedOrigins) {
    const o = raw.trim().replace(/\/$/, '');
    if (o === '' || o.includes('*')) {
      throw new Error(
        `createHostBridge: invalid origin ${JSON.stringify(raw)} — wildcards are not supported`,
      );
    }
    let parsed: URL;
    try {
      parsed = new URL(o);
    } catch {
      throw new Error(`createHostBridge: invalid origin ${JSON.stringify(raw)} — must be scheme://host`);
    }
    // 只接受 http/https：其他 scheme（ftp/file 等）不是合法的页面来源。
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
      throw new Error(
        `createHostBridge: invalid origin ${JSON.stringify(raw)} — only http(s) is supported`,
      );
    }
    if (parsed.origin !== o) {
      throw new Error(
        `createHostBridge: invalid origin ${JSON.stringify(raw)} — expected ${parsed.origin}`,
      );
    }
    allowed.add(o);
  }
  const target = opts.target ?? window.parent;
  const root = opts.root ?? document.body;

  // 复用 mountAi 的扫描 / handle / 原语实现，只是不连 WS
  // —— 用一个最小 stub 接收 syncTools / defineTool，避免重复实现 DOM 逻辑。
  const tableHolder: { table: HandleTable | null } = { table: null };
  let lastSnapshot: Snapshot = { rev: 0, elements: [] };
  let rev = 0;

  // mountAi 注册的工具是 async（也支持同步），这里统一按 Promise 处理。
  const handlers = new Map<
    string,
    (args: Record<string, unknown>) => ToolResult | Promise<ToolResult>
  >();

  const stubHost = {
    defineTool(
      spec: { name: string },
      fn: (args: Record<string, unknown>) => ToolResult | Promise<ToolResult>,
    ) {
      handlers.set(spec.name, fn);
    },
    syncTools() {
      /* no-op：桥接模式下由 iframe 侧的工具表主导 */
    },
  };

  const stubClient = {
    onSnapshotRequest() {},
    setReregister() {},
    send() {},
  };

  const mounted = mountAi({
    client: stubClient as never,
    host: stubHost as never,
    root,
    route: opts.route,
    title: opts.title,
    observe: true,
    reportSnapshot: false,
  });
  // 先同步一次：mountAi 不调 sync() 就不会扫描 DOM
  mounted.sync();
  tableHolder.table = mounted.handleTable();

  /**
   * 重新扫描并返回新快照。
   *
   * 必须调 sync() 触发真实重扫 —— 只递增 rev 会把陈旧的元素值
   * 当作「最新」交给 iframe（例如 fill 之后的 value 仍是旧值，
   * 因为 property 变更不会触发 MutationObserver 的 attributes 观察）。
   */
  const refresh = (): Snapshot => {
    mounted.sync();
    rev += 1;
    lastSnapshot = { ...mounted.currentSnapshot(), rev };
    return lastSnapshot;
  };

  const post = (msg: BridgeResponse | BridgePush, origin: string) => {
    target.postMessage(msg, origin);
  };

  const onMessage = (ev: MessageEvent) => {
    // 1) origin 白名单校验 —— 这是最关键的一道防线
    const origin = ev.origin.replace(/\/$/, '');
    if (!allowed.has(origin)) return;
    // 2) 只回给同一个源里的 iframe
    if (ev.source !== target) return;
    // 3) 消息形状校验
    if (!isBridgeRequest(ev.data)) return;
    const req = ev.data;
    if (!VALID_METHODS.has(req.method)) {
      post(
        {
          channel: BRIDGE_CHANNEL,
          kind: 'response',
          id: req.id,
          result: {
            ok: false,
            error: { code: 'INVALID_TOOL', message: `unknown method ${req.method}`, retriable: false },
          },
        },
        origin,
      );
      return;
    }

    const respond = (result: ToolResult) => {
      post({ channel: BRIDGE_CHANNEL, kind: 'response', id: req.id, result }, origin);
    };

    if (req.method === 'snapshot') {
      respond({ ok: true, data: refresh() });
      return;
    }

    const fn = handlers.get(req.method);
    if (!fn) {
      respond({
        ok: false,
        error: { code: 'INVALID_TOOL', message: `method ${req.method} not available`, retriable: false },
      });
      return;
    }

    // 工具可能是 async（mountAi 注册的都是 async）
    Promise.resolve()
      .then(() => fn(req.params ?? {}))
      .then(respond, (err: unknown) => {
        respond({
          ok: false,
          error: {
            code: 'TOOL_ERROR',
            message: err instanceof Error ? err.message : String(err),
            retriable: false,
          },
        });
      });
  };

  window.addEventListener('message', onMessage);

  const pushSnapshot = () => {
    const snap = refresh();
    // 广播给白名单里的所有源（每个 origin 单独 post，不能用 '*'）
    for (const o of allowed) {
      post({ channel: BRIDGE_CHANNEL, kind: 'push', method: 'snapshot', snapshot: snap }, o);
    }
  };

  return {
    destroy() {
      window.removeEventListener('message', onMessage);
      mounted.dispose();
    },
    pushSnapshot,
  };
}
