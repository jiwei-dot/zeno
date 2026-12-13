import { useEffect, useRef, useState } from "react";
import { AlertCircle, Check, Copy, Download, FileText, Folder, Loader2, RefreshCw } from "lucide-react";
import { api, errorMessage } from "../api/client";
import type { FileContent, FileEntry } from "../api/types";
import { formatBytes } from "../lib/format";

export function FileBrowser() {
  const [path, setPath] = useState("/workspace");
  const [reload, setReload] = useState(0);
  const [entries, setEntries] = useState<FileEntry[]>([]);
  const [preview, setPreview] = useState<FileContent | null>(null);
  const [loading, setLoading] = useState(false);
  const [reading, setReading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [copied, setCopied] = useState(false);
  const copyTimer = useRef<number | null>(null);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setError(null);
    api
      .files(path)
      .then((res) => {
        if (cancelled) return;
        const list = [...(res.entries ?? [])].sort((a, b) => {
          if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1;
          return a.name.localeCompare(b.name);
        });
        setEntries(list);
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          setEntries([]);
          setError(errorMessage(err));
        }
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [path, reload]);

  useEffect(
    () => () => {
      if (copyTimer.current != null) window.clearTimeout(copyTimer.current);
    },
    [],
  );

  async function copyPreview() {
    if (!preview || preview.content.includes("\u0000")) return;
    try {
      await navigator.clipboard.writeText(preview.content);
      setCopied(true);
      if (copyTimer.current != null) window.clearTimeout(copyTimer.current);
      copyTimer.current = window.setTimeout(() => setCopied(false), 1400);
    } catch {
      setCopied(false);
    }
  }

  async function openFile(entry: FileEntry) {
    setReading(true);
    setError(null);
    try {
      setCopied(false);
      setPreview(await api.file(entry.path));
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setReading(false);
    }
  }

  const crumbs = crumbsFor(path);

  return (
    <div className="files">
      <div className="crumbs">
        {crumbs.map((crumb, index) => (
          <span key={crumb.path}>
            {index > 0 ? <span className="sep">/</span> : null}
            <button type="button" onClick={() => setPath(crumb.path)}>
              {crumb.name}
            </button>
          </span>
        ))}
        <button
          type="button"
          className="icon-btn"
          aria-label="刷新目录"
          onClick={() => setReload((value) => value + 1)}
        >
          <RefreshCw size={14} />
        </button>
      </div>
      {error ? (
        <div className="alert slim" role="alert">
          <AlertCircle size={15} />
          <span>{error}</span>
        </div>
      ) : null}
      <div className="file-list">
        {loading ? (
          <p className="empty-note">
            <Loader2 size={14} className="spin" /> 正在列出文件…
          </p>
        ) : null}
        {!loading && entries.length === 0 && !error ? <p className="empty-note">空目录</p> : null}
        {entries.map((entry) => (
          <button
            key={entry.path}
            type="button"
            className={preview?.path === entry.path ? "file-row on" : "file-row"}
            onClick={() => {
              if (entry.is_dir) {
                setPreview(null);
                setPath(entry.path);
              } else {
                void openFile(entry);
              }
            }}
          >
            {entry.is_dir ? <Folder size={15} /> : <FileText size={15} />}
            <span>{entry.name}</span>
            {!entry.is_dir ? <em>{formatBytes(entry.size)}</em> : null}
          </button>
        ))}
      </div>
      {reading ? <p className="empty-note">正在读取文件…</p> : null}
      {preview ? (
        <div className="preview">
          <div className="preview-head">
            <div>
              <strong>{preview.path}</strong>
              <span>{preview.lines} 行</span>
            </div>
            <div className="preview-actions">
              {preview.content.includes("\u0000") ? null : (
                <button
                  type="button"
                  className={copied ? "copy-btn on" : "copy-btn"}
                  aria-label={copied ? "已复制" : "复制"}
                  onClick={() => void copyPreview()}
                >
                  {copied ? <Check size={12} /> : <Copy size={12} />}
                  {copied ? "已复制" : "复制"}
                </button>
              )}
              <a className="btn" href={`/api/sandbox/download?path=${encodeURIComponent(preview.path)}`}>
                <Download size={14} />
                下载
              </a>
            </div>
          </div>
          {preview.content.includes("\u0000") ? (
            <p className="empty-note">二进制文件，请下载后在本地打开。</p>
          ) : (
            <pre>{preview.content}</pre>
          )}
        </div>
      ) : null}
    </div>
  );
}

function crumbsFor(path: string): { name: string; path: string }[] {
  const parts = path.split("/").filter(Boolean);
  const out: { name: string; path: string }[] = [];
  let acc = "";
  for (const part of parts) {
    acc += `/${part}`;
    out.push({ name: part, path: acc });
  }
  return out.length > 0 ? out : [{ name: "workspace", path: "/workspace" }];
}
