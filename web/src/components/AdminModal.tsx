import { useEffect, useState } from "react";
import { AlertCircle, Loader2, Plus, Trash2, X } from "lucide-react";
import { api, errorMessage } from "../api/client";
import type { EngineKind, EngineProfile, HostStatus, ProfileWrite } from "../api/types";
import { EngineBadge } from "./EngineBadge";

interface Draft {
  id: string;
  name: string;
  engine: EngineKind;
  auth_mode: "api_key" | "host_login";
  api_format: "" | "anthropic" | "openai";
  base_url: string;
  api_key: string;
  model_id: string;
  enabled: boolean;
  is_default: boolean;
  sort_order: number;
  isNew: boolean;
  api_key_set: boolean;
}

export function AdminModal({
  onClose,
  onChanged,
}: {
  onClose: () => void;
  onChanged: () => void;
}) {
  const [profiles, setProfiles] = useState<EngineProfile[]>([]);
  const [host, setHost] = useState<HostStatus | null>(null);
  const [draft, setDraft] = useState<Draft | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);

  async function load() {
    setLoading(true);
    setError(null);
    try {
      const res = await api.adminProfiles();
      setProfiles(res.profiles ?? []);
      setHost(res.host_status);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    void load();
  }, []);

  useEffect(() => {
    function onKey(event: KeyboardEvent) {
      if (event.key === "Escape") onClose();
    }
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);

  function edit(profile: EngineProfile) {
    setConfirmDelete(false);
    setError(null);
    setDraft({
      id: profile.id,
      name: profile.name,
      engine: profile.engine,
      auth_mode: profile.auth_mode,
      api_format: profile.api_format ?? "",
      base_url: profile.base_url ?? "",
      api_key: "",
      model_id: profile.model_id,
      enabled: profile.enabled,
      is_default: profile.is_default,
      sort_order: profile.sort_order,
      isNew: false,
      api_key_set: profile.api_key_set,
    });
  }

  function create() {
    setConfirmDelete(false);
    setError(null);
    setDraft({
      id: `profile-${crypto.randomUUID().slice(0, 8)}`,
      name: "",
      engine: "claude",
      auth_mode: "api_key",
      api_format: "anthropic",
      base_url: "",
      api_key: "",
      model_id: "",
      enabled: true,
      is_default: profiles.length === 0,
      sort_order: profiles.length,
      isNew: true,
      api_key_set: false,
    });
  }

  async function save() {
    if (!draft) return;
    if (!draft.model_id.trim()) {
      setError("请填写 Model ID");
      return;
    }
    const id = draft.id.trim();
    if (!id) {
      setError("请填写配置 ID");
      return;
    }
    const body: ProfileWrite = {
      name: draft.name.trim() || id,
      engine: draft.engine,
      auth_mode: draft.auth_mode,
      api_format: draft.api_format || undefined,
      base_url: draft.base_url.trim() || undefined,
      api_key: draft.api_key,
      keep_existing_key: draft.api_key.trim() === "",
      model_id: draft.model_id.trim(),
      enabled: draft.enabled,
      is_default: draft.is_default,
      sort_order: Number.isFinite(draft.sort_order) ? draft.sort_order : 0,
    };
    setSaving(true);
    setError(null);
    try {
      const res = await api.saveProfile(id, body);
      await load();
      edit(res.profile);
      onChanged();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setSaving(false);
    }
  }

  async function remove() {
    if (!draft || draft.isNew) return;
    setSaving(true);
    setError(null);
    try {
      await api.deleteProfile(draft.id);
      setDraft(null);
      setConfirmDelete(false);
      await load();
      onChanged();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="modal-back" onMouseDown={onClose}>
      <div
        className="modal"
        role="dialog"
        aria-modal="true"
        aria-labelledby="admin-title"
        onMouseDown={(event) => event.stopPropagation()}
      >
        <header className="modal-head">
          <div>
            <div className="kicker">管理</div>
            <h2 id="admin-title">引擎配置</h2>
          </div>
          <button type="button" className="icon-btn" aria-label="关闭设置" onClick={onClose}>
            <X size={16} />
          </button>
        </header>

        {host ? (
          <div className="host-row">
            <HostDot label="Codex" ok={host.codex_available} />
            <HostDot label="Antigravity" ok={host.antigravity_available} />
            <HostDot label="Claude" ok={host.claude_image_available} />
            <HostDot label="Grok" ok={host.grok_available} />
          </div>
        ) : null}

        {error ? (
          <div className="alert" role="alert">
            <AlertCircle size={16} />
            <span>{error}</span>
          </div>
        ) : null}

        <div className="admin-grid">
          <div className="profile-list">
            <button type="button" className="btn wide" onClick={create}>
              <Plus size={15} />
              新建配置
            </button>
            {loading ? <p className="empty-note">正在加载配置…</p> : null}
            {profiles.map((profile) => (
              <button
                key={profile.id}
                type="button"
                className={draft?.id === profile.id ? "profile-row on" : "profile-row"}
                onClick={() => edit(profile)}
              >
                <span className="thread-title">{profile.name}</span>
                <span className="profile-meta">
                  <EngineBadge engine={profile.engine} />
                  <em>{profile.model_id}</em>
                </span>
                <span className="profile-flags">
                  {profile.enabled ? "已启用" : "已停用"}
                  {profile.is_default ? " · 默认" : ""}
                  {profile.auth_mode === "api_key" ? (profile.api_key_set ? " · 已设 API Key" : " · 未设 API Key") : " · 主机登录"}
                </span>
              </button>
            ))}
          </div>

          {draft ? (
            <form
              className="stack profile-form"
              onSubmit={(event) => {
                event.preventDefault();
                void save();
              }}
            >
              <label className="field">
                <span>ID</span>
                <input
                  value={draft.id}
                  disabled={!draft.isNew}
                  onChange={(event) => setDraft({ ...draft, id: event.target.value })}
                />
              </label>
              <label className="field">
                <span>名称</span>
                <input value={draft.name} onChange={(event) => setDraft({ ...draft, name: event.target.value })} />
              </label>
              <div className="split">
                <label className="field">
                  <span>引擎</span>
                  <select
                    value={draft.engine}
                    onChange={(event) => setDraft({ ...draft, engine: event.target.value as EngineKind })}
                  >
                    <option value="claude">Claude</option>
                    <option value="codex">Codex</option>
                    <option value="antigravity">Antigravity</option>
                    <option value="grok">Grok</option>
                  </select>
                </label>
                <label className="field">
                  <span>认证方式</span>
                  <select
                    value={draft.auth_mode}
                    onChange={(event) =>
                      setDraft({ ...draft, auth_mode: event.target.value as Draft["auth_mode"] })
                    }
                  >
                    <option value="api_key">API Key</option>
                    <option value="host_login">主机登录</option>
                  </select>
                </label>
              </div>
              <div className="split">
                <label className="field">
                  <span>API 格式</span>
                  <select
                    value={draft.api_format}
                    onChange={(event) =>
                      setDraft({ ...draft, api_format: event.target.value as Draft["api_format"] })
                    }
                  >
                    <option value="">默认</option>
                    <option value="anthropic">anthropic</option>
                    <option value="openai">openai</option>
                  </select>
                </label>
                <label className="field">
                  <span>排序</span>
                  <input
                    type="number"
                    value={draft.sort_order}
                    onChange={(event) => setDraft({ ...draft, sort_order: Number(event.target.value) })}
                  />
                </label>
              </div>
              <label className="field">
                <span>Base URL</span>
                <input
                  value={draft.base_url}
                  placeholder="https://api.example.com"
                  onChange={(event) => setDraft({ ...draft, base_url: event.target.value })}
                />
              </label>
              <label className="field">
                <span>Model ID</span>
                <input
                  value={draft.model_id}
                  required
                  onChange={(event) => setDraft({ ...draft, model_id: event.target.value })}
                />
              </label>
              <label className="field">
                <span>API Key{draft.api_key_set ? "（留空则保留已保存的 Key）" : ""}</span>
                <input
                  type="password"
                  autoComplete="off"
                  value={draft.api_key}
                  placeholder={draft.api_key_set ? "留空则保留" : "可选"}
                  onChange={(event) => setDraft({ ...draft, api_key: event.target.value })}
                />
              </label>
              <label className="check">
                <input
                  type="checkbox"
                  checked={draft.enabled}
                  onChange={(event) => setDraft({ ...draft, enabled: event.target.checked })}
                />
                启用
              </label>
              <label className="check">
                <input
                  type="checkbox"
                  checked={draft.is_default}
                  onChange={(event) => setDraft({ ...draft, is_default: event.target.checked })}
                />
                默认配置
              </label>
              <div className="form-actions">
                <button className="btn primary" type="submit" disabled={saving}>
                  {saving ? <Loader2 size={15} className="spin" /> : null}
                  保存配置
                </button>
                {!draft.isNew && !confirmDelete ? (
                  <button className="btn danger" type="button" onClick={() => setConfirmDelete(true)}>
                    <Trash2 size={14} />
                    删除
                  </button>
                ) : null}
                {confirmDelete ? (
                  <button className="btn danger" type="button" disabled={saving} onClick={() => void remove()}>
                    确认删除
                  </button>
                ) : null}
              </div>
            </form>
          ) : (
            <p className="empty-note form-placeholder">选择一个配置，或新建一个。</p>
          )}
        </div>
      </div>
    </div>
  );
}

function HostDot({ label, ok }: { label: string; ok: boolean }) {
  return (
    <span className={ok ? "host-dot ok" : "host-dot"}>
      <i />
      {label}
      <em>{ok ? "可用" : "不可用"}</em>
    </span>
  );
}
