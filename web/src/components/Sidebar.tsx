import { useEffect, useRef, useState } from "react";
import { Loader2, LogOut, Pencil, Plus, Settings, Trash2 } from "lucide-react";
import type { Sandbox, Thread, User } from "../api/types";
import { resumeLabel, stateLabel } from "../lib/format";
import { EngineBadge } from "./EngineBadge";
import { Mark } from "./AuthScreen";

export function Sidebar({
  user,
  threads,
  activeId,
  sandbox,
  creating,
  open,
  onSelect,
  onCreate,
  onRename,
  onDelete,
  onAdmin,
  onLogout,
  onClose,
}: {
  user: User;
  threads: Thread[];
  activeId: string | null;
  sandbox: Sandbox | null;
  creating: boolean;
  open: boolean;
  onSelect: (id: string) => void;
  onCreate: () => void;
  onRename: (id: string, title: string) => Promise<void>;
  onDelete: (id: string) => Promise<void>;
  onAdmin: () => void;
  onLogout: () => void;
  onClose: () => void;
}) {
  return (
    <aside className={open ? "sidebar open" : "sidebar"}>
      <header className="brand">
        <Mark />
        <div>
          <strong>Zeno</strong>
          <span>云电脑</span>
        </div>
      </header>

      <button className="btn primary wide" type="button" onClick={onCreate} disabled={creating}>
        {creating ? <Loader2 size={16} className="spin" /> : <Plus size={16} />}
        新对话
      </button>

      <div className="thread-scroll">
        {threads.length === 0 ? <p className="empty-note">还没有对话</p> : null}
        {threads.map((thread) => (
          <ThreadRow
            key={thread.id}
            thread={thread}
            active={thread.id === activeId}
            onSelect={() => {
              onSelect(thread.id);
              onClose();
            }}
            onRename={onRename}
            onDelete={onDelete}
          />
        ))}
      </div>

      <footer className="rail-foot">
        <SandboxCard sandbox={sandbox} />
        {user.role === "admin" ? (
          <button className="btn ghost wide" type="button" onClick={onAdmin}>
            <Settings size={15} />
            管理设置
          </button>
        ) : null}
        <button className="btn ghost wide" type="button" onClick={onLogout}>
          <LogOut size={15} />
          退出登录
        </button>
        <div className="who" title={user.email}>
          <span>{user.username}</span>
          <em>{user.role === "admin" ? "管理员" : "用户"}</em>
        </div>
      </footer>
    </aside>
  );
}

function ThreadRow({
  thread,
  active,
  onSelect,
  onRename,
  onDelete,
}: {
  thread: Thread;
  active: boolean;
  onSelect: () => void;
  onRename: (id: string, title: string) => Promise<void>;
  onDelete: (id: string) => Promise<void>;
}) {
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(thread.title);
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [rowError, setRowError] = useState<string | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (!editing) setDraft(thread.title);
  }, [editing, thread.title]);

  useEffect(() => {
    if (editing) inputRef.current?.focus();
  }, [editing]);

  async function commit() {
    const title = draft.trim();
    if (!title || title === thread.title) {
      setDraft(thread.title);
      setEditing(false);
      return;
    }
    setBusy(true);
    setRowError(null);
    try {
      await onRename(thread.id, title);
      setEditing(false);
    } catch (err) {
      setRowError(err instanceof Error && err.message ? err.message : "重命名失败");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className={active ? "thread active" : "thread"}>
      {editing ? (
        <input
          ref={inputRef}
          className="rename"
          value={draft}
          disabled={busy}
          aria-label="对话标题"
          onChange={(event) => setDraft(event.target.value)}
          onBlur={() => void commit()}
          onKeyDown={(event) => {
            if (event.key === "Enter") {
              event.preventDefault();
              void commit();
            } else if (event.key === "Escape") {
              setDraft(thread.title);
              setEditing(false);
            }
          }}
        />
      ) : (
        <button type="button" className="thread-main" onClick={onSelect}>
          <span className="thread-title">{thread.title || "未命名"}</span>
          <EngineBadge engine={thread.engine} />
        </button>
      )}
      {confirming ? (
        <div className="thread-actions">
          <button
            type="button"
            className="mini danger"
            disabled={busy}
            onClick={() => {
              setBusy(true);
              setRowError(null);
              void onDelete(thread.id)
                .catch((err: unknown) => {
                  setRowError(err instanceof Error && err.message ? err.message : "删除失败");
                  setConfirming(false);
                })
                .finally(() => setBusy(false));
            }}
          >
            删除
          </button>
          <button type="button" className="mini" onClick={() => setConfirming(false)}>
            取消
          </button>
        </div>
      ) : (
        <div className="thread-actions">
          <button
            type="button"
            className="icon-btn"
            aria-label={`重命名 ${thread.title}`}
            onClick={() => {
              setConfirming(false);
              setEditing(true);
            }}
          >
            <Pencil size={13} />
          </button>
          <button
            type="button"
            className="icon-btn"
            aria-label={`删除 ${thread.title}`}
            onClick={() => setConfirming(true)}
          >
            <Trash2 size={13} />
          </button>
        </div>
      )}
      {rowError ? <p className="mini-error thread-error">{rowError}</p> : null}
    </div>
  );
}

function SandboxCard({ sandbox }: { sandbox: Sandbox | null }) {
  const state = sandbox?.state ?? "stopped";
  const resume = sandbox ? resumeLabel(sandbox) : "";
  return (
    <div className={`status-card state-${state}`}>
      <div className="kicker">云电脑</div>
      <div className="status-row">
        <span className="dot" />
        <strong>{stateLabel(state)}</strong>
      </div>
      {resume ? <div className="resume">{resume}</div> : null}
      {sandbox?.takeover_active ? <div className="resume">接管中</div> : null}
      {sandbox?.last_error ? <div className="mini-error">{sandbox.last_error}</div> : null}
    </div>
  );
}
