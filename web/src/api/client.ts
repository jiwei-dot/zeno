import { normalizeItem } from "./stream";
import type {
  Attachment,
  EngineProfile,
  FileContent,
  FileEntry,
  HostStatus,
  ProfileWrite,
  PublicConfig,
  Sandbox,
  Thread,
  ThreadItem,
  User,
} from "./types";

export class ApiError extends Error {
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
  }
}

export function errorMessage(err: unknown): string {
  if (err instanceof ApiError) return err.message;
  if (err instanceof Error && err.message) return err.message;
  return "Something went wrong";
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body != null && !(init.body instanceof FormData) && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  let res: Response;
  try {
    res = await fetch(path, { ...init, headers, credentials: "include" });
  } catch {
    throw new ApiError(0, "Cannot reach the server");
  }
  const text = await res.text();
  let data: unknown = null;
  if (text) {
    try {
      data = JSON.parse(text) as unknown;
    } catch {
      data = null;
    }
  }
  if (!res.ok) {
    let message = res.statusText || "Request failed";
    if (isRecord(data) && typeof data.error === "string" && data.error) {
      message = data.error;
    } else if (text && data == null) {
      message = text;
    }
    throw new ApiError(res.status, message);
  }
  return data as T;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === "object" && !Array.isArray(value);
}

export const api = {
  publicConfig: () => request<PublicConfig>("/api/public"),

  me: () => request<{ user: User | null }>("/api/auth/me"),

  sendCode: (email: string) =>
    request<{ ok: boolean }>("/api/auth/send-code", {
      method: "POST",
      body: JSON.stringify({ email }),
    }),

  register: (body: { email: string; username: string; password: string; code?: string }) =>
    request<{ user: User }>("/api/auth/register", {
      method: "POST",
      body: JSON.stringify(body),
    }),

  login: (identifier: string, password: string) =>
    request<{ user: User }>("/api/auth/login", {
      method: "POST",
      body: JSON.stringify({ identifier, password }),
    }),

  logout: () => request<{ ok: boolean }>("/api/auth/logout", { method: "POST" }),

  listProfiles: () => request<{ profiles: EngineProfile[] }>("/api/profiles"),

  adminProfiles: () =>
    request<{ profiles: EngineProfile[]; host_status: HostStatus }>("/api/admin/profiles"),

  saveProfile: (id: string, body: ProfileWrite) =>
    request<{ profile: EngineProfile }>(`/api/admin/profiles/${encodeURIComponent(id)}`, {
      method: "PUT",
      body: JSON.stringify(body),
    }),

  deleteProfile: (id: string) =>
    request<{ ok: boolean }>(`/api/admin/profiles/${encodeURIComponent(id)}`, { method: "DELETE" }),

  sandbox: () => request<{ sandbox: Sandbox }>("/api/sandbox"),

  wake: () => request<{ sandbox: Sandbox }>("/api/sandbox/wake", { method: "POST" }),

  freeze: () => request<{ sandbox: Sandbox }>("/api/sandbox/freeze", { method: "POST" }),

  stop: () => request<{ sandbox: Sandbox }>("/api/sandbox/stop", { method: "POST" }),

  reset: () => request<{ sandbox: Sandbox }>("/api/sandbox/reset", { method: "POST" }),

  takeover: (active: boolean) =>
    request<{ sandbox: Sandbox }>("/api/sandbox/takeover", {
      method: "POST",
      body: JSON.stringify({ active }),
    }),

  files: (path: string) =>
    request<{ entries: FileEntry[] }>(`/api/sandbox/files?path=${encodeURIComponent(path)}`),

  file: (path: string) =>
    request<FileContent>(`/api/sandbox/file?path=${encodeURIComponent(path)}`),

  listThreads: () => request<{ threads: Thread[] }>("/api/threads"),

  createThread: (body: { title?: string; profile_id?: string }) =>
    request<{ thread: Thread }>("/api/threads", {
      method: "POST",
      body: JSON.stringify(body),
    }),

  getThread: async (id: string) => {
    const res = await request<{ thread: Thread; items: ThreadItem[] | null; running: boolean }>(
      `/api/threads/${encodeURIComponent(id)}`,
    );
    return {
      thread: res.thread,
      items: (res.items ?? []).map(normalizeItem),
      running: res.running,
    };
  },

  updateThread: (id: string, body: { title?: string; profile_id?: string }) =>
    request<{ thread: Thread }>(`/api/threads/${encodeURIComponent(id)}`, {
      method: "PATCH",
      body: JSON.stringify(body),
    }),

  deleteThread: (id: string) =>
    request<{ ok: boolean }>(`/api/threads/${encodeURIComponent(id)}`, { method: "DELETE" }),

  upload: (id: string, file: File) => {
    const body = new FormData();
    body.append("file", file);
    return request<{ attachment: Attachment }>(`/api/threads/${encodeURIComponent(id)}/attachments`, {
      method: "POST",
      body,
    });
  },

  startTurn: async (
    id: string,
    body: { message: string; profile_id?: string; attachments?: Attachment[] },
  ) => {
    const res = await request<{ turn_id: string; user_item: ThreadItem }>(
      `/api/threads/${encodeURIComponent(id)}/turns`,
      { method: "POST", body: JSON.stringify(body) },
    );
    return { turn_id: res.turn_id, user_item: normalizeItem(res.user_item) };
  },

  abort: (id: string) =>
    request<{ ok: boolean }>(`/api/threads/${encodeURIComponent(id)}/abort`, { method: "POST" }),
};
