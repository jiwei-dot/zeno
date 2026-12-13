import { useEffect, useRef, useState } from "react";
import { AlertCircle, ArrowDown, Check, ChevronDown, Copy, Loader2, Paperclip } from "lucide-react";
import type { ThreadItem, ToolStep } from "../api/types";
import { formatBytes, formatDurationMs, formatWhen, pretty, toolSummary } from "../lib/format";
import { EngineBadge } from "./EngineBadge";
import { RichText } from "./RichText";

const QUICK_PROMPTS = [
  "查看 /workspace 里有哪些文件",
  "打开 Chrome 访问示例网页并截图",
  "在 /workspace 创建一个小网页项目",
];

export function MessageList({
  items,
  loading,
  onQuickPrompt,
}: {
  items: ThreadItem[];
  loading?: boolean;
  onQuickPrompt?: (text: string) => void;
}) {
  const scroller = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  const [away, setAway] = useState(false);

  useEffect(() => {
    const el = scroller.current;
    if (!el || !stick.current) return;
    el.scrollTop = el.scrollHeight;
  }, [items]);

  function syncStick(el: HTMLDivElement) {
    const near = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
    stick.current = near;
    const next = !near && items.length > 0;
    setAway((prev) => (prev === next ? prev : next));
  }

  function jump() {
    const el = scroller.current;
    if (!el) return;
    el.scrollTo({ top: el.scrollHeight, behavior: "smooth" });
    stick.current = true;
    setAway(false);
  }

  return (
    <div className="timeline-wrap">
      <div className="timeline" ref={scroller} onScroll={(event) => syncStick(event.currentTarget)}>
        <div className="read-col">
          {items.length === 0 ? (
            <div className="timeline-empty">
              {loading ? (
                <p>正在加载对话…</p>
              ) : (
                <>
                  <p>发一条消息，开始这段对话。</p>
                  {onQuickPrompt ? (
                    <div className="quick-row">
                      {QUICK_PROMPTS.map((prompt) => (
                        <button key={prompt} type="button" className="quick-pill" onClick={() => onQuickPrompt(prompt)}>
                          {prompt}
                        </button>
                      ))}
                    </div>
                  ) : null}
                </>
              )}
            </div>
          ) : (
            items.map((item) => <Message key={item.id} item={item} />)
          )}
        </div>
      </div>
      {away ? (
        <button type="button" className="jump" onClick={jump}>
          <ArrowDown size={14} />
          回到底部
        </button>
      ) : null}
    </div>
  );
}

function Message({ item }: { item: ThreadItem }) {
  if (item.role === "user") {
    return (
      <article className="msg user">
        <div className="bubble">
          {item.text ? <p className="prose">{item.text}</p> : null}
          {item.attachments && item.attachments.length > 0 ? (
            <div className="chips">
              {item.attachments.map((file) => (
                <span key={file.id} className="chip" title={file.workspace_path}>
                  <Paperclip size={12} />
                  <span>{file.name}</span>
                  <em>{formatBytes(file.size)}</em>
                </span>
              ))}
            </div>
          ) : null}
        </div>
      </article>
    );
  }

  const streaming = item.status === "running";
  const now = useNow(streaming);
  const sequence = displaySequence(item);
  const { process, response } = splitProcess(sequence);
  const when = formatWhen(item.created_at);
  const showResponse = response.length > 0 || (streaming && item.phase === "responding");
  const responseCaret = streaming && (item.phase === "responding" || (!item.phase && response.length > 0));
  return (
    <article className={`msg assistant status-${item.status}`}>
      <header className="msg-meta">
        <EngineBadge engine={item.engine} />
        {item.model_id ? <span className="model">{item.model_id}</span> : null}
        <StatusPill
          status={item.status}
          phase={item.phase}
          elapsed={elapsedSeconds(item.created_at, now)}
          toolLabel={activeToolLabel(item)}
        />
        <span className="msg-tools">
          {when ? (
            <time className="msg-when" dateTime={item.created_at} title={localStamp(item.created_at)}>
              {when}
            </time>
          ) : null}
          {response ? <CopyButton text={response} /> : null}
        </span>
      </header>
      {process.length > 0 ? (
        <ProcessTimeline item={item} blocks={process} now={now} streaming={streaming} />
      ) : null}
      {showResponse ? <RichText text={response} streaming={responseCaret} /> : null}
      {item.error ? (
        <div className="alert slim" role="alert">
          <AlertCircle size={15} />
          <span>{item.error}</span>
        </div>
      ) : null}
    </article>
  );
}

