package model

import "time"

// SandboxState represents the lifecycle state of a user's cloud computer.
type SandboxState string

const (
	StateStopped    SandboxState = "stopped"
	StateRunning    SandboxState = "running"
	StatePaused     SandboxState = "paused" // CPU frozen, RAM and process kept for millisecond resume
	StateSuspended  SandboxState = "suspended"
	StateWaking     SandboxState = "waking"
	StateSuspending SandboxState = "suspending"
)

// Sandbox tracks a single user's isolated VM, disk, slot assignment, and activity.
type Sandbox struct {
	UserID          string       `json:"user_id"`
	State           SandboxState `json:"state"`
	Slot            int          `json:"slot"` // -1 when not occupying an active slot
	PID             int          `json:"pid,omitempty"`
	AgentURL        string       `json:"agent_url,omitempty"`
	VNCPort         int          `json:"vnc_port,omitempty"`
	QMPSock         string       `json:"qmp_sock,omitempty"`
	DiskPath        string       `json:"disk_path"`
	SnapshotTag     string       `json:"snapshot_tag,omitempty"`
	LastActivityAt  time.Time    `json:"last_activity_at"`
	LastSnapshotAt  *time.Time   `json:"last_snapshot_at,omitempty"`
	ActiveExecCount int          `json:"active_exec_count"`
	WatchingCount   int          `json:"watching_count"`
	TakeoverActive  bool         `json:"takeover_active"`
	HasSnapshot     bool         `json:"has_snapshot"`
	LastError       string       `json:"last_error,omitempty"`
	LastResumeMs    int64        `json:"last_resume_ms,omitempty"`
	ResumeTier      string       `json:"resume_tier,omitempty"` // memory, disk, cold, hot
}

// Event is broadcast to connected web clients watching a sandbox or the cluster.
type Event struct {
	Timestamp time.Time `json:"timestamp"`
	UserID    string    `json:"user_id"`
	Type      string    `json:"type"` // state_change, tool_start, tool_output, tool_result, queue_wait, screenshot
	Tool      string    `json:"tool,omitempty"`
	Message   string    `json:"message"`
	Data      any       `json:"data,omitempty"`
}

// ClusterSnapshot summarizes slot occupancy and all known sandboxes.
type ClusterSnapshot struct {
	Driver     string     `json:"driver"`
	MaxSlots   int        `json:"max_slots"`
	UsedSlots  int        `json:"used_slots"`
	QueueDepth int        `json:"queue_depth"`
	Sandboxes  []*Sandbox `json:"sandboxes"`
}

// ExecRequest runs a shell command inside the guest sandbox.
type ExecRequest struct {
	Cmd        string `json:"cmd"`
	Workdir    string `json:"workdir,omitempty"`
	TimeoutSec int    `json:"timeout_sec,omitempty"`
}

// ExecResult holds command output from the guest agent.
type ExecResult struct {
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
}

// FileReadRequest reads a file or line slice from the guest sandbox.
type FileReadRequest struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
}

// FileReadResult returns file contents from the guest sandbox.
type FileReadResult struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Lines   int    `json:"lines"`
}

// FileWriteRequest writes content to a path inside the guest sandbox.
type FileWriteRequest struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// FileEntry describes a file or directory inside the guest workspace.
type FileEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size"`
}

// BrowserActionRequest drives Chromium or GUI input inside the guest.
type BrowserActionRequest struct {
	Action   string `json:"action"` // open, move, click, double_click, right_click, drag, scroll, type, key, screenshot
	URL      string `json:"url,omitempty"`
	X        int    `json:"x,omitempty"`
	Y        int    `json:"y,omitempty"`
	ToX      int    `json:"to_x,omitempty"`
	ToY      int    `json:"to_y,omitempty"`
	DeltaX   int    `json:"delta_x,omitempty"`
	DeltaY   int    `json:"delta_y,omitempty"`
	Text     string `json:"text,omitempty"`
	Key      string `json:"key,omitempty"`
	Selector string `json:"selector,omitempty"`
}

// BrowserActionResult returns action status and optional base64 PNG screenshot.
type BrowserActionResult struct {
	OK            bool   `json:"ok"`
	Message       string `json:"message,omitempty"`
	URL           string `json:"url,omitempty"`
	Title         string `json:"title,omitempty"`
	ScreenshotB64 string `json:"screenshot_b64,omitempty"`
}
