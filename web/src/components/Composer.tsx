import { useEffect, useRef, useState, type ClipboardEvent, type DragEvent, type FormEvent, type KeyboardEvent } from "react";
import { AlertCircle, Loader2, Paperclip, Send, Square, X } from "lucide-react";
import type { Attachment, EngineProfile, Thread } from "../api/types";
import { EngineBadge } from "./EngineBadge";

export function Composer({
  thread,
  profiles,
  running,
  error,
  seed,
  onSend,
  onAbort,
  onProfile,
  onUpload,
}: {
  thread: Thread;
  profiles: EngineProfile[];
  running: boolean;
  error: string | null;
  seed?: { threadId: string; id: number; text: string } | null;
  onSend: (message: string, attachments: Attachment[]) => Promise<void>;
  onAbort: () => Promise<void>;
  onProfile: (profileId: string) => Promise<void>;
  onUpload: (file: File) => Promise<Attachment>;
}) {
  const [text, setText] = useState("");
  const [pending, setPending] = useState<Attachment[]>([]);
  const [uploading, setUploading] = useState(false);
  const [savingProfile, setSavingProfile] = useState(false);
  const [localError, setLocalError] = useState<string | null>(null);
  const [dropping, setDropping] = useState(false);
  const fileRef = useRef<HTMLInputElement>(null);
  const boxRef = useRef<HTMLTextAreaElement>(null);
  const dragDepth = useRef(0);
  const inflight = useRef(0);
  const appliedSeed = useRef<number | null>(null);
  const pendingCaret = useRef(false);

  useEffect(() => {
    setText("");
    setPending([]);
    setLocalError(null);
    setDropping(false);
    dragDepth.current = 0;
    pendingCaret.current = false;
    if (boxRef.current) boxRef.current.style.height = "";
    boxRef.current?.focus();
  }, [thread.id]);

  useEffect(() => {
    if (!seed || seed.threadId !== thread.id) return;
    if (appliedSeed.current === seed.id) return;
    appliedSeed.current = seed.id;
    pendingCaret.current = true;
    setText(seed.text);
    boxRef.current?.focus();
  }, [seed, thread.id]);

  useEffect(() => {
    const el = boxRef.current;
    if (!el) return;
    grow(el);
    if (pendingCaret.current) {
      pendingCaret.current = false;
      const end = el.value.length;
      el.setSelectionRange(end, end);
    }
  }, [text]);

  function grow(el: HTMLTextAreaElement) {
    el.style.height = "0px";
    el.style.height = `${Math.min(180, el.scrollHeight)}px`;
  }

  async function submit(event?: FormEvent) {
    event?.preventDefault();
    if (running) return;
    const message = text.trim();
    if (!message && pending.length === 0) return;
    const attachments = pending;
    setText("");
    setPending([]);
    if (boxRef.current) {
      boxRef.current.style.height = "";
    }
    try {
      await onSend(message, attachments);
    } catch {
      setText(message);
      setPending(attachments);
    }
  }

  function onKeyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if (event.key === "Enter" && !event.shiftKey && !event.nativeEvent.isComposing) {
      event.preventDefault();
      if (!running) void submit();
    }
  }

  async function uploadFiles(files: Iterable<File>) {
    const list = [...files];
    if (list.length === 0) return;
    inflight.current += 1;
    setUploading(true);
    setLocalError(null);
    try {
      const next: Attachment[] = [];
      for (const file of list) {
        next.push(await onUpload(file));
      }
      setPending((prev) => [...prev, ...next]);
    } catch (err) {
      setLocalError(err instanceof Error ? err.message : "上传失败");
    } finally {
      inflight.current -= 1;
      if (inflight.current === 0) setUploading(false);
    }
  }

  function onPaste(event: ClipboardEvent<HTMLTextAreaElement>) {
    const items = event.clipboardData?.items;
    if (!items) return;
    const files: File[] = [];
    for (const item of Array.from(items)) {
      if (item.kind !== "file") continue;
      const file = item.getAsFile();
      if (!file) continue;
      const type = item.type || file.type;
      if (!type.startsWith("image/")) continue;
      files.push(file);
    }
    if (files.length === 0) return;
    event.preventDefault();
    void uploadFiles(files);
  }

  function hasFiles(event: DragEvent) {
    return Array.from(event.dataTransfer?.types ?? []).includes("Files");
  }

  function onDragEnter(event: DragEvent<HTMLFormElement>) {
    if (!hasFiles(event)) return;
    event.preventDefault();
    dragDepth.current += 1;
    setDropping(true);
  }

  function onDragOver(event: DragEvent<HTMLFormElement>) {
    if (!hasFiles(event)) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = "copy";
  }

  function onDragLeave(event: DragEvent<HTMLFormElement>) {
    if (!hasFiles(event)) return;
    dragDepth.current = Math.max(0, dragDepth.current - 1);
    if (dragDepth.current === 0) setDropping(false);
  }

  function onDrop(event: DragEvent<HTMLFormElement>) {
    event.preventDefault();
    dragDepth.current = 0;
    setDropping(false);
    const list = event.dataTransfer?.files;
    if (list && list.length > 0) void uploadFiles(list);
  }

  const shownError = localError || error;
  const canSend = text.trim().length > 0 || pending.length > 0;
  const known = profiles.some((profile) => profile.id === thread.profile_id);

  return (
    <form
      className={dropping ? "composer dropping" : "composer"}
      onSubmit={(event) => void submit(event)}
      onDragEnter={onDragEnter}
      onDragOver={onDragOver}
      onDragLeave={onDragLeave}
      onDrop={onDrop}
    >
      <div className="read-col">
      {shownError ? (
        <div className="alert slim" role="alert">
          <AlertCircle size={15} />
          <span>{shownError}</span>
        </div>
      ) : null}
      {pending.length > 0 ? (
        <div className="chips">
          {pending.map((file) => (
            <span key={file.id} className="chip">
              <Paperclip size={12} />
              <span>{file.name}</span>
              <button
                type="button"
                className="chip-x"
                aria-label={`移除 ${file.name}`}
                onClick={() => setPending((prev) => prev.filter((item) => item.id !== file.id))}
              >
                <X size={12} />
              </button>
            </span>
          ))}
        </div>
      ) : null}
      <div className="composer-bar">
        <label className="profile-pick">
          <span className="sr">引擎配置</span>
          <select
            value={thread.profile_id}
            disabled={savingProfile || profiles.length === 0}
            onChange={(event) => {
              const profileId = event.target.value;
              setSavingProfile(true);
              void onProfile(profileId).finally(() => setSavingProfile(false));
            }}
          >
            {!known && thread.profile_id ? (
              <option value={thread.profile_id}>
                {thread.engine} · {thread.model_id}
              </option>
            ) : null}
            {profiles.map((profile) => (
              <option key={profile.id} value={profile.id}>
                {profile.name} · {profile.model_id}
              </option>
            ))}
          </select>
          <EngineBadge engine={thread.engine} />
        </label>
        <button
          type="button"
          className="icon-btn"
          aria-label="添加附件"
          disabled={uploading}
          onClick={() => fileRef.current?.click()}
        >
          {uploading ? <Loader2 size={16} className="spin" /> : <Paperclip size={16} />}
        </button>
        <input
          ref={fileRef}
          type="file"
          hidden
          multiple
          onChange={(event) => {
            const list = event.target.files;
            if (list && list.length > 0) void uploadFiles(list);
            event.target.value = "";
          }}
        />
      </div>
      <div className="composer-row">
        <textarea
          ref={boxRef}
          value={text}
          rows={1}
          placeholder={profiles.length === 0 ? "没有可用的引擎配置" : "给 Zeno 发消息"}
          onChange={(event) => setText(event.target.value)}
          onKeyDown={onKeyDown}
          onPaste={onPaste}
        />
        {running ? (
          <button className="btn stop" type="button" onClick={() => void onAbort()} aria-label="停止">
            <Square size={14} />
            停止
          </button>
        ) : (
          <button className="btn primary" type="submit" disabled={!canSend || profiles.length === 0} aria-label="发送">
            <Send size={15} />
            发送
          </button>
        )}
      </div>
      <p className="hint">Enter 发送 · Shift+Enter 换行</p>
      </div>
    </form>
  );
}
