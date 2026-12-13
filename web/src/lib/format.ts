import type { Sandbox, ToolStep } from "../api/types";

const resumeTier: Record<string, string> = {
  hot: "热恢复",
  memory: "内存恢复",
  disk: "磁盘恢复",
  cold: "冷启动",
};

export function formatDurationMs(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return "";
  if (ms >= 1000) return `${(ms / 1000).toFixed(1)}s`;
  return `${Math.round(ms)}ms`;
}

function formatResumeMs(ms: number): string {
  return formatDurationMs(ms);
}

export function stateLabel(state: string): string {
  switch (state) {
    case "running":
      return "运行中";
    case "paused":
      return "已暂停";
    case "stopped":
      return "已停止";
    default:
      return state;
  }
}

export function resumeLabel(sandbox: Sandbox): string {
  if (!sandbox.last_resume_tier) return "";
  const tier = resumeTier[sandbox.last_resume_tier] ?? sandbox.last_resume_tier;
  if (typeof sandbox.last_resume_ms === "number") {
    return `${tier} · ${formatResumeMs(sandbox.last_resume_ms)}`;
  }
  return tier;
}

export function formatBytes(size: number): string {
  if (!Number.isFinite(size) || size < 0) return "";
  if (size < 1024) return `${size} B`;
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(size < 10 * 1024 ? 1 : 0)} KB`;
  return `${(size / (1024 * 1024)).toFixed(1)} MB`;
}

export function formatWhen(iso: string | undefined): string {
  if (!iso) return "";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime()) || date.getUTCFullYear() < 2000) return "";
  const now = new Date();
  if (date.toDateString() === now.toDateString()) {
    return date.toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit" });
  }
  return date.toLocaleDateString("zh-CN", { month: "short", day: "numeric" });
}

export function pretty(value: unknown): string {
  if (typeof value === "string") return value;
  try {
    return JSON.stringify(value, null, 2) ?? "";
  } catch {
    return "";
  }
}

export function previewValue(value: unknown, max = 140): string {
  if (value == null) return "";
  const raw = typeof value === "string" ? value : pretty(value).replace(/\s+/g, " ");
  if (!raw) return "";
  return raw.length > max ? `${raw.slice(0, max)}…` : raw;
}

export function toolSummary(step: Pick<ToolStep, "name" | "args">): string {
  const args = argRecord(step.args);
  switch (step.name) {
    case "bash_exec": {
      const cmd = (str(args?.cmd) || str(args?.command)).split("\n")[0]?.trim() ?? "";
      return cmd ? `$ ${cmd}` : "$";
    }
    case "file_read": {
      const path = str(args?.path) || "文件";
      const start = num(args?.start_line);
      const end = num(args?.end_line);
      if (start != null && end != null) return `读取 ${path}:${start}-${end}`;
      if (start != null) return `读取 ${path}:${start}`;
      if (end != null) return `读取 ${path}:${end}`;
      return `读取 ${path}`;
    }
    case "file_write":
      return `写入 ${str(args?.path) || "文件"}`;
    case "file_list":
      return `列出 ${str(args?.path) || "/workspace"}`;
    case "browser":
      return browserSummary(str(args?.action), args);
    case "desktop":
      return desktopSummary(str(args?.action), args);
    default:
      return step.name || "工具";
  }
}

function browserSummary(action: string, args: Record<string, unknown> | null): string {
  switch (action) {
    case "open":
      return str(args?.url) ? `打开 ${str(args?.url)}` : "打开";
    case "snapshot":
      return "读取页面元素";
    case "click":
      return str(args?.ref) ? `点击 ${str(args?.ref)}` : "点击";
    case "type":
      return str(args?.ref) ? `输入 ${str(args?.ref)}` : "输入";
    case "press":
      return str(args?.key) ? `按键 ${str(args?.key)}` : "按键";
    case "scroll":
      return "滚动页面";
    case "screenshot":
      return "网页截图";
    default:
      return action ? `浏览器 ${action}` : "浏览器";
  }
}

function desktopSummary(action: string, args: Record<string, unknown> | null): string {
  const point = coord(args);
  switch (action) {
    case "click":
      return point ? `桌面点击 ${point}` : "桌面点击";
    case "double_click":
      return point ? `桌面双击 ${point}` : "桌面双击";
    case "right_click":
      return point ? `桌面右键 ${point}` : "桌面右键";
    case "drag":
      return "桌面拖拽";
    case "key":
      return str(args?.key) ? `桌面按键 ${str(args?.key)}` : "桌面按键";
    case "type":
      return "桌面输入";
    case "scroll":
      return "桌面滚动";
    case "screenshot":
      return "桌面截图";
    default:
      return action ? `桌面 ${action}` : "桌面";
  }
}

function coord(args: Record<string, unknown> | null): string {
  const x = num(args?.x);
  const y = num(args?.y);
  if (x == null || y == null) return "";
  return `(${x}, ${y})`;
}

function argRecord(value: unknown): Record<string, unknown> | null {
  if (typeof value === "string") {
    try {
      return argRecord(JSON.parse(value));
    } catch {
      return null;
    }
  }
  if (!value || typeof value !== "object" || Array.isArray(value)) return null;
  return value as Record<string, unknown>;
}

function str(value: unknown): string {
  if (typeof value === "string") return value;
  if (typeof value === "number" && Number.isFinite(value)) return String(value);
  return "";
}

function num(value: unknown): number | null {
  if (typeof value === "number" && Number.isFinite(value)) return value;
  if (typeof value === "string" && value.trim() !== "" && Number.isFinite(Number(value))) return Number(value);
  return null;
}

export function splitFences(text: string): Array<{ kind: "text"; text: string } | { kind: "code"; lang: string; text: string }> {
  const parts: Array<{ kind: "text"; text: string } | { kind: "code"; lang: string; text: string }> = [];
  const re = /```([^\n`]*)\n?([\s\S]*?)```/g;
  let last = 0;
  for (const match of text.matchAll(re)) {
    const index = match.index ?? 0;
    if (index > last) {
      parts.push({ kind: "text", text: text.slice(last, index) });
    }
    parts.push({ kind: "code", lang: (match[1] ?? "").trim(), text: match[2] ?? "" });
    last = index + match[0].length;
  }
  if (last < text.length) parts.push({ kind: "text", text: text.slice(last) });
  if (parts.length === 0) parts.push({ kind: "text", text });
  return parts.filter((part) => part.text.length > 0);
}
