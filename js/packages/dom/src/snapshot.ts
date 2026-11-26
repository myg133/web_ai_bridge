import type { Snapshot, SnapshotElement } from '@ai-bridge/core';
import type { ScannedElement } from './scanner';

export interface SnapshotContext {
  route?: string;
  title?: string;
  /** 页面重新挂载的代号；每次新的 mountAi 递增。 */
  epoch?: number;
}

/**
 * buildSnapshot 把一次扫描结果序列化为协议要求的 Snapshot。
 *
 * handle 按数组下标分配（h1、h2…），必须与 HandleTable.refresh 的分配顺序一致。
 */
export function buildSnapshot(
  scanned: ScannedElement[],
  rev: number,
  ctx: SnapshotContext,
): Snapshot {
  const elements: SnapshotElement[] = scanned.map((s, i) => {
    const el: SnapshotElement = {
      handle: `h${i + 1}`,
      tag: s.tag,
      enabled: s.enabled,
      visible: s.visible,
    };
    if (s.role !== undefined) el.role = s.role;
    if (s.label !== undefined) el.label = s.label;
    if (s.text !== undefined) el.text = s.text;
    if (s.value !== undefined) el.value = s.value;
    if (s.options !== undefined) el.options = s.options;
    return el;
  });

  const snap: Snapshot = { rev, elements };
  if (ctx.route !== undefined) snap.route = ctx.route;
  if (ctx.title !== undefined) snap.title = ctx.title;
  if (ctx.epoch !== undefined) snap.epoch = ctx.epoch;
  return snap;
}
