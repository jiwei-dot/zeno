import { useCallback, useEffect, useRef, useState, type CSSProperties } from "react";
import { api, errorMessage } from "../api/client";
import { applyWsEvent, asSandbox, asThread, parseCursor, upsertThread, type CursorVisual } from "../api/stream";
import type { Attachment, EngineProfile, Sandbox, Thread, ThreadItem, User, WsEvent } from "../api/types";
import { useEventSocket } from "../hooks/useEventSocket";
import { AdminModal } from "./AdminModal";
import { ChatPane } from "./ChatPane";
import { CloudDrawer } from "./CloudDrawer";
import { Sidebar } from "./Sidebar";

const DRAWER_WIDTH_KEY = "zeno.drawerWidth";

function clampDrawerWidth(px: number, viewport: number): number {
  const max = Math.max(340, viewport * 0.72);
  if (!Number.isFinite(px)) return Math.min(max, 420);
  return Math.round(Math.min(max, Math.max(340, px)));
}

function loadDrawerWidth(): number {
  try {
    const raw = window.localStorage.getItem(DRAWER_WIDTH_KEY);
    if (raw == null || raw === "") return 420;
    const n = Number(raw);
    return Number.isFinite(n) ? n : 420;
  } catch {
    return 420;
  }
}

function storeDrawerWidth(px: number) {
  try {
    window.localStorage.setItem(DRAWER_WIDTH_KEY, String(Math.round(px)));
  } catch {
    /* private mode or quota */
  }
}

