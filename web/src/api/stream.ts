import { applyAguiEvent } from "../lib/agui";
import type { Sandbox, Thread, ThreadItem, TimelineBlock, ToolStep, WsEvent } from "./types";

export interface CursorVisual {
  action: string;
  x: number;
  y: number;
  toX: number;
  toY: number;
  label?: string;
  seq: number;
}

export function normalizeItem(item: ThreadItem): ThreadItem {
  return {
    ...item,
    text: item.text ?? "",
    steps: Array.isArray(item.steps) ? item.steps : [],
    timeline: Array.isArray(item.timeline) ? item.timeline : undefined,
    attachments: Array.isArray(item.attachments) ? item.attachments : [],
  };
}

export function applyWsEvent(items: ThreadItem[], ev: WsEvent): ThreadItem[] {
  const payload: unknown = ev.payload;
  switch (ev.type) {
    case "turn_started": {
      const item = asThreadItem(payload);
      return item ? upsertItem(items, normalizeItem(item), false) : items;
    }
    case "turn_done": {
      const item = asThreadItem(payload);
      return item ? upsertItem(items, normalizeItem(item), true) : items;
    }
    case "turn_phase": {
      const record = asRecord(payload);
      const phase = typeof record?.phase === "string" ? record.phase : "";
      if (!phase) return items;
      const itemId = typeof record?.item_id === "string" ? record.item_id : undefined;
      return mapAssistant(items, ev, itemId, (item) => ({
        ...item,
        phase,
        updated_at: ev.timestamp || item.updated_at,
      }));
    }
    case "thinking_delta":
    case "text_delta": {
      const record = asRecord(payload);
      const delta = typeof record?.delta === "string" ? record.delta : "";
      if (!delta) return items;
      const itemId = typeof record?.item_id === "string" ? record.item_id : undefined;
      const kind: TimelineBlock["kind"] = ev.type === "thinking_delta" ? "thinking" : "text";
      return mapAssistant(items, ev, itemId, (item) => {
        const terminal = isTerminal(item.status);
        return {
          ...item,
          thinking: ev.type === "thinking_delta" ? (item.thinking ?? "") + delta : item.thinking,
          text: ev.type === "text_delta" ? item.text + delta : item.text,
          timeline: appendTimeline(item.timeline, { kind, text: delta }),
          status: terminal ? item.status : "running",
          updated_at: ev.timestamp || item.updated_at,
        };
      });
    }
    case "agui": {
      const record = asRecord(payload);
      if (!record || typeof record.type !== "string") return items;
      const meta = asRecord(record.metadata);
      const itemId = typeof meta?.itemId === "string" ? meta.itemId : undefined;
      return mapAssistant(items, ev, itemId, (item) => applyAguiEvent(item, record));
    }
    case "tool_start":
    case "tool_end": {
      const record = asRecord(payload);
      const step = asToolStep(record?.step);
      if (!step) return items;
      const itemId = typeof record?.item_id === "string" ? record.item_id : undefined;
      const nextStep: ToolStep = { ...step, done: ev.type === "tool_end" ? true : step.done };
      return mapAssistant(items, ev, itemId, (item) => {
        const terminal = isTerminal(item.status);
        return {
          ...item,
          status: terminal ? item.status : "running",
          updated_at: ev.timestamp || item.updated_at,
          steps: mergeStep(item.steps ?? [], nextStep),
          timeline: appendTimeline(item.timeline, { kind: "tool", step_id: nextStep.id }),
        };
      });
    }
    default:
      return items;
  }
}

export function asSandbox(payload: unknown): Sandbox | null {
  const record = asRecord(payload);
  if (!record || typeof record.user_id !== "string" || typeof record.state !== "string") return null;
  return record as unknown as Sandbox;
}

export function asThread(payload: unknown): Thread | null {
  const record = asRecord(payload);
  if (!record || typeof record.id !== "string" || typeof record.title !== "string") return null;
  return record as unknown as Thread;
}

export function parseCursor(payload: unknown, seq: number): CursorVisual | null {
  const record = asRecord(payload);
  if (!record) return null;
  const action = typeof record.action === "string" ? record.action : "move";
  const label = typeof record.label === "string" ? record.label : undefined;
  return {
    action,
    x: asNumber(record.x),
    y: asNumber(record.y),
    toX: asNumber(record.to_x),
    toY: asNumber(record.to_y),
    label,
    seq,
  };
}

export function upsertThread(list: Thread[], thread: Thread): Thread[] {
  const exists = list.some((item) => item.id === thread.id);
  const next = exists ? list.map((item) => (item.id === thread.id ? thread : item)) : [thread, ...list];
  return [...next].sort((a, b) => (a.updated_at < b.updated_at ? 1 : a.updated_at > b.updated_at ? -1 : 0));
}

