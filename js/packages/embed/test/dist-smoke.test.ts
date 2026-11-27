import { describe, expect, it } from 'vitest';
import { readFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import { resolve } from 'node:path';

/**
 * dist/ 是构建产物（被 .gitignore 忽略）。全新检出时先构建一次，
 * 避免 `pnpm -r test` 在干净环境下直接失败。
 */
function readDist(name: string): string {
  const file = resolve(__dirname, '../dist', name);
  try {
    return readFileSync(file, 'utf8');
  } catch {
    execFileSync(process.execPath, [resolve(__dirname, '../build.mjs')], { stdio: 'ignore' });
    return readFileSync(file, 'utf8');
  }
}

/**
 * 构建产物冒烟测试：确保 dist/embed.js 是自包含 IIFE，
 * 且能在没有 bundler 的环境里执行 —— 这是 <script src> 引用的前提。
 */
describe('dist 构建产物', () => {
  it('embed.js 可执行且注入 window.AiBridge', () => {
    const src = readDist('embed.js');
    // 必须能在全局执行（IIFE），不能有裸 import
    expect(src).not.toMatch(/^\s*import\s/m);
    // 不含 CommonJS require
    expect(src).not.toMatch(/\brequire\(/);

    // 在 jsdom 里执行，确认它挂出了全局 API。
    // 关闭自动挂载：jsdom 的 WebSocket 不可用，自动连接会抛错。
    document.body.innerHTML =
      '<script src="https://x.example.com/embed.js" data-auto-mount="false"></script>';
    delete (window as unknown as { AiBridge?: unknown }).AiBridge;
    new Function(src).call(window);
    const g = (window as unknown as { AiBridge?: { version: string } }).AiBridge;
    expect(g).toBeDefined();
    expect(g?.version).toContain('0.1.0');
  });

  it('host-bridge.js 可执行且注入 window.AiBridgeHost', () => {
    const src = readDist('host-bridge.js');
    expect(src).not.toMatch(/^\s*import\s/m);

    delete (window as unknown as { AiBridgeHost?: unknown }).AiBridgeHost;
    new Function(src).call(window);
    const g = (window as unknown as { AiBridgeHost?: { version: string } }).AiBridgeHost;
    expect(g).toBeDefined();
    expect(g?.version).toContain('0.1.0');
  });

  it('host-bridge 拒绝通配符 origin', () => {
    const src = readDist('host-bridge.js');
    delete (window as unknown as { AiBridgeHost?: unknown }).AiBridgeHost;
    new Function(src).call(window);
    const g = (window as unknown as {
      AiBridgeHost: { connect(o: { allowedOrigins: string[] }): unknown };
    }).AiBridgeHost;
    expect(() => g.connect({ allowedOrigins: ['*'] })).toThrow(/wildcards are not supported/);
  });
});
