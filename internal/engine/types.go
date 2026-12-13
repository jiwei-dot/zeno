package engine

import (
	"context"

	"github.com/jiwei/agent-sandbox/internal/model"
)

type StreamEventKind string

const (
	EventPhase         StreamEventKind = "phase"
	EventThinkingDelta StreamEventKind = "thinking_delta"
	EventThinkingEnd   StreamEventKind = "thinking_end"
	EventTextDelta     StreamEventKind = "text_delta"
	EventTextEnd       StreamEventKind = "text_end"
	EventToolStart     StreamEventKind = "tool_start"
	EventToolEnd       StreamEventKind = "tool_end"
)

// StreamEvent represents an incremental output chunk emitted by an engine adapter.
type StreamEvent struct {
	Kind StreamEventKind
	Text string
	Step model.ToolStep
}

// TurnRequest holds all inputs an Adapter needs to execute one conversation turn.
// All engines share the exact same loopback proxy & MCP contract.
type TurnRequest struct {
	User             model.User
	Thread           model.Thread
	Profile          model.EngineProfile
	TurnID           string
	Prompt           string
	ProviderThreadID string
	ProxyURL         string
	MCPURL           string
	LeaseToken       string
	Emit             func(StreamEvent)
}

// TurnResult summarizes the final state returned by an Adapter after one turn.
type TurnResult struct {
	ProviderThreadID string
	Text             string
	Thinking         string
	Steps            []model.ToolStep
}

// Adapter drives one mature agent harness (Claude, Codex, or Antigravity).
type Adapter interface {
	Kind() model.EngineKind
	Available() bool
	RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error)
}

// Closer is optionally implemented by adapters that maintain warm background workers.
type Closer interface {
	Close()
}

const cloudComputerInstructions = `You are operating inside Zeno, a personal AI cloud computer platform.
IMPORTANT RULES:
1. You do NOT have access to the host server. All your actions MUST run against the user's cloud computer using exactly these 6 MCP tools: bash_exec, file_read, file_write, file_list, browser, desktop.
2. Prefer bash_exec and file_read, file_write, file_list whenever a task can be done via shell or files (coding, editing, scripts, SVG/image generation) instead of opening a GUI.
3. For web pages always prefer browser: open, then snapshot, then click, type, or press by ref. Call screenshot only when visual inspection is genuinely needed.
4. Use desktop only as a fallback for non-browser native apps or canvases.
5. The user's persistent workspace inside their cloud computer is /workspace. Any uploaded files are under /workspace/.zeno-uploads/.
6. Never attempt to access files outside the cloud computer MCP tools.`
