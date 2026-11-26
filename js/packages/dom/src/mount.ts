import type { AiClient, PageToolSpec, Snapshot, ToolHost, ToolResult } from '@ai-bridge/core';
import { HandleTable } from './handle';
import { click, fill, read, scroll, select } from './primitives';
import type { ScannedElement } from './scanner';
import { scanInteractive } from './scanner';
import { buildSnapshot } from './snapshot';

export interface DeclareOptions {
  selector: string;
  name: string;
  description: string;
  params: Record<string, unknown>;
  /** 是否把该元素的点击作为工具行为，默认 true。 */
  triggersClick?: boolean;
}

export interface MountOptions {
  client: AiClient;
  host: ToolHost;
  /** 扫描根节点，默认 document.body。 */
  root?: HTMLElement;
  /** 最多扫描多少元素，默认 200。 */
  maxElements?: number;
  /** 页面路由，默认 location.pathname。 */
  route?: string;
  /** 页面标题，默认 document.title。 */
  title?: string;
}

export interface MountedAi {
  /** sync 扫描页面并向框架注册/刷新全部工具。 */
  sync(): void;
  /** currentSnapshot 返回最近一次快照。 */
  currentSnapshot(): Snapshot;
  /** declare 把一个 DOM 元素提升为语义化工具。 */
  declare(opts: DeclareOptions): void;
  /** handleTable 暴露内部映射表（测试用）。 */
  handleTable(): HandleTable;
}

const NO_PARAMS = { type: 'object', properties: {}, required: [] } as const;

const HANDLE_PARAM = {
  type: 'object',
  properties: { handle: { type: 'string', description: '元素句柄，如 h3' } },
  required: ['handle'],
} as const;

/**
 * mountAi 把 AI 能力挂载到已有页面上。
 *
 * 它会：
 *   1. 扫描可交互元素并分配 handle
 *   2. 注册六个原子原语 + read_page 作为页面工具
 *   3. 返回 sync()，业务代码可在 DOM 变化后手动刷新
 */
export function mountAi(opts: MountOptions): MountedAi {
  const root = opts.root ?? document.body;
  const table = new HandleTable();
  const declared = new Map<string, DeclareOptions>();
  let lastSnapshot: Snapshot = { rev: 0, elements: [] };

  function scan(): { scanned: ScannedElement[]; rev: number } {
    const scanned = scanInteractive(root, { maxElements: opts.maxElements });
    const rev = table.refresh(scanned);
    lastSnapshot = buildSnapshot(scanned, rev, {
      route: opts.route ?? (typeof location !== 'undefined' ? location.pathname : undefined),
      title: opts.title ?? (typeof document !== 'undefined' ? document.title : undefined),
    });
    return { scanned, rev };
  }

  function primitives(): Array<{ spec: PageToolSpec; run: (args: Record<string, unknown>) => ToolResult }> {
    return [
      {
        spec: {
          name: 'read_page',
          description: '获取当前页面的结构化快照：可交互元素、它们的 handle、标签与当前值。',
          inputSchema: NO_PARAMS,
          annotations: { readOnlyHint: true },
        },
        run: () => {
          scan();
          return { ok: true, data: lastSnapshot };
        },
      },
      {
        spec: {
          name: 'click',
          description: '点击页面上的一个元素。handle 来自 read_page 的返回。',
          inputSchema: HANDLE_PARAM,
          annotations: { destructiveHint: true },
        },
        run: (a) => click(table, String(a.handle ?? '')),
      },
      {
        spec: {
          name: 'fill',
          description: '向输入框或文本域填入文本。',
          inputSchema: {
            type: 'object',
            properties: {
              handle: { type: 'string' },
              value: { type: 'string' },
            },
            required: ['handle', 'value'],
          },
        },
        run: (a) => fill(table, String(a.handle ?? ''), String(a.value ?? '')),
      },
      {
        spec: {
          name: 'select',
          description: '在下拉框中选择一项，可传 option 的 value 或可见文本。',
          inputSchema: {
            type: 'object',
            properties: {
              handle: { type: 'string' },
              value: { type: 'string' },
            },
            required: ['handle', 'value'],
          },
        },
        run: (a) => select(table, String(a.handle ?? ''), String(a.value ?? '')),
      },
      {
        spec: {
          name: 'read',
          description: '读取某个元素当前的文本、值、选项与可用状态。',
          inputSchema: HANDLE_PARAM,
          annotations: { readOnlyHint: true },
        },
        run: (a) => read(table, String(a.handle ?? '')),
      },
      {
        spec: {
          name: 'scroll',
          description: '把元素滚动到视野中央。',
          inputSchema: HANDLE_PARAM,
          annotations: { readOnlyHint: true },
        },
        run: (a) => scroll(table, String(a.handle ?? '')),
      },
    ];
  }

  function registerAll(): void {
    for (const p of primitives()) {
      opts.host.defineTool(p.spec, async (args) => p.run(args));
    }
    for (const [name, d] of declared) {
      const triggerClick = d.triggersClick ?? true;
      const spec: PageToolSpec = {
        name,
        description: d.description,
        inputSchema: d.params,
      };
      opts.host.defineTool(spec, async () => {
        const el = root.querySelector<HTMLElement>(d.selector);
        if (!el) {
          return {
            ok: false,
            error: { code: 'TOOL_ERROR', message: `element ${d.selector} not found`, retriable: true },
          };
        }
        if (triggerClick) el.click();
        return { ok: true, data: { name, invoked: true } };
      });
    }
  }

  return {
    sync() {
      scan();
      registerAll();
      opts.host.syncTools();
    },
    currentSnapshot() {
      return lastSnapshot;
    },
    declare(d: DeclareOptions) {
      declared.set(d.name, d);
    },
    handleTable() {
      return table;
    },
  };
}
