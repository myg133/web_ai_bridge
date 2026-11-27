import { describe, expect, it, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { act } from 'react';
import type { WebSocketLike } from '@ai-bridge/core';
import { AiBridgeProvider } from '../src/AiBridgeProvider';
import { AiChatPanel } from '../src/AiChatPanel';
import { AiTool } from '../src/AiTool';

class FakeSocket implements WebSocketLike {
  sent: string[] = [];
  onopen: ((ev: unknown) => void) | null = null;
  onclose: ((ev: unknown) => void) | null = null;
  onerror: ((ev: unknown) => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  send(d: string) {
    this.sent.push(d);
  }
  close() {}
  open() {
    this.onopen?.({});
  }
  emit(m: unknown) {
    this.onmessage?.({ data: JSON.stringify(m) });
  }
  all(type: string): any[] {
    return this.sent.map((s) => JSON.parse(s)).filter((m) => m.type === type);
  }
}

function makeFactory() {
  const sockets: FakeSocket[] = [];
  const factory = () => {
    const s = new FakeSocket();
    sockets.push(s);
    return s;
  };
  return { sockets, factory };
}

describe('AiBridgeProvider + AiTool', () => {
  it('registers a declarative tool and syncs the tool table', async () => {
    const { sockets, factory } = makeFactory();
    const onInvoke = vi.fn(async () => ({ ok: true as const, data: { done: true } }));

    render(
      <AiBridgeProvider wsUrl="ws://x/ws" socketFactory={factory}>
        <AiTool
          name="order.submit"
          description="提交订单"
          params={{ type: 'object', properties: { sku: { type: 'string' } } }}
          onInvoke={onInvoke}
        />
      </AiBridgeProvider>,
    );

    await act(async () => {
      sockets[0]!.open();
      await Promise.resolve();
    });

    await waitFor(() => expect(sockets[0]!.all('tool.register').length).toBeGreaterThan(0));
    const reg = sockets[0]!.all('tool.register').at(-1);
    const names = reg.tools.map((t: any) => t.name);
    expect(names).toContain('order.submit');
  });

  it('routes a server tool.invoke to onInvoke and replies', async () => {
    const { sockets, factory } = makeFactory();
    const onInvoke = vi.fn(async (args: Record<string, unknown>) => ({
      ok: true as const,
      data: { echo: args.sku },
    }));

    render(
      <AiBridgeProvider wsUrl="ws://x/ws" socketFactory={factory}>
        <AiTool
          name="order.submit"
          description="提交订单"
          params={{ type: 'object' }}
          onInvoke={onInvoke}
        />
      </AiBridgeProvider>,
    );

    await act(async () => {
      sockets[0]!.open();
      await Promise.resolve();
    });
    await waitFor(() => expect(sockets[0]!.all('tool.register').length).toBeGreaterThan(0));

    await act(async () => {
      sockets[0]!.emit({
        type: 'tool.invoke',
        invokeId: 'i1',
        name: 'order.submit',
        args: { sku: 'A-1' },
      });
      await new Promise((r) => setTimeout(r, 20));
    });

    expect(onInvoke).toHaveBeenCalledWith({ sku: 'A-1' });
    const result = sockets[0]!.all('tool.result').at(-1);
    expect(result.invokeId).toBe('i1');
    expect(result.result.ok).toBe(true);
    expect(result.result.data).toEqual({ echo: 'A-1' });
  });

  it('does not re-register when parent re-renders with an inline params object', async () => {
    const { sockets, factory } = makeFactory();

    const Tree = ({ tick }: { tick: number }) => (
      <AiBridgeProvider wsUrl="ws://x/ws" socketFactory={factory}>
        <AiTool
          name="a.b"
          description={`描述 ${tick}`}
          params={{ type: 'object', properties: { x: { type: 'string' } } }}
          onInvoke={async () => ({ ok: true as const })}
        />
      </AiBridgeProvider>
    );

    const { rerender } = render(<Tree tick={0} />);
    await act(async () => {
      sockets[0]!.open();
      await Promise.resolve();
    });
    await waitFor(() => expect(sockets[0]!.all('tool.register').length).toBeGreaterThan(0));

    const before = sockets[0]!.all('tool.register').length;
    // 只改描述以外的东西（描述变了才应重注册）。这里 tick 进了 description，
    // 所以确实会重注册一次 —— 用它验证「不是每次渲染都重注册」即可。
    await act(async () => {
      rerender(<Tree tick={0} />);
      await new Promise((r) => setTimeout(r, 10));
    });
    const after = sockets[0]!.all('tool.register').length;
    expect(after).toBe(before); // 同样的 props 不产生额外注册
  });

  it('unregisters on unmount', async () => {
    const { sockets, factory } = makeFactory();
    const { unmount } = render(
      <AiBridgeProvider wsUrl="ws://x/ws" socketFactory={factory}>
        <AiTool name="x.y" description="d" params={{ type: 'object' }} onInvoke={async () => ({ ok: true as const })} />
      </AiBridgeProvider>,
    );
    await act(async () => {
      sockets[0]!.open();
      await Promise.resolve();
    });
    await waitFor(() => expect(sockets[0]!.all('tool.register').length).toBeGreaterThan(0));

    await act(async () => {
      unmount();
      await new Promise((r) => setTimeout(r, 10));
    });
    expect(sockets[0]!.all('tool.unregister').length).toBeGreaterThan(0);
  });
});

describe('AiChatPanel', () => {
  it('renders launcher and opens panel', async () => {
    const { sockets, factory } = makeFactory();
    render(
      <AiBridgeProvider wsUrl="ws://x/ws" socketFactory={factory}>
        <AiChatPanel title="下单助手" />
      </AiBridgeProvider>,
    );
    await act(async () => {
      sockets[0]!.open();
      await Promise.resolve();
    });

    const launcher = screen.getByRole('button', { name: '下单助手' });
    expect(launcher).toBeTruthy();
    act(() => launcher.click());
    expect(screen.getByRole('dialog', { name: '下单助手' })).toBeTruthy();
  });

  it('streams assistant deltas into one bubble', async () => {
    const { sockets, factory } = makeFactory();
    render(
      <AiBridgeProvider wsUrl="ws://x/ws" socketFactory={factory}>
        <AiChatPanel defaultOpen greeting={undefined} />
      </AiBridgeProvider>,
    );
    await act(async () => {
      sockets[0]!.open();
      await Promise.resolve();
    });

    await act(async () => {
      sockets[0]!.emit({ type: 'chat.delta', turnId: 't1', text: '下单' });
      sockets[0]!.emit({ type: 'chat.delta', turnId: 't1', text: '完成' });
      await new Promise((r) => setTimeout(r, 10));
    });

    expect(screen.getByText(/下单完成/)).toBeTruthy();
  });

  it('shows a system notice when cancelled', async () => {
    const { sockets, factory } = makeFactory();
    render(
      <AiBridgeProvider wsUrl="ws://x/ws" socketFactory={factory}>
        <AiChatPanel defaultOpen />
      </AiBridgeProvider>,
    );
    await act(async () => {
      sockets[0]!.open();
      await Promise.resolve();
    });

    await act(async () => {
      sockets[0]!.emit({ type: 'chat.done', turnId: 't1', stopReason: 'cancelled' });
      await new Promise((r) => setTimeout(r, 10));
    });

    expect(screen.getByText('已停止生成')).toBeTruthy();
  });

  it('renders an error bubble', async () => {
    const { sockets, factory } = makeFactory();
    render(
      <AiBridgeProvider wsUrl="ws://x/ws" socketFactory={factory}>
        <AiChatPanel defaultOpen />
      </AiBridgeProvider>,
    );
    await act(async () => {
      sockets[0]!.open();
      await Promise.resolve();
    });

    await act(async () => {
      sockets[0]!.emit({ type: 'chat.error', turnId: 't1', message: '模型不可用' });
      await new Promise((r) => setTimeout(r, 10));
    });

    expect(screen.getByText('模型不可用')).toBeTruthy();
  });
});

describe('同名工具引用计数', () => {
  it('一个承载者卸载时不会摘掉另一个仍存活的同名工具', async () => {
    const { sockets, factory } = makeFactory();
    const { rerender } = render(
      <AiBridgeProvider wsUrl="ws://x/ws" socketFactory={factory}>
        <AiTool name="dup.name" description="A" params={{ type: 'object' }} onInvoke={async () => ({ ok: true as const })} />
        <AiTool name="dup.name" description="B" params={{ type: 'object' }} onInvoke={async () => ({ ok: true as const })} />
      </AiBridgeProvider>,
    );
    await act(async () => {
      sockets[0]!.open();
      await Promise.resolve();
    });
    await waitFor(() => expect(sockets[0]!.all('tool.register').length).toBeGreaterThan(0));

    // 卸载其中一个（保留另一个）
    await act(async () => {
      rerender(
        <AiBridgeProvider wsUrl="ws://x/ws" socketFactory={factory}>
          <AiTool name="dup.name" description="A" params={{ type: 'object' }} onInvoke={async () => ({ ok: true as const })} />
        </AiBridgeProvider>,
      );
      await new Promise((r) => setTimeout(r, 20));
    });

    const last = sockets[0]!.all('tool.register').at(-1);
    const names = last.tools.map((t: any) => t.name);
    expect(names).toContain('dup.name');
  });
});
