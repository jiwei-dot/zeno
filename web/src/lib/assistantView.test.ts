import type { ThreadItem } from "../api/types.ts";
import { assistantView, collapseRepeatedNarration } from "./assistantView.ts";

const pelican = [
  "上一版又丑又是静图。我按这个意见重画，并让轮子、踏板和身体一起动起来。",
  "上一版又丑又是静图。我按这个意见重画，并让轮子、踏板和身体一起动起来。",
  "旧图是静态的，形状也挤在一起。我改成更干净的插画，并让车轮、踏板和身体一起循环动起来。",
  "旧图是静态的，形状也挤在一起。我改成更干净的插画，并让车轮、踏板和身体一起循环动起来。",
  "鹈鹕悬在坐垫上面，两只脚也叠在一起。我把它坐实，并把踏板行程拉开。",
  "鹈鹕悬在坐垫上面，两只脚也叠在一起。我把它坐实，并把踏板行程拉开。",
  "身体已经坐上坐垫了。腿还在打结，我改成两节的蹬踏，避免脚绕成一团。",
  "身体已经坐上坐垫了。腿还在打结，我改成两节的蹬踏，避免脚绕成一团。",
  "已经重画好了，现在会动。文件还是 `/workspace/pelican-bicycle.svg`，直接打开这个文件就能看到动画。",
  "鹈鹕坐在鞍座上，翅膀扶着车把，嘴里衔着鱼。车轮在转，脚踏带着蹼足一上一下，身体跟着轻轻起伏，云和海浪也在往后退。",
  "已经重画好了，现在会动。文件还是 `/workspace/pelican-bicycle.svg`，直接打开这个文件就能看到动画。",
  "鹈鹕坐在鞍座上，翅膀扶着车把，嘴里衔着鱼。车轮在转，脚踏带着蹼足一上一下，身体跟着轻轻起伏，云和海浪也在往后退。",
].join("");

function item(partial: Partial<ThreadItem>): ThreadItem {
  return {
    id: "1",
    thread_id: "t",
    turn_id: "u",
    role: "assistant",
    engine: "grok",
    text: "",
    status: "completed",
    created_at: "2026-12-13T00:00:00Z",
    updated_at: "2026-12-13T00:00:10Z",
    ...partial,
  };
}

function assert(cond: boolean, msg: string) {
  if (!cond) throw new Error(msg);
}

const folded = collapseRepeatedNarration(pelican);
assert(!folded.includes("上一版又丑又是静图。上一版又丑又是静图"), folded);
assert(folded.includes("已经重画好了，现在会动"), folded);
assert((folded.match(/上一版又丑又是静图/g) ?? []).length === 1, folded);

const view = assistantView(item({ text: pelican, timeline: [{ kind: "text", text: pelican }] }));
assert(view.answer.includes("鹈鹕坐在鞍座上"), view.answer);
assert(view.answer.includes("已经重画好了"), view.answer);
assert(view.answer.includes("\n\n"), view.answer);
assert(!view.answer.includes("上一版又丑又是静图"), view.answer);
assert(view.thinking.includes("上一版又丑又是静图"), view.thinking);
assert(view.thinking.includes("\n"), view.thinking);
assert(!view.thinking.includes("鹈鹕坐在鞍座上"), view.thinking);
assert(view.notes === "", view.notes);
assert(view.tools.length === 0, String(view.tools.length));

const withTools = assistantView(
  item({
    text: "完成了。",
    timeline: [
      { kind: "text", text: "先看一下目录。" },
      { kind: "tool", step_id: "s1" },
      { kind: "text", text: "目录里有 svg。\n\n完成了。" },
    ],
    steps: [{ id: "s1", name: "file_list", done: true }],
  }),
);
assert(withTools.tools.length === 1 && withTools.tools[0]?.name === "file_list", JSON.stringify(withTools.tools));
assert(withTools.answer.includes("完成了"), withTools.answer);
assert(withTools.notes.includes("先看一下目录"), withTools.notes);

console.log("assistantView tests ok");
