import type { ThreadItem } from "../api/types.ts";
import { applyAguiEvent, displayBlocks } from "./agui.ts";

function item(): ThreadItem {
  return {
    id: "item-1",
    thread_id: "t",
    turn_id: "run-1",
    role: "assistant",
    status: "running",
    text: "",
    created_at: "2026-12-13T00:00:00Z",
    updated_at: "2026-12-13T00:00:00Z",
  };
}

function assert(cond: boolean, msg: string) {
  if (!cond) throw new Error(msg);
}

const events = [
  { type: "RUN_STARTED", threadId: "t", runId: "run-1", metadata: { itemId: "item-1" } },
  { type: "STEP_STARTED", stepName: "thinking", metadata: { itemId: "item-1" } },
  { type: "ACTIVITY_SNAPSHOT", messageId: "item-1:phase", activityType: "phase", content: { name: "thinking" }, metadata: { itemId: "item-1" } },
  { type: "REASONING_MESSAGE_CONTENT", messageId: "r", delta: "plan", metadata: { itemId: "item-1" } },
  { type: "TEXT_MESSAGE_CONTENT", messageId: "a", delta: "hello", metadata: { itemId: "item-1" } },
  { type: "TOOL_CALL_START", toolCallId: "s1", toolCallName: "bash_exec", metadata: { itemId: "item-1" } },
  { type: "TOOL_CALL_ARGS", toolCallId: "s1", delta: '{"cmd":"ls"}', metadata: { itemId: "item-1" } },
  { type: "TOOL_CALL_RESULT", toolCallId: "s1", messageId: "s1:result", content: "a.txt", metadata: { itemId: "item-1" } },
  { type: "RUN_FINISHED", outcome: { type: "success" }, metadata: { itemId: "item-1" } },
];

let current = item();
for (const ev of events) current = applyAguiEvent(current, ev);

assert(current.thinking === "plan", current.thinking ?? "");
assert(current.text === "hello", current.text);
assert(current.steps?.[0]?.name === "bash_exec", JSON.stringify(current.steps));
assert((current.steps?.[0]?.args as { cmd?: string })?.cmd === "ls", JSON.stringify(current.steps?.[0]?.args));
assert(current.steps?.[0]?.output === "a.txt" && current.steps?.[0]?.done === true, JSON.stringify(current.steps));
assert(current.status === "completed", current.status);

const kinds = displayBlocks(current).map((block) => block.kind);
for (const kind of ["step", "activity", "thinking", "text", "tool"]) {
  assert(kinds.includes(kind), kinds.join(","));
}

console.log("agui tests ok");
