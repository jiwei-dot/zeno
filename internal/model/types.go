package model

import "time"

// SandboxState represents the runtime state of a user's cloud computer container.
type SandboxState string

const (
	StateStopped SandboxState = "stopped"
	StateRunning SandboxState = "running"
	StatePaused  SandboxState = "paused" // cgroups freezer: RAM preserved for millisecond resume
)

// EngineKind identifies a supported mature coding/computer agent harness.
type EngineKind string

const (
	EngineClaude      EngineKind = "claude"
	EngineCodex       EngineKind = "codex"
	EngineAntigravity EngineKind = "antigravity"
	EngineGrok        EngineKind = "grok"
)

// AuthMode controls how an engine profile authenticates with its upstream provider.
type AuthMode string

const (
	AuthModeAPIKey    AuthMode = "api_key"
	AuthModeHostLogin AuthMode = "host_login"
)

// APIFormat defines the upstream HTTP wire format used in api_key proxy mode.
type APIFormat string

const (
	APIFormatAnthropic APIFormat = "anthropic"
	APIFormatOpenAI    APIFormat = "openai"
)

// User represents a registered platform account. Each user owns an isolated personal workspace.
type User struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Username  string    `json:"username"`
	Role      string    `json:"role"` // "admin" or "user"
	CreatedAt time.Time `json:"created_at"`
}

// IsAdmin reports whether the user holds administrator privileges.
func (u User) IsAdmin() bool {
	return u.Role == "admin"
}

// EngineProfile defines an admin-managed agent engine + model configuration.
type EngineProfile struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Engine    EngineKind `json:"engine"`
	AuthMode  AuthMode   `json:"auth_mode"`
	APIFormat APIFormat  `json:"api_format,omitempty"`
	BaseURL   string     `json:"base_url,omitempty"`
	APIKeySet bool       `json:"api_key_set"`
	ModelID   string     `json:"model_id"`
	Enabled   bool       `json:"enabled"`
	IsDefault bool       `json:"is_default"`
	SortOrder int        `json:"sort_order"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// Sandbox tracks a user's persistent cloud computer container.
type Sandbox struct {
	UserID         string       `json:"user_id"`
	ContainerName  string       `json:"container_name"`
	WorkspaceDir   string       `json:"workspace_dir"`
	State          SandboxState `json:"state"`
	AgentURL       string       `json:"-"`
	VNCPort        int          `json:"-"`
	LastResumeTier string       `json:"last_resume_tier,omitempty"` // hot, memory, cold
	LastResumeMs   int64        `json:"last_resume_ms,omitempty"`
	LastActiveAt   time.Time    `json:"last_active_at"`
	TakeoverActive bool         `json:"takeover_active"`
	LastError      string       `json:"last_error,omitempty"`
}

// Thread represents a multi-turn conversation owned by a single user.
type Thread struct {
	ID        string     `json:"id"`
	UserID    string     `json:"user_id"`
	Title     string     `json:"title"`
	ProfileID string     `json:"profile_id"`
	Engine    EngineKind `json:"engine"`
	ModelID   string     `json:"model_id"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// ToolStep records one tool invocation within an assistant turn.
type ToolStep struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Args       any    `json:"args,omitempty"`
	Output     string `json:"output,omitempty"`
	IsError    bool   `json:"is_error,omitempty"`
	Done       bool   `json:"done"`
	StartedAt  int64  `json:"started_at,omitempty"` // Unix milliseconds
	DurationMs int64  `json:"duration_ms,omitempty"`
}

// TimelineBlock is one chronological entry in an assistant turn:
// a thinking segment, a tool call, or a text segment.
type TimelineBlock struct {
	Kind   string `json:"kind"` // "thinking", "tool", "text"
	Text   string `json:"text,omitempty"`
	StepID string `json:"step_id,omitempty"`
}

// Attachment references a user-uploaded file stored under the user's sandbox workspace.
type Attachment struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContentType   string `json:"content_type"`
	Size          int64  `json:"size"`
	WorkspacePath string `json:"workspace_path"`
}

// ThreadItem stores one user or assistant message in a thread.
type ThreadItem struct {
	ID          string          `json:"id"`
	ThreadID    string          `json:"thread_id"`
	TurnID      string          `json:"turn_id"`
	Role        string          `json:"role"` // "user" or "assistant"
	Engine      EngineKind      `json:"engine,omitempty"`
	ModelID     string          `json:"model_id,omitempty"`
	Text        string          `json:"text"`
	Thinking    string          `json:"thinking,omitempty"`
	Steps       []ToolStep      `json:"steps,omitempty"`
	Timeline    []TimelineBlock `json:"timeline,omitempty"`
	Phase       string          `json:"phase,omitempty"` // starting, thinking, tool, responding
	Attachments []Attachment    `json:"attachments,omitempty"`
	Status      string          `json:"status"` // running, completed, stopped, failed
	Error       string          `json:"error,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// --- Guest-agent HTTP RPC types (shared with cmd/guest-agent) ---

type ExecRequest struct {
	Cmd        string `json:"cmd"`
	Workdir    string `json:"workdir,omitempty"`
	TimeoutSec int    `json:"timeout_sec,omitempty"`
}

type ExecResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
}

type FileReadRequest struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
}

type FileReadResult struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Lines   int    `json:"lines"`
}

type FileWriteRequest struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type FileEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size"`
}

type BrowserActionRequest struct {
	Action string `json:"action"` // open, snapshot, click, type, press, scroll, screenshot
	URL    string `json:"url,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Text   string `json:"text,omitempty"`
	Clear  bool   `json:"clear,omitempty"`
	Key    string `json:"key,omitempty"`
	DeltaX int    `json:"delta_x,omitempty"`
	DeltaY int    `json:"delta_y,omitempty"`
}

type BrowserActionResult struct {
	OK            bool   `json:"ok"`
	Message       string `json:"message,omitempty"`
	URL           string `json:"url,omitempty"`
	Title         string `json:"title,omitempty"`
	Snapshot      string `json:"snapshot,omitempty"`
	ScreenshotB64 string `json:"screenshot_b64,omitempty"` // populated only when action == "screenshot"
	CursorX       int    `json:"cursor_x,omitempty"`
	CursorY       int    `json:"cursor_y,omitempty"`
	TargetLabel   string `json:"target_label,omitempty"`
}

type DesktopActionRequest struct {
	Action string `json:"action"` // click, double_click, right_click, drag, type, key, scroll, screenshot
	X      int    `json:"x,omitempty"`
	Y      int    `json:"y,omitempty"`
	ToX    int    `json:"to_x,omitempty"`
	ToY    int    `json:"to_y,omitempty"`
	DeltaX int    `json:"delta_x,omitempty"`
	DeltaY int    `json:"delta_y,omitempty"`
	Text   string `json:"text,omitempty"`
	Key    string `json:"key,omitempty"`
}

type DesktopActionResult struct {
	OK            bool   `json:"ok"`
	Message       string `json:"message,omitempty"`
	ScreenshotB64 string `json:"screenshot_b64,omitempty"` // populated only when action == "screenshot"
	CursorX       int    `json:"cursor_x,omitempty"`
	CursorY       int    `json:"cursor_y,omitempty"`
}
