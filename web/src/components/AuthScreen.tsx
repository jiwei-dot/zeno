import { useState, type FormEvent } from "react";
import { AlertCircle, Loader2 } from "lucide-react";
import { api, errorMessage } from "../api/client";
import type { PublicConfig, User } from "../api/types";

export function AuthScreen({
  config,
  onAuthed,
}: {
  config: PublicConfig | null;
  onAuthed: (user: User) => void;
}) {
  const [tab, setTab] = useState<"login" | "register">("login");
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [sending, setSending] = useState(false);

  const verify = config?.email_verification === true;

  async function onLogin(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    setBusy(true);
    setError(null);
    try {
      const res = await api.login(String(form.get("identifier") ?? ""), String(form.get("password") ?? ""));
      onAuthed(res.user);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  async function onRegister(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    setBusy(true);
    setError(null);
    try {
      const res = await api.register({
        email: String(form.get("email") ?? ""),
        username: String(form.get("username") ?? ""),
        password: String(form.get("password") ?? ""),
        code: verify ? String(form.get("code") ?? "") : undefined,
      });
      onAuthed(res.user);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  async function sendCode(form: HTMLFormElement) {
    const email = String(new FormData(form).get("email") ?? "").trim();
    if (!email) {
      setError("请先填写邮箱再获取验证码");
      return;
    }
    setSending(true);
    setError(null);
    setNotice(null);
    try {
      await api.sendCode(email);
      setNotice("验证码已发送");
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setSending(false);
    }
  }

  return (
    <div className="auth-screen">
      <section className="auth-hero">
        <div className="brand-lockup">
          <Mark size={36} />
          <span>Zeno</span>
        </div>
        <h1>始终属于你的云电脑</h1>
        <p className="lede">
          毫秒级内存冻结与唤醒，长闲置自动释放内存并保留整盘状态；随时在多引擎 AI 之间切换，看着光标操作，需要时一键接管。
        </p>
        <ul className="hero-points">
          <li>独立持久化工作区（/workspace 与系统盘持久保留）</li>
          <li>内存毫秒恢复 · 磁盘无损唤醒</li>
          <li>Codex / Antigravity / Claude / Grok 统一多引擎</li>
          <li>实时观看 AI 操作光标，随时一键接管桌面</li>
        </ul>
      </section>

      <section className="auth-panel">
        <div className="auth-card">
          <div className="tabs" role="tablist">
            <button
              type="button"
              role="tab"
              aria-selected={tab === "login"}
              className={tab === "login" ? "tab active" : "tab"}
              onClick={() => {
                setTab("login");
                setError(null);
                setNotice(null);
              }}
            >
              登录
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={tab === "register"}
              className={tab === "register" ? "tab active" : "tab"}
              onClick={() => {
                setTab("register");
                setError(null);
                setNotice(null);
              }}
            >
              注册
            </button>
          </div>

          {error ? (
            <div className="alert" role="alert">
              <AlertCircle size={16} />
              <span>{error}</span>
            </div>
          ) : null}
          {notice ? <div className="notice">{notice}</div> : null}

          {tab === "login" ? (
            <form className="stack" onSubmit={onLogin}>
              <label className="field">
                <span>邮箱或用户名</span>
                <input name="identifier" autoComplete="username" required autoFocus />
              </label>
              <label className="field">
                <span>密码</span>
                <input name="password" type="password" autoComplete="current-password" required />
              </label>
              <button className="btn primary wide" type="submit" disabled={busy}>
                {busy ? <Loader2 size={16} className="spin" /> : null}
                登录
              </button>
            </form>
          ) : (
            <form className="stack" onSubmit={onRegister}>
              <label className="field">
                <span>邮箱</span>
                <div className="field-row">
                  <input name="email" type="email" autoComplete="email" required />
                  {verify ? (
                    <button
                      className="btn"
                      type="button"
                      disabled={sending}
                      onClick={(event) => {
                        const form = event.currentTarget.form;
                        if (form) void sendCode(form);
                      }}
                    >
                      {sending ? <Loader2 size={14} className="spin" /> : null}
                      发送验证码
                    </button>
                  ) : null}
                </div>
              </label>
              {verify ? (
                <label className="field">
                  <span>验证码</span>
                  <input name="code" inputMode="numeric" autoComplete="one-time-code" maxLength={8} required />
                </label>
              ) : null}
              <label className="field">
                <span>用户名</span>
                <input name="username" autoComplete="username" required pattern="[A-Za-z][A-Za-z0-9_-]{1,23}" />
                <small>2–24 个字符，以字母开头，可含字母、数字、_ 或 -。</small>
              </label>
              <label className="field">
                <span>密码</span>
                <input name="password" type="password" autoComplete="new-password" required minLength={6} />
              </label>
              <button className="btn primary wide" type="submit" disabled={busy}>
                {busy ? <Loader2 size={16} className="spin" /> : null}
                创建账号
              </button>
            </form>
          )}
        </div>
      </section>
    </div>
  );
}

export function Mark({ size = 22 }: { size?: number }) {
  return (
    <svg className="mark" width={size} height={size} viewBox="0 0 32 32" aria-hidden="true">
      <rect width="32" height="32" rx="8" fill="#e4c07a" />
      <path d="M8 10h16L14 22H8" fill="none" stroke="#241b0c" strokeWidth="2.4" strokeLinejoin="round" />
    </svg>
  );
}
