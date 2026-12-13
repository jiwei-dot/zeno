import { useState } from "react";
import { Menu, PanelRight } from "lucide-react";
import type { Attachment, EngineProfile, Thread, ThreadItem } from "../api/types";
import { AgentThread } from "./AgentThread";
import { EngineBadge } from "./EngineBadge";

export function ChatPane({
  thread,
  items,
  profiles,
  running,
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
  const [savingProfile, setSavingProfile] = useState(false);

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
                  {profiles.map((profile) => (
                    <option key={profile.id} value={profile.id}>
                      {profile.name} · {profile.model_id}
                    </option>
                  ))}
                </select>
              </label>
              <EngineBadge engine={thread.engine} />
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
          {error ? <div className="banner">{error}</div> : null}
          <AgentThread
            items={items}
            running={running}
            onSend={onSend}
            onAbort={onAbort}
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