function localStamp(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return date.toLocaleString();
}

function CopyButton({ text }: { text: string }) {
  const [copied, setCopied] = useState(false);
  const timer = useRef<number | null>(null);

  useEffect(
    () => () => {
      if (timer.current != null) window.clearTimeout(timer.current);
    },
    [],
  );

  return (
    <button
      type="button"
      className={copied ? "copy-btn msg-copy on" : "copy-btn msg-copy"}
      aria-label={copied ? "已复制" : "复制消息"}
      onClick={() => {
        void navigator.clipboard
          .writeText(text)
          .then(() => {
            setCopied(true);
            if (timer.current != null) window.clearTimeout(timer.current);
            timer.current = window.setTimeout(() => setCopied(false), 1400);
          })
          .catch(() => setCopied(false));
      }}
    >
      {copied ? <Check size={12} /> : <Copy size={12} />}
      <span>{copied ? "已复制" : "复制"}</span>
    </button>
  );
}

function useNow(active: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    setNow(Date.now());
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [active]);
  return now;
}

function elapsedSeconds(iso: string, now: number): number {
  const start = Date.parse(iso);
  if (!Number.isFinite(start)) return 0;
  return Math.max(0, Math.floor((now - start) / 1000));
}

function StatusPill({
  status,
  phase,
  elapsed,
  toolLabel,
}: {
  status: ThreadItem["status"];
  phase?: string;
  elapsed: number;
  toolLabel: string;
}) {
  if (status === "running") {
    let label = `连接引擎 · ${elapsed}s`;
    if (phase === "thinking") label = `思考中 · ${elapsed}s`;
    else if (phase === "tool") label = `执行 ${toolLabel} · ${elapsed}s`;
    else if (phase === "responding") label = `生成回复 · ${elapsed}s`;
    return (
      <span className="pill live">
        <Loader2 size={12} className="spin" />
        <span className="pill-text">{label}</span>
      </span>
    );
  }
  if (status === "failed") return <span className="pill bad">失败</span>;
  if (status === "stopped") return <span className="pill">已停止</span>;
  return null;
}

type ViewBlock =
  | { kind: "thinking"; text: string }
  | { kind: "tool"; step: ToolStep }
  | { kind: "text"; text: string };

