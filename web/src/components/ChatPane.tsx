import { useEffect, useRef, useState } from "react";
import { Menu, PanelRight } from "lucide-react";
import type { Attachment, EngineProfile, Thread, ThreadItem } from "../api/types";
import { Composer } from "./Composer";
import { EngineBadge } from "./EngineBadge";
import { MessageList } from "./MessageList";

export function ChatPane({
  thread,
  items,
  profiles,
  running,
  loading,
  error,
  drawerOpen,
  onOpenNav,
  onToggleDrawer,
  onSend,
  onAbort,
  onProfile,
  onUpload,
  onCreate,
}: {
  thread: Thread | null;
  items: ThreadItem[];
  profiles: EngineProfile[];
  running: boolean;
  loading: boolean;
  error: string | null;
  drawerOpen: boolean;
  onOpenNav: () => void;
  onToggleDrawer: () => void;
  onSend: (message: string, attachments: Attachment[]) => Promise<void>;
  onAbort: () => Promise<void>;
  onProfile: (profileId: string) => Promise<void>;
  onUpload: (file: File) => Promise<Attachment>;
  onCreate: () => void;
}) {
  const [seed, setSeed] = useState<{ threadId: string; id: number; text: string } | null>(null);
  const seedSeq = useRef(0);

  useEffect(() => {
    setSeed(null);
  }, [thread?.id]);

  return (
    <section className="chat">
      <header className="chat-top">
        <button type="button" className="icon-btn nav-toggle" aria-label="打开对话列表" onClick={onOpenNav}>
          <Menu size={18} />
        </button>
        <div className="chat-title">
          <h1>{thread?.title || "Zeno"}</h1>
          {thread ? (
            <div className="chat-badges">
              <EngineBadge engine={thread.engine} />
              {thread.model_id ? <span className="model">{thread.model_id}</span> : null}
            </div>
          ) : null}
        </div>
        <button
          type="button"
          className={drawerOpen ? "btn ghost drawer-toggle on" : "btn ghost drawer-toggle"}
          onClick={onToggleDrawer}
          aria-pressed={drawerOpen}
        >
          <PanelRight size={16} />
          云电脑
        </button>
      </header>

      {thread ? (
        <>
          <MessageList
            items={items}
            loading={loading && items.length === 0}
            onQuickPrompt={(text) => {
              seedSeq.current += 1;
              setSeed({ threadId: thread.id, id: seedSeq.current, text });
            }}
          />
          <Composer
            thread={thread}
            profiles={profiles}
            running={running}
            error={error}
            seed={seed}
            onSend={onSend}
            onAbort={onAbort}
            onProfile={onProfile}
            onUpload={onUpload}
          />
        </>
      ) : (
        <div className="chat-empty">
          <h2>开始一段对话</h2>
          <p>每段对话保留各自的引擎、模型，以及旁边的云电脑。</p>
          <button type="button" className="btn primary" onClick={onCreate}>
            新对话
          </button>
        </div>
      )}
    </section>
  );
}
