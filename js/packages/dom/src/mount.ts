import { MessageType } from '@ai-bridge/core';
import type { AiClient, PageToolSpec, Snapshot, ToolHost, ToolResult } from '@ai-bridge/core';
import { HandleTable } from './handle';
import { clearHighlights, click, fill, highlight, read, scroll, select, writeOutput } from './primitives';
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

/** 全局单调递增的挂载代号，用于区分同一页面的多次 mountAi。 */
let epochCounter = 0;
function nextEpoch(): number {
  epochCounter += 1;
  return epochCounter;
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
  /** 显式指定挂载代号；省略时自动分配单调递增值。 */
  epoch?: number;
  /**
   * 该页面声明的能力标签，随 page.hello 上报给服务端。
   * 服务端可用它做工具表裁剪或路由决策。
   */
  capabilities?: string[];
  /**
   * 是否自动监听 DOM 变化并重新扫描 + 上报快照，默认 true。
   * 关闭后需手动调用 sync()。
   */
  observe?: boolean;
  /** DOM 变化后重新扫描的防抖毫秒数，默认 150。 */
  observeDebounceMs?: number;
  /**
   * 是否把快照上报给服务端（snapshot.update），默认 true。
   * 关闭后服务端不会持有页面快照，但 read_page 仍可在本地工作。
   */
  reportSnapshot?: boolean;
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
  /** dispose 停止监听并断开观察器。 */
  dispose(): void;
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
  // epoch 在同一次挂载内保持不变；同一页面重复 mountAi 时递增，
  // 使服务端能识别「页面重新挂载、rev 从 0 重数」。
  const epoch = opts.epoch ?? nextEpoch();

  function scan(): { scanned: ScannedElement[]; rev: number } {
    const scanned = scanInteractive(root, { maxElements: opts.maxElements });
    const rev = table.refresh(scanned);
    lastSnapshot = buildSnapshot(scanned, rev, {
      route: opts.route ?? (typeof location !== 'undefined' ? location.pathname : undefined),
      title: opts.title ?? (typeof document !== 'undefined' ? document.title : undefined),
      epoch,
    });
    return { scanned, rev };
  }

  /** reportSnapshot 把最新快照上报给服务端。 */
  function reportSnapshot(): void {
    if (opts.reportSnapshot === false) return;
    opts.client.send({ type: MessageType.SnapshotUpdate, snapshot: lastSnapshot });
  }

  /** rescan 重新扫描、上报快照并刷新工具表。 */
  function rescan(): void {
    scan();
    reportSnapshot();
  }

  let observer: MutationObserver | null = null;
  let debounceTimer: ReturnType<typeof setTimeout> | null = null;

  function startObserve(): void {
    if (opts.observe === false) return;
    if (typeof MutationObserver === 'undefined') return;
    const debounce = opts.observeDebounceMs ?? 150;
    observer = new MutationObserver(() => {
      if (debounceTimer) clearTimeout(debounceTimer);
      debounceTimer = setTimeout(() => rescan(), debounce);
    });
    observer.observe(root, {
      subtree: true,
      childList: true,
      attributes: true,
      characterData: false,
    });
  }

  function primitives(): Array<{ spec: PageToolSpec; run: (args: Record<string, unknown>) => ToolResult }> {
    return [
      {
        spec: {
          name: 'read_page',
          description: '获取当前页面的结构化快照：可交互元素、它们的 handle、标签与当前值。',
          inputSchema: NO_PARAMS,
          annotations: { readOnlyHint: true },
          minTrust: 1, // guide：只读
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
          minTrust: 3, // act：点击可能触发提交
        },
        run: (a) => click(table, String(a.handle ?? '')),
      },
      {
        spec: {
          name: 'fill',
          description: '向输入框或文本域填入文本。',
          minTrust: 2, // assist：修改输入但不提交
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
          minTrust: 2, // assist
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
          name: 'write_output',
          description:
            '向页面的展示区域（结果区、提示区）写入文字。只用于输出类元素，不能写表单输入框。',
          inputSchema: {
            type: 'object',
            properties: {
              handle: { type: 'string', description: '目标元素句柄' },
              text: { type: 'string', description: '要写入的文字' },
              mode: { type: 'string', enum: ['replace', 'append'], description: '替换或追加' },
            },
            required: ['handle', 'text'],
          },
          minTrust: 2, // assist：可写提示，但不能替用户提交
        },
        run: (a) =>
          writeOutput(
            table,
            String(a.handle ?? ''),
            String(a.text ?? ''),
            a.mode === 'append' ? 'append' : 'replace',
          ),
      },
      {
        spec: {
          name: 'read',
          description: '读取某个元素当前的文本、值、选项与可用状态。',
          inputSchema: HANDLE_PARAM,
          annotations: { readOnlyHint: true },
          minTrust: 1, // guide
        },
        run: (a) => read(table, String(a.handle ?? '')),
      },
      {
        spec: {
          name: 'highlight',
          description:
            '在页面上用方框标出某个元素，并可选显示说明文字。只做视觉指引，不改变页面状态。',
          inputSchema: {
            type: 'object',
            properties: {
              handle: { type: 'string', description: '元素句柄' },
              label: { type: 'string', description: '显示在框旁的说明' },
            },
            required: ['handle'],
          },
          annotations: { readOnlyHint: true },
          minTrust: 1, // guide：指引是低信任度下的主要手段
        },
        run: (a) => highlight(table, String(a.handle ?? ''), a.label ? String(a.label) : undefined),
      },
      {
        spec: {
          name: 'clear_highlights',
          description: '清除页面上所有指引框。',
          inputSchema: NO_PARAMS,
          annotations: { readOnlyHint: true },
          minTrust: 1,
        },
        run: () => clearHighlights(),
      },
      {
        spec: {
          name: 'scroll',
          description: '把元素滚动到视野中央。',
          inputSchema: HANDLE_PARAM,
          annotations: { readOnlyHint: true },
          minTrust: 1, // guide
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

  // 服务端主动要求刷新时重新扫描并上报
  opts.client.onSnapshotRequest(() => rescan());
  // 重连后服务端已重置工具表，必须重新扫描并注册
  opts.client.setReregister(() => {
    scan();
    reportSnapshot();
    registerAll();
    opts.host.syncTools();
  });


  return {
    sync() {
      scan();
      reportSnapshot();
      registerAll();
      opts.host.syncTools();
      startObserve();
    },
    currentSnapshot() {
      return lastSnapshot;
    },
    declare(d: DeclareOptions) {
      declared.set(d.name, d);
      // 立刻注册并同步 —— 否则指南里「declare 即可提升为语义工具」
      // 在用户不手动再调 sync() 时是空操作。
      registerAll();
      opts.host.syncTools();
    },
    handleTable() {
      return table;
    },
    dispose() {
      observer?.disconnect();
      observer = null;
      if (debounceTimer) {
        clearTimeout(debounceTimer);
        debounceTimer = null;
      }
    },
  };
}