function displaySequence(item: ThreadItem): ViewBlock[] {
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

function splitProcess(blocks: ViewBlock[]): { process: ViewBlock[]; response: string } {
  let lastTool = -1;
  blocks.forEach((block, index) => {
    if (block.kind === "tool") lastTool = index;
  });
  if (lastTool < 0) {
    return {
      process: blocks.filter((block) => block.kind === "thinking"),
      response: blocks.flatMap((block) => (block.kind === "text" ? [block.text] : [])).join(""),
    };
  }
  const process: ViewBlock[] = [];
  const response: string[] = [];
  blocks.forEach((block, index) => {
    if (block.kind === "text" && index > lastTool) response.push(block.text);
    else process.push(block);
  });
  return { process, response: response.join("") };
}

function activeToolLabel(item: ThreadItem): string {
  const steps = item.steps ?? [];
  const running = [...steps].reverse().find((step) => !step.done);
  const step = running ?? steps[steps.length - 1];
  return step ? toolSummary(step) : "工具";
}

function processStats(blocks: ViewBlock[], item: ThreadItem): { steps: number; errors: number; duration: number } {
  let steps = 0;
  let errors = 0;
  let toolMs = 0;
  for (const block of blocks) {
    if (block.kind === "thinking" || block.kind === "tool") steps += 1;
    if (block.kind === "tool") {
      if (block.step.is_error) errors += 1;
      if (typeof block.step.duration_ms === "number") toolMs += block.step.duration_ms;
    }
  }
  const start = Date.parse(item.created_at);
  const end = Date.parse(item.updated_at);
  const wall = Number.isFinite(start) && Number.isFinite(end) && end > start ? end - start : 0;
  return { steps, errors, duration: wall > 0 ? wall : toolMs };
}

function ProcessTimeline({
  item,
  blocks,
  now,
  streaming,
}: {
  item: ThreadItem;
  blocks: ViewBlock[];
  now: number;
  streaming: boolean;
}) {
  const collapsible = item.status === "completed";
  const [open, setOpen] = useState(false);
  const stats = processStats(blocks, item);
  const duration = stats.duration > 0 ? formatDurationMs(stats.duration) : "";
  return (
    <section className="process">
      {collapsible ? (
        <button type="button" className="process-toggle" aria-expanded={open} onClick={() => setOpen((value) => !value)}>
          <ChevronDown size={14} className={open ? "chev open" : "chev"} />
          <span>
            执行过程 · {stats.steps} 步{duration ? ` · 用时 ${duration}` : ""}
          </span>
          {stats.errors > 0 ? <span className="process-errors">{stats.errors} 个错误</span> : null}
        </button>
      ) : null}
      {!collapsible || open ? (
        <ol className="process-rail">
          {blocks.map((block, index) => (
            <li className="process-block" key={`${block.kind}-${index}`}>
              {block.kind === "thinking" ? (
                <pre className="process-thinking">
                  {block.text}
                  {streaming && item.phase === "thinking" && index === blocks.length - 1 ? (
                    <span className="caret" aria-hidden="true" />
                  ) : null}
                </pre>
              ) : null}
              {block.kind === "text" ? <div className="process-text">{block.text}</div> : null}
              {block.kind === "tool" ? <ToolCard step={block.step} now={now} /> : null}
            </li>
          ))}
        </ol>
      ) : null}
    </section>
  );
}

function ToolCard({ step, now }: { step: ToolStep; now: number }) {
  const [open, setOpen] = useState(false);
  const summary = toolSummary(step);
  const liveMs = !step.done && step.started_at ? Math.max(0, now - step.started_at) : 0;
  const timing = step.done
    ? typeof step.duration_ms === "number"
      ? formatDurationMs(step.duration_ms)
      : ""
    : `${Math.floor(liveMs / 1000)}s`;
  return (
    <div className={`tool-card ${step.is_error ? "is-error" : ""} ${step.done ? "done" : "live"}`}>
      <button type="button" className="tool-line" aria-expanded={open} onClick={() => setOpen((value) => !value)}>
        <ToolIcon step={step} />
        <span className="tool-sum">{summary}</span>
        {timing ? <span className="tool-dur">{timing}</span> : null}
      </button>
      {open ? (
        <div className={step.is_error ? "tool-detail is-error" : "tool-detail"}>
          <h4>参数</h4>
          <pre>{step.args != null ? pretty(step.args) : "—"}</pre>
          <h4>输出</h4>
          <pre>{step.output ? formatOutput(step.output) : step.done ? "—" : "…"}</pre>
        </div>
      ) : null}
    </div>
  );
}

function formatOutput(output: string): string {
  const trimmed = output.trim();
  if ((trimmed.startsWith("{") && trimmed.endsWith("}")) || (trimmed.startsWith("[") && trimmed.endsWith("]"))) {
    try {
      return JSON.stringify(JSON.parse(trimmed), null, 2);
    } catch {
      return output;
    }
  }
  return output;
}

function ToolIcon({ step }: { step: ToolStep }) {
  if (!step.done) return <Loader2 size={14} className="spin" />;
  if (step.is_error) return <AlertCircle size={14} className="bad" />;
  return <Check size={14} className="ok" />;
}
