#!/usr/bin/env node
// 模拟「后端业务系统」的 MCP 端点（ERP 订单服务）。
//
// 存在的意义：验证 AI-Bridge 能把后端工具和页面工具平铺成一份工具表，
// 且后端工具仍受框架的信任度门禁约束。
//
// 工具分级（影响 AI 能否在低信任度下调用）：
//   erp.list_orders    guide  只读
//   erp.create_order   act    真实副作用
//
// 用 _meta.aiBridge/minTrust 声明，框架会读取并据此过滤。

import http from 'node:http';

const PORT = Number(process.env.ERP_PORT || 9300);
const orders = [];

const tools = [
  {
    name: 'list_orders',
    description: '查询 ERP 中的订单列表（最近 20 条）。',
    inputSchema: { type: 'object', properties: {} },
    annotations: { readOnlyHint: true },
    _meta: { 'aiBridge/minTrust': 'guide' },
  },
  {
    name: 'create_order',
    description:
      '在 ERP 中创建订单。会真实扣减库存并产生财务记录，' +
      '仅在用户明确要求下单时调用。',
    inputSchema: {
      type: 'object',
      properties: {
        sku: { type: 'string', description: '商品编码，如 A-106' },
        qty: { type: 'number', description: '数量' },
        shipping: { type: 'string', enum: ['标准', '加急'], description: '配送方式' },
      },
      required: ['sku', 'qty'],
    },
    annotations: { destructiveHint: true },
    _meta: { 'aiBridge/minTrust': 'act' },
  },
];

function callTool(name, args) {
  if (name === 'list_orders') {
    const text =
      orders.length === 0
        ? '当前没有订单。'
        : orders
            .map((o, i) => `${i + 1}. ${o.sku} × ${o.qty}（${o.shipping || '标准'}）`)
            .join('\n');
    return { content: [{ type: 'text', text }] };
  }
  if (name === 'create_order') {
    const order = {
      sku: String(args.sku || ''),
      qty: Number(args.qty || 0),
      shipping: String(args.shipping || '标准'),
      at: new Date().toISOString(),
    };
    if (!order.sku || !order.qty) {
      return {
        content: [{ type: 'text', text: '缺少必填参数：sku 与 qty' }],
        isError: true,
      };
    }
    orders.push(order);
    console.log(`[ERP] 创建订单 ${order.sku} × ${order.qty}（${order.shipping}）`);
    return {
      content: [
        {
          type: 'text',
          text: `✅ ERP 订单已创建：订单号 ERP-${1000 + orders.length}，${order.sku} × ${order.qty}（${order.shipping}配送）`,
        },
      ],
    };
  }
  return { content: [{ type: 'text', text: `未知工具：${name}` }], isError: true };
}

const server = http.createServer((req, res) => {
  if (req.method !== 'POST') {
    res.writeHead(405).end();
    return;
  }
  let body = '';
  req.on('data', (c) => (body += c));
  req.on('end', () => {
    let rpc;
    try {
      rpc = JSON.parse(body || '{}');
    } catch {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ jsonrpc: '2.0', id: null, error: { code: -32700, message: 'parse error' } }));
      return;
    }

    res.setHeader('Content-Type', 'application/json');
    const reply = (result) => res.end(JSON.stringify({ jsonrpc: '2.0', id: rpc.id, result }));

    switch (rpc.method) {
      case 'initialize':
        reply({
          protocolVersion: '2025-06-18',
          capabilities: { tools: {} },
          serverInfo: { name: 'fake-erp', version: '1.0.0' },
        });
        break;
      case 'tools/list':
        console.log(`[ERP] tools/list → ${tools.length} 个工具`);
        reply({ tools });
        break;
      case 'tools/call': {
        const name = rpc.params?.name;
        const args = rpc.params?.arguments || {};
        console.log(`[ERP] tools/call ${name} ${JSON.stringify(args)}`);
        reply(callTool(name, args));
        break;
      }
      default:
        // notifications / ping 等：空结果即可
        reply({});
    }
  });
});

server.listen(PORT, () => {
  console.log(`[ERP] MCP 后端就绪 http://127.0.0.1:${PORT}`);
});
