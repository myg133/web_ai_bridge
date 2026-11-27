/**
 * 与 protocol/tool.schema.json 和 protocol/ws-messages.md 保持一致的 TS 类型。
 */

export type Scope = 'server' | 'page';

export interface Annotations {
  readOnlyHint?: boolean;
  destructiveHint?: boolean;
  idempotentHint?: boolean;
}

/** 信任度：1=guide（只读+指引）2=assist（可填输入）3=act（可提交）。 */
export type TrustLevel = 1 | 2 | 3;

export interface ToolSpec {
  name: string;
  title?: string;
  description: string;
  scope: Scope;
  inputSchema: Record<string, unknown>;
  annotations?: Annotations;
  /**
   * 执行该工具所需的最低信任度。
   *
   * 由工具自身声明，不是框架猜的 —— order.submit 永远是 3，
   * 不因站点把默认信任度调宽松而被误放行。
   * 省略时由服务端按 annotations 与 scope 推断。
   */
  minTrust?: TrustLevel;
  timeoutMs?: number;
}

export type CredentialType = 'bearer' | 'cookie' | 'header';

export interface ToolError {
  code: string;
  message: string;
  retriable: boolean;
}

export interface UIPayload {
  kind: 'form' | 'confirm' | 'table' | 'text';
  payload?: unknown;
}

/** 一次工具调用步骤（用于展示 agent 执行过程）。 */
export interface ToolStep {
  phase: 'start' | 'end';
  name: string;
  args?: string;
  ok?: boolean;
  summary?: string;
  durationMs?: number;
}

export interface ToolResult {
  ok: boolean;
  data?: unknown;
  error?: ToolError;
  ui?: UIPayload;
}

export interface Credentials {
  type: CredentialType;
  value?: string;
  headers?: Record<string, string>;
}

export interface PageInfo {
  route?: string;
  title?: string;
  url?: string;
  origin?: string;
}

/** 浏览器注册工具时使用的工具描述（不需要 scope）。 */
export type PageToolSpec = Omit<ToolSpec, 'scope'>;

export interface InboundMessage {
  type: string;
  clientId?: string;
  /** page.hello 的初始信任度声明，或 trust.set 的目标值。 */
  trustLevel?: TrustLevel | string;
  /** client.log 诊断上报 */
  logMsg?: string;
  logData?: string;
  sessionId?: string;
  /** agent 执行步骤（type === 'tool' 时存在）。 */
  tool?: ToolStep;
  /** 租户站点标识（服务端以 Origin 为主判据，此值作参考）。 */
  site?: string;
  /**
   * 宿主声明的用户标识，用于会话隔离。
   * 与 userToken 严格分离：token 是凭证，不得用作身份。
   */
  userId?: string;
  userToken?: string;
  credentialType?: CredentialType;
  /** credentialType === 'header' 时的自定义头。 */
  credentialHeaders?: Record<string, string>;
  capabilities?: string[];
  page?: PageInfo;
  tools?: PageToolSpec[];
  names?: string[];
  invokeId?: string;
  result?: ToolResult;
  snapshotRev?: number;
  /** M2: snapshot.update */
  snapshot?: Snapshot;
  /** M3: chat.message / chat.cancel */
  text?: string;
  attachments?: Attachment[];
  turnId?: string;
  ts?: number;
}

export interface OutboundMessage {
  type: string;
  clientId?: string;
  pageId?: string;
  sessionId?: string;
  userId?: string;
  /** page.ready / trust.changed 下发：本会话实际生效的信任度。 */
  trustLevel?: TrustLevel | string;
  /** page.ready / trust.changed 下发：站点门禁允许的最高信任度。 */
  maxTrustLevel?: TrustLevel | string;
  /** agent 执行步骤（type === 'tool' 时存在）。 */
  tool?: ToolStep;
  invokeId?: string;
  name?: string;
  args?: unknown;
  credentials?: Credentials;
  timeoutMs?: number;
  names?: string[];
  reason?: string;
  turnId?: string;
  text?: string;
  stopReason?: string;
  message?: string;
  ts?: number;
}

export const MessageType = {
  PageHello: 'page.hello',
  ToolRegister: 'tool.register',
  ToolUnregister: 'tool.unregister',
  ToolResult: 'tool.result',
  SnapshotUpdate: 'snapshot.update',
  ChatMessage: 'chat.message',
  ChatCancel: 'chat.cancel',
  Ping: 'ping',
  PageReady: 'page.ready',
  TrustChanged: 'trust.changed',
  TrustSet: 'trust.set',
  ClientLog: 'client.log',
  ToolInvoke: 'tool.invoke',
  ToolRevoke: 'tool.revoke',
  ConversationSwitched: 'conversation.switched',
  SnapshotRequest: 'snapshot.request',
  TurnStarted: 'turn.started',
  ChatTool: 'chat.tool',
  ChatDelta: 'chat.delta',
  ChatDone: 'chat.done',
  ChatError: 'chat.error',
  Error: 'error',
} as const;

/** 错误码，与 Go 侧 core 包保持一致。 */
export const ErrorCode = {
  InvalidTool: 'INVALID_TOOL',
  InvalidArgs: 'INVALID_ARGS',
  PageGone: 'PAGE_GONE',
  Timeout: 'TIMEOUT',
  UserCancelled: 'USER_CANCELLED',
  InvalidHandle: 'INVALID_HANDLE',
  ToolError: 'TOOL_ERROR',
  NoTargetPage: 'NO_TARGET_PAGE',
} as const;

// --- M2: 页面快照 ---

export interface SnapshotElement {
  handle: string;
  tag: string;
  role?: string;
  label?: string;
  text?: string;
  value?: string;
  options?: string[];
  enabled: boolean;
  visible: boolean;
}

export interface Snapshot {
  route?: string;
  title?: string;
  /**
   * 页面重新挂载的代号。SPA 重新 mountAi 时递增，
   * 使 rev 从 0 重数后服务端仍能识别为新快照。
   */
  epoch?: number;
  rev: number;
  elements: SnapshotElement[];
}

// --- M3: 对话回路 ---

export interface Attachment {
  kind: 'image' | 'file';
  name?: string;
  url?: string;
}

export type StopReason = 'end_turn' | 'max_tokens' | 'tool_use' | 'cancelled' | 'error';
