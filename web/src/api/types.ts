export interface User {
  id: string;
  email: string;
  username: string;
  role: "admin" | "user";
  created_at: string;
}

export type EngineKind = "claude" | "codex" | "antigravity" | "grok";

export interface EngineProfile {
  id: string;
  name: string;
  engine: EngineKind;
  auth_mode: "api_key" | "host_login";
  api_format?: "anthropic" | "openai";
  base_url?: string;
  api_key_set: boolean;
  model_id: string;
  enabled: boolean;
  is_default: boolean;
  sort_order: number;
  updated_at: string;
}

export interface ProfileWrite {
  name: string;
  engine: EngineKind;
  auth_mode: "api_key" | "host_login";
  api_format?: "anthropic" | "openai";
  base_url?: string;
  api_key?: string;
  keep_existing_key: boolean;
  model_id: string;
  enabled: boolean;
  is_default: boolean;
  sort_order: number;
}

export interface HostStatus {
  codex_available: boolean;
  antigravity_available: boolean;
  claude_image_available: boolean;
  grok_available: boolean;
}

export interface Sandbox {
  user_id: string;
  container_name: string;
  workspace_dir: string;
  state: "stopped" | "running" | "paused";
  last_resume_tier?: "hot" | "memory" | "disk" | "cold";
  last_resume_ms?: number;
  last_active_at: string;
  takeover_active: boolean;
  last_error?: string;
}

export interface Thread {
  id: string;
  user_id: string;
  title: string;
  profile_id: string;
  engine: EngineKind;
  model_id: string;
  created_at: string;
  updated_at: string;
}

export interface ToolStep {
  id: string;
  name: string;
  args?: unknown;
  output?: string;
  is_error?: boolean;
  done: boolean;
  started_at?: number;
  duration_ms?: number;
}

export interface TimelineBlock {
  kind: "thinking" | "tool" | "text" | "activity" | "step";
  text?: string;
  step_id?: string;
  message_id?: string;
  activity_type?: string;
  content?: Record<string, unknown>;
  step_name?: string;
  done?: boolean;
}

export interface Attachment {
  id: string;
  name: string;
  content_type: string;
  size: number;
  workspace_path: string;
}

export interface ThreadItem {
  id: string;
  thread_id: string;
  turn_id: string;
  role: "user" | "assistant";
  engine?: EngineKind;
  model_id?: string;
  text: string;
  thinking?: string;
  steps?: ToolStep[];
  timeline?: TimelineBlock[];
  phase?: string;
  attachments?: Attachment[];
  status: "running" | "completed" | "stopped" | "failed";
  error?: string;
  created_at: string;
  updated_at: string;
}

export interface WsEvent {
  type: string;
  user_id: string;
  thread_id?: string;
  turn_id?: string;
  timestamp: string;
  payload?: any;
}

export interface PublicConfig {
  public_url: string;
  email_verification: boolean;
  max_users: number;
}

export interface FileEntry {
  name: string;
  path: string;
  is_dir: boolean;
  size: number;
}

export interface FileContent {
  path: string;
  content: string;
  lines: number;
}

export function isEngine(value: string | undefined): value is EngineKind {
  return value === "claude" || value === "codex" || value === "antigravity" || value === "grok";
}
