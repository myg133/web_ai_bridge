/**
 * host-bridge.js 的入口（iframe 形态）。
 *
 * 宿主页面用法：
 *   <script src="https://ai-bridge.example.com/host-bridge.js"></script>
 *   <script>
 *     AiBridgeHost.connect({
 *       allowedOrigins: ['https://ai-bridge.example.com'],
 *       token: '<user-token>',
 *     });
 *   </script>
 *
 * 注意：allowedOrigins 必须显式给出，不接受 '*'。
 */

import { createHostBridge } from './host-bridge';
import type { HostBridge, HostBridgeOptions } from './host-bridge';

export interface AiBridgeHostGlobal {
  version: string;
  connect(opts: HostBridgeOptions): HostBridge;
  /** 当前桥接实例。 */
  instance: HostBridge | null;
}

const VERSION = '0.1.0';

export function installHostBridge(win: Window = window): AiBridgeHostGlobal {
  const w = win as Window & { AiBridgeHost?: AiBridgeHostGlobal };
  if (w.AiBridgeHost) return w.AiBridgeHost;

  let current: HostBridge | null = null;

  const global: AiBridgeHostGlobal = {
    version: VERSION,
    connect(opts) {
      current?.destroy();
      current = createHostBridge(opts);
      global.instance = current;
      return current;
    },
    instance: null,
  };

  w.AiBridgeHost = global;
  return global;
}

if (typeof window !== 'undefined') {
  installHostBridge();
}

export { createHostBridge } from './host-bridge';
export type { HostBridge, HostBridgeOptions } from './host-bridge';
