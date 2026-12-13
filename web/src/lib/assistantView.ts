import type { ThreadItem, ToolStep } from "../api/types";

export type ViewBlock =
  | { kind: "thinking"; text: string }
  | { kind: "tool"; step: ToolStep }
  | { kind: "text"; text: string };

export type AssistantView = {
  thinking: string;
  tools: ToolStep[];
  notes: string;
  answer: string;
};

export function assistantView(item: ThreadItem): AssistantView {
  const blocks = displaySequence(item);
  let lastTool = -1;
  blocks.forEach((block, index) => {
    if (block.kind === "tool") lastTool = index;
  });

  const thinking: string[] = [];
  const tools: ToolStep[] = [];
  const before: string[] = [];
  const after: string[] = [];
  blocks.forEach((block, index) => {
    if (block.kind === "thinking" && block.text) thinking.push(block.text);
    else if (block.kind === "tool") tools.push(block.step);
    else if (block.kind === "text" && block.text) {
      if (lastTool >= 0 && index > lastTool) after.push(block.text);
      else if (lastTool >= 0) before.push(block.text);
      else after.push(block.text);
    }
  });

  const rawAnswer = after.join("");
  const folded = foldNarration(rawAnswer);
  const processNotes = collapseRepeatedNarration(before.join(""));
  let answer = folded.text;
  let notes = processNotes;
  let thinkingText = thinking.join("");
  if (tools.length === 0 && folded.reduced && folded.parts.length > 6) {
    const earlier = folded.parts.slice(0, -4).join("\n");
    answer = folded.parts.slice(-4).join("\n\n");
    if (!thinkingText) thinkingText = earlier;
    else notes = earlier;
  }
  return {
    thinking: thinkingText,
    tools,
    notes: notes && notes !== answer ? notes : "",
    answer,
  };
}

export function displaySequence(item: ThreadItem): ViewBlock[] {
  if (item.timeline && item.timeline.length > 0) {
    const steps = new Map((item.steps ?? []).map((step) => [step.id, step]));
    const blocks: ViewBlock[] = [];
    for (const block of item.timeline) {
      if (block.kind === "thinking" && block.text) blocks.push({ kind: "thinking", text: block.text });
      else if (block.kind === "text" && block.text) blocks.push({ kind: "text", text: block.text });
      else if (block.kind === "tool" && block.step_id) {
        const step = steps.get(block.step_id);
        if (step) blocks.push({ kind: "tool", step });
      }
    }
    if (blocks.length > 0) return blocks;
  }
  const legacy: ViewBlock[] = [];
  if (item.thinking) legacy.push({ kind: "thinking", text: item.thinking });
  for (const step of item.steps ?? []) legacy.push({ kind: "tool", step });
  if (item.text) legacy.push({ kind: "text", text: item.text });
  return legacy;
}

export function collapseRepeatedNarration(text: string): string {
  return foldNarration(text).text;
}

function foldNarration(text: string): { text: string; parts: string[]; reduced: boolean } {
  const trimmed = text.replace(/\r\n/g, "\n").trim();
  if (!trimmed) return { text: "", parts: [], reduced: false };
  const parts = collapseRepeatingRuns(dropConsecutiveDuplicates(splitUtterances(trimmed)));
  const folded = joinUtterances(parts).trim();
  return { text: folded, parts, reduced: trimmed.length > folded.length * 1.15 };
}

function splitUtterances(text: string): string[] {
  const parts: string[] = [];
  let buf = "";
  for (let i = 0; i < text.length; i += 1) {
    const ch = text[i] ?? "";
    const next = text[i + 1] ?? "";
    buf += ch;
    if (ch === "。" || ch === "！" || ch === "？" || ch === "!" || ch === "?") {
      const piece = buf.trim();
      if (piece) parts.push(piece);
      buf = "";
    } else if (ch === "\n" && next === "\n") {
      const piece = buf.trim();
      if (piece) parts.push(piece);
      buf = "";
      while (text[i + 1] === "\n") i += 1;
    }
  }
  if (buf.trim()) parts.push(buf.trim());
  return parts;
}

function dropConsecutiveDuplicates(parts: string[]): string[] {
  const out: string[] = [];
  for (const part of parts) {
    if (out.length > 0 && out[out.length - 1] === part) continue;
    out.push(part);
  }
  return out;
}

function collapseRepeatingRuns(parts: string[]): string[] {
  const out: string[] = [];
  let i = 0;
  while (i < parts.length) {
    let k = 0;
    const remaining = parts.length - i;
    for (let cand = Math.floor(remaining / 2); cand >= 1; cand -= 1) {
      if (sameSlice(parts, i, i + cand, i + cand, i + 2 * cand)) {
        k = cand;
        break;
      }
    }
    if (k > 0) {
      out.push(...parts.slice(i, i + k));
      i += 2 * k;
    } else {
      out.push(parts[i] ?? "");
      i += 1;
    }
  }
  return out;
}

function sameSlice(parts: string[], a0: number, a1: number, b0: number, b1: number): boolean {
  if (a1 - a0 !== b1 - b0) return false;
  for (let i = 0; i < a1 - a0; i += 1) {
    if (parts[a0 + i] !== parts[b0 + i]) return false;
  }
  return true;
}

function joinUtterances(parts: string[]): string {
  let out = "";
  for (const part of parts) {
    if (!part) continue;
    if (!out) {
      out = part;
      continue;
    }
    if (out.endsWith("\n") || part.startsWith("\n")) out += part;
    else if (/[。！？!?]$/.test(out)) out += part;
    else out += `\n\n${part}`;
  }
  return out;
}
