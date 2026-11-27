import { describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { execFileSync } from 'node:child_process';

/**
 * 用**构建产物** embed.js 跑真实页面加载流程。
 *
 * 之前的测试直接 import 源码，绕过了打包与模块初始化，
 * 因此「按钮点不了」这类只在真实产物里出现的问题测不出来。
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

describe('真实产物：信任度按钮', () => {
  it('点击按钮会改变 trustState（用真实 embed.js）', async () => {
    // 准备页面：一个带 data-* 的 script 标签
    // 注意：不要设 data-auto-mount="false" —— 那会让 create() 走 headless
    // 分支（不创建浮层），与我们要测的「点击按钮」场景不符。
    document.body.innerHTML = '<script src="http://127.0.0.1:8080/embed.js" data-site="d"></script>';

    const src = readDist('embed.js');

    // 用一个会回 page.ready 的假 WebSocket 替换全局构造器
    const sent: string[] = [];
    class FakeWS {
      static instances: FakeWS[] = [];
      sent: string[] = [];
      onopen: ((e: unknown) => void) | null = null;
      onclose: ((e: unknown) => void) | null = null;
      onerror: ((e: unknown) => void) | null = null;
      onmessage: ((e: { data: string }) => void) | null = null;
      constructor(public url: string) {
        FakeWS.instances.push(this);
        sent.push(...[]);
      }
      send(d: string) {
        this.sent.push(d);
        sent.push(d);
      }
      close() {}
      // 手动触发 open
      _open() {
        this.onopen?.({});
      }
      _emit(m: unknown) {
        this.onmessage?.({ data: JSON.stringify(m) });
      }
    }
    (globalThis as unknown as { WebSocket: unknown }).WebSocket = FakeWS;

    // 执行产物
    new Function(src).call(window);
    await new Promise((r) => setTimeout(r, 50));

    const api = (window as unknown as { AiBridge?: { instance: unknown } }).AiBridge;
    expect(api).toBeTruthy();

    // 手动创建实例（用假 WS）
    const handle = (api as unknown as {
      create(o: { headless?: boolean }): {
        client: {
          trustState(): unknown;
          trustOptions(): number[];
          onTrustChanged(fn: (s: unknown) => void): () => void;
        };
      };
    }).create({});
    expect(handle).toBeTruthy();

    // 触发 WS open + page.ready
    const ws = FakeWS.instances.at(-1)!;
    ws._open();
    ws._emit({ type: 'page.ready', sessionId: 's1', trustLevel: 'assist', maxTrustLevel: 'act' });
    await new Promise((r) => setTimeout(r, 30));

    console.log('trustState:', handle.client.trustState());
    console.log('trustOptions:', handle.client.trustOptions());

    // 找按钮并点击
    const host = document.getElementById('ai-bridge-widget-host');
    expect(host).toBeTruthy();
    const sr = host!.shadowRoot!;
    const btns = Array.from(sr.querySelectorAll('.aib-trust-btn')) as HTMLButtonElement[];
    console.log('按钮数:', btns.length);
    console.log('disabled:', btns.map((b) => b.disabled));

    const before = (handle.client.trustState() as { level: number }).level;
    btns[0]!.click(); // 点「指引」= level 1
    await new Promise((r) => setTimeout(r, 30));

    const after = (handle.client.trustState() as { level: number }).level;
    console.log('level 变化:', before, '->', after);
    console.log('发出的 trust.set:', ws.sent.filter((s) => s.includes('trust.set')));

    expect(btns.length).toBe(3);
    expect(ws.sent.some((s) => s.includes('trust.set'))).toBe(true);
  });
});