export function Workspace({ user, onLogout }: { user: User; onLogout: () => void }) {
  const [threads, setThreads] = useState<Thread[]>([]);
  const [profiles, setProfiles] = useState<EngineProfile[]>([]);
  const [sandbox, setSandbox] = useState<Sandbox | null>(null);
  const [activeId, setActiveId] = useState<string | null>(null);
  const [thread, setThread] = useState<Thread | null>(null);
  const [items, setItems] = useState<ThreadItem[]>([]);
  const [running, setRunning] = useState(false);
  const [drawerOpen, setDrawerOpen] = useState(true);
  const [navOpen, setNavOpen] = useState(false);
  const [adminOpen, setAdminOpen] = useState(false);
  const [cursor, setCursor] = useState<CursorVisual | null>(null);
  const [bootError, setBootError] = useState<string | null>(null);
  const [chatError, setChatError] = useState<string | null>(null);
  const [sandboxError, setSandboxError] = useState<string | null>(null);
  const [drawerPref, setDrawerPref] = useState(loadDrawerWidth);
  const [viewportW, setViewportW] = useState(() => window.innerWidth);
  const [ready, setReady] = useState(false);
  const [threadLoading, setThreadLoading] = useState(false);
  const [creating, setCreating] = useState(false);
  const [loggingOut, setLoggingOut] = useState(false);
  const [sandboxBusy, setSandboxBusy] = useState<string | null>(null);
  const [narrow, setNarrow] = useState(false);

  const activeRef = useRef<string | null>(null);
  const loadGen = useRef(0);
  const cursorSeq = useRef(0);
  activeRef.current = activeId;

  const reloadProfiles = useCallback(async () => {
    const res = await api.listProfiles();
    setProfiles(res.profiles ?? []);
  }, []);

  useEffect(() => {
    const onResize = () => setViewportW(window.innerWidth);
    window.addEventListener("resize", onResize);
    return () => window.removeEventListener("resize", onResize);
  }, []);

  const drawerWidth = clampDrawerWidth(drawerPref, viewportW);

  function changeDrawerWidth(px: number, persist: boolean) {
    const next = clampDrawerWidth(px, window.innerWidth);
    setDrawerPref(next);
    if (persist) storeDrawerWidth(next);
  }

  useEffect(() => {
    const mq = window.matchMedia("(max-width: 1080px)");
    const apply = () => {
      setNarrow(mq.matches);
      if (mq.matches) setDrawerOpen(false);
    };
    apply();
    mq.addEventListener("change", apply);
    return () => mq.removeEventListener("change", apply);
  }, []);

  useEffect(() => {
    let cancelled = false;
    Promise.all([api.listThreads(), api.listProfiles(), api.sandbox()])
      .then(([threadRes, profileRes, sandboxRes]) => {
        if (cancelled) return;
        const list = threadRes.threads ?? [];
        setThreads(list);
        setProfiles(profileRes.profiles ?? []);
        setSandbox(sandboxRes.sandbox);
        const first = list[0];
        if (first) void selectThread(first.id);
      })
      .catch((err: unknown) => {
        if (!cancelled) setBootError(errorMessage(err));
      })
      .finally(() => {
        if (!cancelled) setReady(true);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    document.title = thread ? `${thread.title} · Zeno` : "Zeno";
  }, [thread]);

  const onEvent = useCallback((ev: WsEvent) => {
    if (ev.type === "sandbox_state") {
      const next = asSandbox(ev.payload);
      if (next) setSandbox(next);
      return;
    }
    if (ev.type === "cursor_action") {
      cursorSeq.current += 1;
      const next = parseCursor(ev.payload, cursorSeq.current);
      if (next) setCursor(next);
      return;
    }
    if (ev.type === "thread_updated") {
      const next = asThread(ev.payload);
      if (!next) return;
      setThreads((prev) => upsertThread(prev, next));
      setThread((current) => (current && current.id === next.id ? { ...current, ...next } : current));
      return;
    }
    if (!ev.thread_id || ev.thread_id !== activeRef.current) return;
    if (ev.type === "turn_started") setRunning(true);
    if (ev.type === "turn_done") setRunning(false);
    setItems((prev) => applyWsEvent(prev, ev));
  }, []);

  useEventSocket(onEvent);

  async function selectThread(id: string) {
    const gen = ++loadGen.current;
    setActiveId(id);
    setChatError(null);
    setItems([]);
    setRunning(false);
    setThreadLoading(true);
    try {
      const res = await api.getThread(id);
      if (loadGen.current !== gen) return;
      setThread(res.thread);
      setItems(res.items);
      setRunning(res.running);
      setThreads((prev) => upsertThread(prev, res.thread));
    } catch (err) {
      if (loadGen.current !== gen) return;
      setChatError(errorMessage(err));
    } finally {
      if (loadGen.current === gen) setThreadLoading(false);
    }
  }

  async function createThread() {
    setCreating(true);
    setChatError(null);
    try {
      const preferred = profiles.find((profile) => profile.is_default) ?? profiles[0];
      const res = await api.createThread(preferred ? { profile_id: preferred.id } : {});
      setThreads((prev) => upsertThread(prev, res.thread));
      await selectThread(res.thread.id);
      if (narrow) setNavOpen(false);
    } catch (err) {
      setChatError(errorMessage(err));
    } finally {
      setCreating(false);
    }
  }

  async function renameThread(id: string, title: string) {
    const res = await api.updateThread(id, { title });
    setThreads((prev) => upsertThread(prev, res.thread));
    setThread((current) => (current && current.id === res.thread.id ? res.thread : current));
  }

  async function deleteThread(id: string) {
    await api.deleteThread(id);
    const remaining = threads.filter((item) => item.id !== id);
    setThreads(remaining);
    if (activeId === id) {
      setThread(null);
      setItems([]);
      setRunning(false);
      setActiveId(null);
      const next = remaining[0];
      if (next) await selectThread(next.id);
    }
  }

  async function changeProfile(profileId: string) {
    if (!thread) return;
    const profile = profiles.find((item) => item.id === profileId);
    const previous = thread;
    if (profile) {
      setThread({ ...thread, profile_id: profile.id, engine: profile.engine, model_id: profile.model_id });
    }
    try {
      const res = await api.updateThread(thread.id, { profile_id: profileId });
      setThread(res.thread);
      setThreads((prev) => upsertThread(prev, res.thread));
    } catch (err) {
      setThread(previous);
      setChatError(errorMessage(err));
    }
  }

  async function send(message: string, attachments: Attachment[]) {
    if (!thread) return;
    setChatError(null);
    try {
      const res = await api.startTurn(thread.id, {
        message,
        profile_id: thread.profile_id || undefined,
        attachments: attachments.length > 0 ? attachments : undefined,
      });
      if (activeRef.current !== thread.id) return;
      setItems((prev) => (prev.some((item) => item.id === res.user_item.id) ? prev : [...prev, res.user_item]));
      setRunning(true);
    } catch (err) {
      setChatError(errorMessage(err));
      throw err;
    }
  }

  async function abort() {
    if (!thread) return;
    setChatError(null);
    try {
      await api.abort(thread.id);
    } catch (err) {
      setChatError(errorMessage(err));
    }
  }

  async function upload(file: File) {
    if (!thread) throw new Error("请先打开一段对话再添加附件");
    const res = await api.upload(thread.id, file);
    return res.attachment;
  }

  async function runSandbox(kind: "wake" | "freeze" | "stop" | "reset" | "takeover", active?: boolean) {
    setSandboxBusy(kind);
    setSandboxError(null);
    try {
      const res =
        kind === "wake"
          ? await api.wake()
          : kind === "freeze"
            ? await api.freeze()
            : kind === "stop"
              ? await api.stop()
              : kind === "reset"
                ? await api.reset()
                : await api.takeover(active === true);
      setSandbox(res.sandbox);
      setSandboxError(null);
    } catch (err) {
      setSandboxError(errorMessage(err));
    } finally {
      setSandboxBusy(null);
    }
  }

  async function logout() {
    setLoggingOut(true);
    try {
      await api.logout();
    } catch {
      /* still leave the session locally */
    }
    onLogout();
  }

  if (!ready) {
    return (
      <div className="boot">
        <span>正在打开 Zeno…</span>
      </div>
    );
  }

  return (
    <div
      className={drawerOpen && sandbox ? "workspace with-drawer" : "workspace"}
      style={{ "--drawer": `${drawerWidth}px` } as CSSProperties}
    >
      <Sidebar
        user={user}
        threads={threads}
        activeId={activeId}
        sandbox={sandbox}
        creating={creating}
        open={!narrow || navOpen}
        onSelect={(id) => void selectThread(id)}
        onCreate={() => void createThread()}
        onRename={renameThread}
        onDelete={deleteThread}
        onAdmin={() => setAdminOpen(true)}
        onLogout={() => void logout()}
        onClose={() => setNavOpen(false)}
      />
      {narrow && (navOpen || drawerOpen) ? (
        <button
          type="button"
          className="scrim"
          aria-label="关闭面板"
          onClick={() => {
            setNavOpen(false);
            setDrawerOpen(false);
          }}
        />
      ) : null}
      <ChatPane
        thread={thread}
        items={items}
        profiles={profiles}
        running={running}
        loading={threadLoading}
        error={bootError || chatError}
        drawerOpen={drawerOpen}
        onOpenNav={() => setNavOpen(true)}
        onToggleDrawer={() => setDrawerOpen((open) => !open)}
        onSend={send}
        onAbort={abort}
        onProfile={changeProfile}
        onUpload={upload}
        onCreate={() => void createThread()}
      />
      {sandbox && drawerOpen ? (
        <CloudDrawer
          sandbox={sandbox}
          cursor={cursor}
          busy={sandboxBusy}
          error={sandboxError}
          open={drawerOpen}
          width={drawerWidth}
          onWidthChange={changeDrawerWidth}
          onWake={() => void runSandbox("wake")}
          onFreeze={() => void runSandbox("freeze")}
          onStop={() => void runSandbox("stop")}
          onReset={() => void runSandbox("reset")}
          onTakeover={(active) => void runSandbox("takeover", active)}
          onClose={() => setDrawerOpen(false)}
        />
      ) : null}
      {adminOpen ? (
        <AdminModal
          onClose={() => setAdminOpen(false)}
          onChanged={() => {
            void reloadProfiles();
          }}
        />
      ) : null}
      {loggingOut ? <div className="boot veil">正在退出…</div> : null}
    </div>
  );
}
