import type { ThreadItem, TimelineBlock, ToolStep } from "../api/types";
import { assistantView } from "./assistantView";

export type AguiEvent = Record<string, unknown>;

export function applyAguiEvent(item: ThreadItem, ev: AguiEvent): ThreadItem {
  const type = typeof ev.type === "string" ? ev.type : "";
  const terminal = item.status === "completed" || item.status === "failed" || item.status === "stopped";
  const next: ThreadItem = {
    ...item,
    status: terminal ? item.status : "running",
    updated_at: new Date().toISOString(),
  };
  switch (type) {
    case "REASONING_MESSAGE_CONTENT": {
      const delta = str(ev.delta);
      next.thinking = (next.thinking ?? "") + delta;
      next.timeline = appendText(next.timeline, "thinking", delta);
      next.phase = "thinking";
      break;
    }
    case "TEXT_MESSAGE_CONTENT": {
      const delta = str(ev.delta);
      next.text = (next.text ?? "") + delta;
      next.timeline = appendText(next.timeline, "text", delta);
      next.phase = "responding";
      break;
    }
    case "TOOL_CALL_START": {
      const id = str(ev.toolCallId);
      const name = str(ev.toolCallName) || "tool";
      if (!id) break;
      next.steps = mergeStep(next.steps, { id, name, done: false });
      next.timeline = appendTool(next.timeline, id);
      next.phase = "tool";
      break;
    }
    case "TOOL_CALL_ARGS": {
      const id = str(ev.toolCallId);
      const prev = (next.steps ?? []).find((step) => step.id === id);
      const raw = argText(prev?.args) + str(ev.delta);
      next.steps = mergeStep(next.steps, {
        id,
        name: prev?.name || "tool",
        args: parseArgs(raw),
        done: prev?.done ?? false,
      });
      break;
    }
    case "TOOL_CALL_RESULT": {
      const id = str(ev.toolCallId);
      const prev = (next.steps ?? []).find((step) => step.id === id);
      const meta = record(ev.metadata);
      next.steps = mergeStep(next.steps, {
        id,
        name: prev?.name || "tool",
        args: prev?.args,
        output: typeof ev.content === "string" ? ev.content : JSON.stringify(ev.content ?? ""),
        is_error: meta?.isError === true,
        done: true,
      });
      break;
    }
    case "ACTIVITY_SNAPSHOT": {
      const messageId = str(ev.messageId);
      const activityType = str(ev.activityType);
      const content = record(ev.content) ?? {};
      next.timeline = upsertActivity(next.timeline, messageId, activityType, content);
      if (typeof content.name === "string" && content.name) next.phase = content.name;
      break;
    }
    case "STEP_STARTED": {
      const name = str(ev.stepName);
      next.timeline = upsertStep(next.timeline, name, false);
      if (name) next.phase = name;
      break;
    }
    case "STEP_FINISHED": {
      next.timeline = upsertStep(next.timeline, str(ev.stepName), true);
      break;
    }
    case "RUN_ERROR": {
      next.status = "failed";
      next.error = str(ev.message);
      next.phase = undefined;
      break;
    }
    case "RUN_FINISHED": {
      const outcome = record(ev.outcome);
      next.status = outcome?.type === "cancelled" ? "stopped" : "completed";
      next.phase = undefined;
      break;
    }
    default:
      break;
  }
  return next;
}

export function displayBlocks(item: ThreadItem): TimelineBlock[] {
  const timeline = item.timeline ?? [];
  const structured = timeline.some((block) => block.kind !== "text");
  if (!structured && !item.thinking && (item.steps ?? []).length === 0) {
    const view = assistantView(item);
    const blocks: TimelineBlock[] = [];
    if (view.thinking) blocks.push({ kind: "thinking", text: view.thinking });
    if (view.notes) blocks.push({ kind: "activity", activity_type: "notes", text: view.notes, content: { text: view.notes } });
    if (view.answer) blocks.push({ kind: "text", text: view.answer });
    if (blocks.length > 0) return blocks;
  }
  return timeline;
}

function appendText(timeline: TimelineBlock[] | undefined, kind: "thinking" | "text", text: string): TimelineBlock[] {
  const next = timeline ? timeline.slice() : [];
  const tail = next[next.length - 1];
  if (tail && tail.kind === kind) {
    next[next.length - 1] = { ...tail, text: (tail.text ?? "") + text };
    return next;
  }
  next.push({ kind, text });
  return next;
}

function appendTool(timeline: TimelineBlock[] | undefined, id: string): TimelineBlock[] {
  const next = timeline ? timeline.slice() : [];
  if (next.some((block) => block.kind === "tool" && block.step_id === id)) return next;
  next.push({ kind: "tool", step_id: id });
  return next;
}

function upsertActivity(
  timeline: TimelineBlock[] | undefined,
  messageId: string,
  activityType: string,
  content: Record<string, unknown>,
): TimelineBlock[] {
  const next = timeline ? timeline.slice() : [];
  const block: TimelineBlock = {
    kind: "activity",
    message_id: messageId,
    activity_type: activityType,
    content,
    text: activityText(activityType, content),
  };
  const idx = next.findIndex((item) => item.kind === "activity" && item.message_id === messageId);
  if (idx >= 0) next[idx] = block;
  else next.push(block);
  return next;
}

function upsertStep(timeline: TimelineBlock[] | undefined, name: string, done: boolean): TimelineBlock[] {
  if (!name) return timeline ? timeline.slice() : [];
  const next = timeline ? timeline.slice() : [];
  const idx = next.findIndex((item) => item.kind === "step" && item.step_name === name);
  if (idx >= 0) {
    const prev = next[idx];
    next[idx] = { ...prev, done: done || prev?.done };
    return next;
  }
  next.push({ kind: "step", step_name: name, done, text: name });
  return next;
}

function activityText(activityType: string, content: Record<string, unknown>): string {
  if (typeof content.name === "string" && content.name) return content.name;
  if (typeof content.text === "string") return content.text;
  return activityType;
}

function mergeStep(steps: ToolStep[] | undefined, step: ToolStep): ToolStep[] {
  const next = steps ? steps.slice() : [];
  const idx = next.findIndex((item) => item.id === step.id);
  if (idx < 0) return [...next, step];
  const prev = next[idx];
  next[idx] = {
    ...prev,
    ...step,
    name: step.name || prev?.name || "tool",
    args: step.args !== undefined ? step.args : prev?.args,
    output: step.output !== undefined ? step.output : prev?.output,
  };
  return next;
}

function argText(args: unknown): string {
  if (typeof args === "string") return args;
  if (args == null) return "";
  try {
    return JSON.stringify(args);
  } catch {
    return "";
  }
}

function parseArgs(raw: string): unknown {
  if (!raw) return undefined;
  try {
    return JSON.parse(raw);
  } catch {
    return raw;
  }
}

function str(value: unknown): string {
  return typeof value === "string" ? value : "";
}

function record(value: unknown): Record<string, unknown> | null {
  if (!value || typeof value !== "object" || Array.isArray(value)) return null;
  return value as Record<string, unknown>;
}
