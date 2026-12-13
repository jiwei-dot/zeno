import { useEffect, useRef, useState, type PointerEvent as ReactPointerEvent } from "react";
import {
  AlertCircle,
  Check,
  Copy,
  Hand,
  Loader2,
  Maximize2,
  Minimize2,
  Pause,
  Play,
  RotateCcw,
  Square,
  X,
} from "lucide-react";
import type { CursorVisual } from "../api/stream";
import type { Sandbox } from "../api/types";
import { resumeLabel, stateLabel } from "../lib/format";
import { FileBrowser } from "./FileBrowser";
import { VncView } from "./VncView";

export function CloudDrawer({
  sandbox,
  cursor,
  busy,
  error,
  open,
  width,
  onWidthChange,
  onWake,
  onFreeze,
  onStop,
  onReset,
  onTakeover,
  onClose,
}: {
  sandbox: Sandbox;
  cursor: CursorVisual | null;
  busy: string | null;
  error: string | null;
  open: boolean;
  width: number;
  onWidthChange: (px: number, persist: boolean) => void;
  onWake: () => void;
  onFreeze: () => void;
  onStop: () => void;
  onReset: () => void;
  onTakeover: (active: boolean) => void;
  onClose: () => void;
}) {
  const [tab, setTab] = useState<"desktop" | "files">("desktop");
  const [confirmReset, setConfirmReset] = useState(false);
  const [expanded, setExpanded] = useState(false);
  const [copiedPath, setCopiedPath] = useState(false);
  const copyTimer = useRef<number | null>(null);
  const resume = resumeLabel(sandbox);
  const running = sandbox.state === "running";
  const label = stateLabel(sandbox.state);

  useEffect(() => {
    if (busy != null) setConfirmReset(false);
  }, [busy]);

  useEffect(() => {
    if (!open) setExpanded(false);
  }, [open]);

  useEffect(() => {
    if (!expanded) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      if (document.querySelector(".modal-back")) return;
      setExpanded(false);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [expanded]);

  useEffect(
    () => () => {
      if (copyTimer.current != null) window.clearTimeout(copyTimer.current);
    },
    [],
  );

  async function copyWorkspace() {
    const path = sandbox.workspace_dir || "/workspace";
    try {
      await navigator.clipboard.writeText(path);
      setCopiedPath(true);
      if (copyTimer.current != null) window.clearTimeout(copyTimer.current);
      copyTimer.current = window.setTimeout(() => setCopiedPath(false), 1400);
    } catch {
      setCopiedPath(false);
    }
  }

  function onResizePointerDown(event: ReactPointerEvent<HTMLDivElement>) {
    if (expanded || event.button !== 0) return;
    event.preventDefault();
    const handle = event.currentTarget;
    handle.setPointerCapture(event.pointerId);
    const startX = event.clientX;
    const startW = width;
    const prevCursor = document.body.style.cursor;
    const prevSelect = document.body.style.userSelect;
    document.body.style.cursor = "col-resize";
    document.body.style.userSelect = "none";
    const move = (e: PointerEvent) => {
      onWidthChange(startW + (startX - e.clientX), false);
    };
    const finish = (e: PointerEvent) => {
      handle.removeEventListener("pointermove", move);
      handle.removeEventListener("pointerup", finish);
      handle.removeEventListener("pointercancel", finish);
      document.body.style.cursor = prevCursor;
      document.body.style.userSelect = prevSelect;
      onWidthChange(startW + (startX - e.clientX), true);
    };
    handle.addEventListener("pointermove", move);
    handle.addEventListener("pointerup", finish);
    handle.addEventListener("pointercancel", finish);
  }

  const className = ["drawer", open ? "open" : "", expanded ? "expanded" : ""].filter(Boolean).join(" ");

  return (
    <aside className={className}>
      <div
        className="drawer-resizer"
        role="separator"
        aria-orientation="vertical"
        aria-label="调整宽度"
        aria-valuenow={Math.round(width)}
        onPointerDown={onResizePointerDown}
      />
      <header className="drawer-head">
        <div className="drawer-title">
          <div className="kicker">云电脑</div>
          <div className={`status-row state-${sandbox.state}`}>
            <span className="dot" />
            <strong>{label}</strong>
            {resume ? <em className="resume">{resume}</em> : null}
            <button
              type="button"
              className={copiedPath ? "copy-btn on" : "copy-btn"}
              aria-label={copiedPath ? "已复制" : "复制路径"}
              onClick={() => void copyWorkspace()}
            >
              {copiedPath ? <Check size={12} /> : <Copy size={12} />}
              {copiedPath ? "已复制" : "复制路径"}
            </button>
          </div>
        </div>
        <div className="drawer-iconbar">
          <button
            type="button"
            className="icon-btn"
            aria-label={expanded ? "退出全屏" : "展开云电脑"}
            aria-pressed={expanded}
            onClick={() => setExpanded((value) => !value)}
          >
            {expanded ? <Minimize2 size={16} /> : <Maximize2 size={16} />}
          </button>
          <button type="button" className="icon-btn" aria-label="关闭云电脑" onClick={onClose}>
            <X size={16} />
          </button>
        </div>
      </header>
      <div className="drawer-actions">
        <button type="button" className="btn" onClick={onWake} disabled={busy != null || running}>
          {busy === "wake" ? <Loader2 size={14} className="spin" /> : <Play size={14} />}
          唤醒
        </button>
        <button type="button" className="btn" onClick={onFreeze} disabled={busy != null || !running}>
          {busy === "freeze" ? <Loader2 size={14} className="spin" /> : <Pause size={14} />}
          冻结
        </button>
        <button type="button" className="btn" onClick={onStop} disabled={busy != null || sandbox.state === "stopped"}>
          {busy === "stop" ? <Loader2 size={14} className="spin" /> : <Square size={14} />}
          停止
        </button>
        <button
          type="button"
          className={["btn", confirmReset ? "danger armed" : "", busy === "reset" ? "resetting" : ""]
            .filter(Boolean)
            .join(" ")}
          title="重建容器镜像，保留 /workspace 与 /home/ubuntu"
          onClick={() => {
            if (!confirmReset) {
              setConfirmReset(true);
              return;
            }
            setConfirmReset(false);
            onReset();
          }}
          disabled={busy != null}
        >
          {busy === "reset" ? <Loader2 size={14} className="spin" /> : <RotateCcw size={14} />}
          {confirmReset ? "确认重置" : "重置"}
        </button>
        <button
          type="button"
          className={sandbox.takeover_active ? "btn primary span" : "btn span"}
          onClick={() => onTakeover(!sandbox.takeover_active)}
          disabled={busy != null || !running}
        >
          {busy === "takeover" ? <Loader2 size={14} className="spin" /> : <Hand size={14} />}
          {sandbox.takeover_active ? "交还给 AI" : "接管"}
        </button>
      </div>
      {error ? (
        <div className="alert slim drawer-error" role="alert">
          <AlertCircle size={15} />
          <span>{error}</span>
        </div>
      ) : null}
      {sandbox.last_error ? <p className="mini-error drawer-error">{sandbox.last_error}</p> : null}
      <div className="tabs drawer-tabs" role="tablist">
        <button
          type="button"
          role="tab"
          aria-selected={tab === "desktop"}
          className={tab === "desktop" ? "tab active" : "tab"}
          onClick={() => setTab("desktop")}
        >
          桌面 (VNC)
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={tab === "files"}
          className={tab === "files" ? "tab active" : "tab"}
          onClick={() => setTab("files")}
        >
          文件
        </button>
      </div>
      <div className="drawer-body">
        {tab === "desktop" ? (
          running ? (
            <VncView takeover={sandbox.takeover_active} cursor={cursor} />
          ) : (
            <div className="vnc-idle">
              <p>云电脑{label}。</p>
              <button type="button" className="btn primary" onClick={onWake} disabled={busy != null}>
                唤醒
              </button>
            </div>
          )
        ) : (
          <FileBrowser />
        )}
      </div>
    </aside>
  );
}
