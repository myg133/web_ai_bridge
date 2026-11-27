/**
 * 从宿主页面的 <script> 标签与全局变量解析嵌入配置。
 *
 * 支持的声明方式（优先级从高到低）：
 *
 *   <script src=".../embed.js"
 *           data-site="acme"
 *           data-token="<user-token>"
 *           data-credential-type="bearer"
 *           data-ws-url="wss://ai-bridge.example.com/ws"
 *           data-position="bottom-right"
 *           data-title="AI 助手"></script>
 *
 *   window.AiBridgeConfig = { site: 'acme', token: '...' }
 *
 *   window.AiBridge.connect({ token: '...' })   // 运行时注入（见 embed-entry）
 */

export type CredentialType = 'bearer' | 'cookie' | 'header';
export type PanelPosition = 'bottom-right' | 'bottom-left';

export interface EmbedConfig {
  /** 租户站点标识；为空时由服务端按 Origin 推断。 */
  site: string;
  /** WebSocket 端点；为空时按 bridge 或当前页面 origin 推导。 */
  wsUrl: string;
  /**
   * ai-bridge 服务的根地址（如 http://127.0.0.1:8080）。
   *
   * 目标项目与 ai-bridge 不同源时必须显式指定 —— 这正是「独立服务」形态：
   * 页面在 A 域，框架在 B 域，WS 与 MCP 都指向 B。
   * 同时从该地址加载 embed.js 时 wsUrl 可从它推导。
   */
  bridge?: string;
  /** 用户凭证值（bearer token 或 cookie 串）。 */
  token?: string;
  /**
   * 宿主声明的用户标识（会话隔离用）。
   * 与 token 分离：**不要**把 token 当 userId。
   */
  userId?: string;
  credentialType: CredentialType;
  /** 自定义凭证头（credentialType === 'header' 时使用）。 */
  headers?: Record<string, string>;
  /** 浮层位置。 */
  position: PanelPosition;
  /** 按钮与面板的标题。 */
  title: string;
  /** 是否自动注入 FloatingButton（默认 true）。iframe 模式下应关闭。 */
  autoMount: boolean;
  /** 请求的初始信任度（1=guide 2=assist 3=act）。 */
  trust?: number;
}

const DEFAULTS: Omit<EmbedConfig, 'site' | 'wsUrl'> = {
  credentialType: 'bearer',
  position: 'bottom-right',
  title: 'AI 助手',
  autoMount: true,
};

/** 从当前页面推导 WebSocket 端点。 */
export function deriveWsUrl(loc: Location | undefined): string {
  if (!loc) return '';
  const proto = loc.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${proto}//${loc.host}/ws`;
}

function parseCredentialType(raw: string | undefined): CredentialType {
  if (raw === 'cookie' || raw === 'header' || raw === 'bearer') return raw;
  return DEFAULTS.credentialType;
}

function parsePosition(raw: string | undefined): PanelPosition {
  return raw === 'bottom-left' ? 'bottom-left' : DEFAULTS.position;
}

function parseHeaders(raw: string | undefined): Record<string, string> | undefined {
  if (!raw) return undefined;
  try {
    const parsed: unknown = JSON.parse(raw);
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      const out: Record<string, string> = {};
      for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
        if (typeof v === 'string') out[k] = v;
      }
      return Object.keys(out).length > 0 ? out : undefined;
    }
  } catch {
    // 非法 JSON 忽略，不阻断嵌入
  }
  return undefined;
}

/** 找到引入本脚本的 <script> 标签（currentScript 或按 src 匹配）。 */
export function findEmbedScript(doc: Document): HTMLScriptElement | null {
  const current = doc.currentScript;
  if (current instanceof HTMLScriptElement) return current;

  const scripts = Array.from(doc.querySelectorAll<HTMLScriptElement>('script[src]'));
  for (const s of scripts) {
    if (/(^|\/)embed(\.min)?\.js(\?|$)/.test(s.src)) return s;
  }
  return null;
}

