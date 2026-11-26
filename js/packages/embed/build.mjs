// 用 esbuild 把 embed 打成两个自包含的 IIFE 单文件：
//
//   dist/embed.js       —— 宿主页面 <script src> 引用，注入 AI 按钮 + 浮层
//   dist/host-bridge.js —— iframe 模式下，宿主页面提供页面能力的桥
//
// 两者不共享运行时状态（各自独立打包），因为 iframe 场景下它们跑在
// 不同上下文（宿主页 vs 框架页），无法共享内存。

import { build } from 'esbuild';

const common = {
  bundle: true,
  format: 'iife',
  target: 'es2020',
  platform: 'browser',
  minify: false, // 保持可读，便于接入方排查；生产可开启
  sourcemap: true,
  logLevel: 'info',
};

const entries = [
  { entryPoints: ['src/embed-entry.ts'], outfile: 'dist/embed.js' },
  { entryPoints: ['src/host-bridge-entry.ts'], outfile: 'dist/host-bridge.js' },
];

for (const entry of entries) {
  await build({ ...common, ...entry });
}