function upsertItem(items: ThreadItem[], item: ThreadItem, authoritative: boolean): ThreadItem[] {
  const idx = items.findIndex(
    (it) => it.id === item.id || (it.turn_id === item.turn_id && it.role === item.role),
  );
  if (idx < 0) return [...items, item];
  const prev = items[idx];
  if (!prev) return [...items, item];
  const timeline = item.timeline && item.timeline.length > 0 ? item.timeline : prev.timeline;
  const phase = authoritative
    ? item.status === "running"
      ? item.phase || prev.phase
      : undefined
    : item.phase || prev.phase;
  const merged: ThreadItem = authoritative
    ? {
        ...prev,
        ...item,
        steps: item.steps && item.steps.length > 0 ? item.steps : prev.steps ?? [],
        timeline,
        phase,
        attachments: item.attachments ?? prev.attachments,
      }
    : {
        ...prev,
        ...item,
        text: item.text || prev.text,
        thinking: item.thinking || prev.thinking,
        steps: item.steps && item.steps.length > 0 ? item.steps : prev.steps ?? [],
        timeline,
        phase,
        attachments: item.attachments && item.attachments.length > 0 ? item.attachments : prev.attachments,
      };
  const next = items.slice();
  next[idx] = merged;
  return next;
}

function mapAssistant(
  items: ThreadItem[],
  ev: WsEvent,
  itemId: string | undefined,
  update: (item: ThreadItem) => ThreadItem,
): ThreadItem[] {
  const idx = items.findIndex(
    (it) =>
      (itemId != null && it.id === itemId) ||
      (ev.turn_id != null && it.turn_id === ev.turn_id && it.role === "assistant"),
  );
  if (idx >= 0) {
    const current = items[idx];
    if (!current) return items;
    const next = items.slice();
    next[idx] = update(current);
    return next;
  }
  const now = ev.timestamp || new Date().toISOString();
  const shell: ThreadItem = {
    id: itemId || `live-${ev.turn_id || "turn"}`,
    thread_id: ev.thread_id || "",
    turn_id: ev.turn_id || "",
    role: "assistant",
    status: "running",
    text: "",
    created_at: now,
    updated_at: now,
    steps: [],
  };
  return [...items, update(shell)];
}

function mergeStep(steps: ToolStep[], step: ToolStep): ToolStep[] {
  const idx = steps.findIndex((item) => item.id === step.id);
  if (idx < 0) return [...steps, step];
  const prev = steps[idx];
  if (!prev) return [...steps, step];
  const next = steps.slice();
  next[idx] = {
    ...prev,
    ...step,
    name: step.name || prev.name,
    args: step.args !== undefined ? step.args : prev.args,
    output: step.output !== undefined ? step.output : prev.output,
    is_error: step.is_error !== undefined ? step.is_error : prev.is_error,
    started_at: step.started_at || prev.started_at,
    duration_ms: step.duration_ms ?? prev.duration_ms,
  };
  return next;
}

function appendTimeline(timeline: TimelineBlock[] | undefined, block: TimelineBlock): TimelineBlock[] {
  const next = timeline ? timeline.slice() : [];
  if ((block.kind === "thinking" || block.kind === "text") && next.length > 0) {
    const tail = next[next.length - 1];
    if (tail && tail.kind === block.kind) {
      next[next.length - 1] = { ...tail, text: (tail.text ?? "") + (block.text ?? "") };
      return next;
    }
  }
  if (block.kind === "tool" && next.some((item) => item.kind === "tool" && item.step_id === block.step_id)) {
    return next;
  }
  next.push(block);
  return next;
}

function asThreadItem(payload: unknown): ThreadItem | null {
  const record = asRecord(payload);
  if (!record || typeof record.id !== "string" || typeof record.turn_id !== "string") return null;
  if (record.role !== "user" && record.role !== "assistant") return null;
  return record as unknown as ThreadItem;
}

function asToolStep(value: unknown): ToolStep | null {
  const record = asRecord(value);
  if (!record || typeof record.id !== "string" || typeof record.name !== "string") return null;
  const step: ToolStep = {
    id: record.id,
    name: record.name,
    done: record.done === true,
  };
  if ("args" in record) step.args = record.args;
  if (typeof record.output === "string") step.output = record.output;
  if (typeof record.is_error === "boolean") step.is_error = record.is_error;
  if (typeof record.started_at === "number") step.started_at = record.started_at;
  if (typeof record.duration_ms === "number") step.duration_ms = record.duration_ms;
  return step;
}

function asRecord(value: unknown): Record<string, unknown> | null {
  if (!value || typeof value !== "object" || Array.isArray(value)) return null;
  return value as Record<string, unknown>;
}

function asNumber(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) ? value : 0;
}

function isTerminal(status: ThreadItem["status"]): boolean {
  return status === "completed" || status === "failed" || status === "stopped";
}