export interface WindowConfig {
  bridge?: string;
  trust?: number;
  site?: string;
  token?: string;
  userId?: string;
  credentialType?: CredentialType;
  wsUrl?: string;
  headers?: Record<string, string>;
  position?: PanelPosition;
  title?: string;
  autoMount?: boolean;
}

/**
 * 解析嵌入配置。
 *
 * script data-* 属性优先于 window.AiBridgeConfig，因为后者可能被多个
 * 脚本实例共用；页面级覆写通过 window.AiBridge.connect() 运行时注入。
 */
export function resolveConfig(
  doc: Document = document,
  win: (Window & { AiBridgeConfig?: WindowConfig }) | undefined = typeof window !== 'undefined'
    ? (window as Window & { AiBridgeConfig?: WindowConfig })
    : undefined,
): EmbedConfig {
  const script = findEmbedScript(doc);
  const fromWindow = win?.AiBridgeConfig ?? {};

  const bridge = (script?.dataset.bridge ?? fromWindow.bridge ?? '').replace(/\/$/, '');
  const site = script?.dataset.site ?? fromWindow.site ?? '';
  const token = script?.dataset.token ?? fromWindow.token;
  const userId = script?.dataset.userId ?? fromWindow.userId;
  const credentialType = parseCredentialType(script?.dataset.credentialType ?? fromWindow.credentialType);
  // wsUrl 优先级：显式 data-ws-url > 由 data-bridge 推导 > 由脚本 src 推导
  // 优先级：显式 ws-url > window 配置 > data-bridge 推导 > 脚本 src 推导
  // 注意不能用 ?? 串联条件表达式：条件为假时返回 '' 而非 undefined，
  // ?? 不会跳过空串，会导致后续候选失效。
  let wsUrl = script?.dataset.wsUrl ?? fromWindow.wsUrl ?? '';
  if (!wsUrl && bridge) {
    wsUrl = deriveWsUrlFromScript(bridge + '/embed.js');
  }
  if (!wsUrl && script?.src) {
    wsUrl = deriveWsUrlFromScript(script.src);
  }

  return {
    site,
    wsUrl: wsUrl || deriveWsUrl(win?.location),
    bridge,
    token,
    userId,
    credentialType,
    headers: parseHeaders(script?.dataset.headers) ?? fromWindow.headers,
    position: parsePosition(script?.dataset.position ?? fromWindow.position),
    title: script?.dataset.title ?? fromWindow.title ?? DEFAULTS.title,
    autoMount: parseBool(script?.dataset.autoMount ?? fromWindow.autoMount, DEFAULTS.autoMount),
    trust: parseTrust(script?.dataset.trust ?? fromWindow.trust),
  };
}

/** parseTrust 把 data-trust 解析为 1/2/3；无效返回 undefined。 */
function parseTrust(raw: string | number | undefined): number | undefined {
  if (raw === undefined) return undefined;
  const n = typeof raw === 'number' ? raw : Number(raw);
  if (n === 1 || n === 2 || n === 3) return n;
  return undefined;
}

function parseBool(raw: string | boolean | undefined, fallback: boolean): boolean {
  if (typeof raw === 'boolean') return raw;
  if (raw === 'false' || raw === '0') return false;
  if (raw === 'true' || raw === '1') return true;
  return fallback;
}

/**
 * 从脚本自身的 src 推断 WS 端点。
 *
 * 例如 embed.js 从 https://ai-bridge.example.com/embed.js 加载，
 * 则 WS 端点应为 wss://ai-bridge.example.com/ws —— 即与脚本同源，
 * 而不是与宿主页面同源。
 */
export function deriveWsUrlFromScript(scriptSrc: string): string {
  try {
    const u = new URL(scriptSrc);
    const proto = u.protocol === 'https:' ? 'wss:' : 'ws:';
    return `${proto}//${u.host}/ws`;
  } catch {
    return '';
  }
}
