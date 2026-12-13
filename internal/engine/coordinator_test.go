package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/agui"
	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/lease"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/store"
)

type fakeAdapter struct {
	kind  model.EngineKind
	mu    sync.Mutex
	calls []TurnRequest
}

func (f *fakeAdapter) Kind() model.EngineKind { return f.kind }
func (f *fakeAdapter) Available() bool        { return true }
func (f *fakeAdapter) RunTurn(_ context.Context, req TurnRequest) (TurnResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	f.mu.Unlock()
	if req.Emit != nil {
		req.Emit(StreamEvent{Kind: EventTextDelta, Text: "reply from " + string(f.kind)})
	}
	return TurnResult{
		ProviderThreadID: string(f.kind) + "-thread-1",
		Text:             "reply from " + string(f.kind),
	}, nil
}

func TestCoordinatorMultiTurnAndCrossEngineHandoff(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "zeno.db"), filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u := model.User{ID: "u1", Email: "alice@example.com", Username: "alice", Role: "admin", CreatedAt: time.Now()}
	if err := st.CreateUser(u, "hash"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := st.UpsertProfile(store.ProfileInput{
		ID: "p-codex", Name: "Codex", Engine: model.EngineCodex, AuthMode: model.AuthModeHostLogin, ModelID: "gpt-6-luna", Enabled: true, IsDefault: true,
	}); err != nil {
		t.Fatalf("UpsertProfile codex: %v", err)
	}
	if err := st.UpsertProfile(store.ProfileInput{
		ID: "p-agy", Name: "Antigravity", Engine: model.EngineAntigravity, AuthMode: model.AuthModeHostLogin, ModelID: "gemini-4-hydrogen", Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertProfile agy: %v", err)
	}

	th := model.Thread{
		ID: "th1", UserID: u.ID, Title: "New Thread", ProfileID: "p-codex", Engine: model.EngineCodex, ModelID: "gpt-6-luna",
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := st.CreateThread(th); err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	bus := events.NewBus()
	ch, unsub := bus.Subscribe(u.ID)
	defer unsub()

	codex := &fakeAdapter{kind: model.EngineCodex}
	agy := &fakeAdapter{kind: model.EngineAntigravity}
	coord := NewCoordinator(config.Default(), st, lease.NewStore(), bus, "http://127.0.0.1:8091", "http://127.0.0.1:8092/mcp", codex, agy)

	// Turn 1 on Codex
	if _, _, err := coord.StartTurn(u, th.ID, "first question", "p-codex", nil); err != nil {
		t.Fatalf("StartTurn 1: %v", err)
	}
	waitTurnDone(t, ch)

	// Turn 2 still on Codex -> should resume codex-thread-1 without context_handoff
	if _, _, err := coord.StartTurn(u, th.ID, "second question", "p-codex", nil); err != nil {
		t.Fatalf("StartTurn 2: %v", err)
	}
	waitTurnDone(t, ch)

	if len(codex.calls) != 2 || codex.calls[1].ProviderThreadID != "codex-thread-1" {
		t.Fatalf("expected resume on second turn, got %+v", codex.calls)
	}

	// Turn 3 switches to Antigravity -> should receive <context_handoff> containing previous turns!
	if _, _, err := coord.StartTurn(u, th.ID, "continue on agy", "p-agy", nil); err != nil {
		t.Fatalf("StartTurn 3: %v", err)
	}
	waitTurnDone(t, ch)

	if len(agy.calls) != 1 || !strings.Contains(agy.calls[0].Prompt, "<context_handoff>") || !strings.Contains(agy.calls[0].Prompt, "first question") {
		t.Fatalf("expected context handoff when switching engine, got %+v", agy.calls)
	}
}

func waitTurnDone(t *testing.T, ch <-chan events.Event) {
	t.Helper()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Type == "turn_done" {
				return
			}
		case <-timeout:
			t.Fatal("timed out waiting for turn_done")
		}
	}
}

func TestGrokStreamParser(t *testing.T) {
	p := &grokStreamParser{}
	var got []StreamEvent
	emit := func(ev StreamEvent) { got = append(got, ev) }

	lines := []string{
		`{"type":"system","subtype":"init","session_id":"grok-sess-42"}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"plan..."}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello "}}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"mcp__cloud_computer__exec_command","input":{"command":"ls"}}]}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"world"}}}`,
	}
	for _, line := range lines {
		p.consumeLine([]byte(line), emit)
	}

	if p.sessionID != "grok-sess-42" {
		t.Fatalf("expected session_id grok-sess-42, got %q", p.sessionID)
	}
	if p.text.String() != "hello world" {
		t.Fatalf("expected text 'hello world', got %q", p.text.String())
	}
	if p.thinking.String() != "plan..." {
		t.Fatalf("expected thinking 'plan...', got %q", p.thinking.String())
	}
	if len(p.steps) != 1 || p.steps[0].Name != "exec_command" {
		t.Fatalf("expected 1 tool step, got %+v", p.steps)
	}
	if p.err != nil {
		t.Fatalf("unexpected err: %v", p.err)
	}

	// Verify explicit error event capture.
	pErr := &grokStreamParser{}
	pErr.consumeLine([]byte(`{"type":"error","error":{"message":"Not signed in"}}`), emit)
	if pErr.err == nil || !strings.Contains(pErr.err.Error(), "Not signed in") {
		t.Fatalf("expected error capture, got %v", pErr.err)
	}
}

func TestClaudeAdapterAvailableAndStreamParser(t *testing.T) {
	if NewClaudeAdapter(config.Config{}).Available() {
		t.Fatal("expected Available() false when ClaudeBin is empty")
	}
	if !NewClaudeAdapter(config.Config{ClaudeBin: "/usr/bin/claude"}).Available() {
		t.Fatal("expected Available() true when ClaudeBin is set")
	}

	p := &claudeStreamParser{}
	var got []StreamEvent
	emit := func(ev StreamEvent) { got = append(got, ev) }

	lines := []string{
		`{"type":"system","subtype":"init","session_id":"claude-sess-7"}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"plan..."}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hello "}}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"mcp__cloud_computer__bash_exec","input":{"command":"ls"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok","is_error":false}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"cloud_computer__file_read","input":{"path":"/workspace"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","is_error":true,"content":[{"type":"text","text":"denied"}]}]}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"world"}}}`,
	}
	for _, line := range lines {
		p.consumeLine([]byte(line), emit)
	}

	if p.sessionID != "claude-sess-7" {
		t.Fatalf("expected session_id claude-sess-7, got %q", p.sessionID)
	}
	if p.text.String() != "hello world" {
		t.Fatalf("expected text 'hello world', got %q", p.text.String())
	}
	if p.thinking.String() != "plan..." {
		t.Fatalf("expected thinking 'plan...', got %q", p.thinking.String())
	}
	if len(p.steps) != 2 || p.steps[0].Name != "bash_exec" || p.steps[0].Output != "ok" || p.steps[0].IsError || !p.steps[0].Done {
		t.Fatalf("mcp__ prefix tool step: %+v", p.steps)
	}
	if p.steps[1].Name != "file_read" || p.steps[1].Output != "denied" || !p.steps[1].IsError || !p.steps[1].Done {
		t.Fatalf("cloud_computer__ prefix tool step: %+v", p.steps[1])
	}
	if p.err != nil {
		t.Fatalf("unexpected err: %v", p.err)
	}
	if len(got) < 4 {
		t.Fatalf("expected stream events, got %d", len(got))
	}

	pResultErr := &claudeStreamParser{}
	pResultErr.consumeLine([]byte(`{"type":"result","is_error":true,"result":"rate limited"}`), nil)
	if pResultErr.err == nil || !strings.Contains(pResultErr.err.Error(), "rate limited") {
		t.Fatalf("expected result.is_error, got %v", pResultErr.err)
	}

	pErr := &claudeStreamParser{}
	pErr.consumeLine([]byte(`{"type":"error","error":{"message":"Not signed in"}}`), nil)
	if pErr.err == nil || !strings.Contains(pErr.err.Error(), "Not signed in") {
		t.Fatalf("expected error event, got %v", pErr.err)
	}
}

func TestAntigravityToolPermissionGate(t *testing.T) {
	if !isAllowedAntigravityTool("call_mcp_tool", "cloud_computer") {
		t.Fatal("expected cloud_computer MCP call to be allowed")
	}
	if isAllowedAntigravityTool("call_mcp_tool", "chrome-devtools") {
		t.Fatal("expected non-cloud_computer MCP server to be denied")
	}
	if isAllowedAntigravityTool("read_file", "cloud_computer") {
		t.Fatal("expected host read_file to be denied even if args mention cloud_computer")
	}
	if isAllowedAntigravityTool("run_command", "") {
		t.Fatal("expected host run_command to be denied")
	}
}

func TestNormalizeToolName(t *testing.T) {
	cases := map[string]string{
		"mcp__cloud_computer__bash_exec":  "bash_exec",
		"cloud_computer__file_read":       "file_read",
		"browser":                         "browser",
		"  mcp__cloud_computer__desktop ": "desktop",
	}
	for in, want := range cases {
		if got := normalizeToolName(in); got != want {
			t.Fatalf("normalizeToolName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClaudeSilentAssistantAndDeltaDedup(t *testing.T) {
	p := &claudeStreamParser{}
	var got []StreamEvent
	emit := func(ev StreamEvent) { got = append(got, ev) }
	silent := []string{
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"alpha"},{"type":"text","text":"hello"},{"type":"tool_use","id":"t1","name":"mcp__cloud_computer__bash_exec","input":{"cmd":"ls"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","text":"beta"},{"type":"text","text":" world"}]}}`,
	}
	for _, line := range silent {
		p.consumeLine([]byte(line), emit)
	}
	if p.thinking.String() != "alphabeta" || p.text.String() != "hello world" {
		t.Fatalf("silent assistant dropped content: thinking=%q text=%q", p.thinking.String(), p.text.String())
	}
	if len(p.steps) != 1 || p.steps[0].Name != "bash_exec" {
		t.Fatalf("silent tool_use: %+v", p.steps)
	}
	if args, _ := p.steps[0].Args.(map[string]any); args["cmd"] != "ls" {
		t.Fatalf("silent tool args: %#v", p.steps[0].Args)
	}
	if countKind(got, EventThinkingDelta) != 2 || countKind(got, EventTextDelta) != 2 || countKind(got, EventToolStart) != 1 {
		t.Fatalf("silent events: %+v", got)
	}

	streamed := &claudeStreamParser{}
	got = nil
	lines := []string{
		`{"type":"stream_event","event":{"type":"message_start"}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"thinking"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"plan"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"tool_use","id":"t1","name":"cloud_computer__file_read"}}}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":"hi"},{"type":"tool_use","id":"t1","name":"cloud_computer__file_read","input":{"path":"/workspace/a.txt"}}]}}`,
	}
	for _, line := range lines {
		streamed.consumeLine([]byte(line), emit)
	}
	if streamed.thinking.String() != "plan" || streamed.text.String() != "hi" {
		t.Fatalf("delta duplicated or dropped: thinking=%q text=%q", streamed.thinking.String(), streamed.text.String())
	}
	if len(streamed.steps) != 1 || streamed.steps[0].Name != "file_read" {
		t.Fatalf("streamed tool: %+v", streamed.steps)
	}
	if args, _ := streamed.steps[0].Args.(map[string]any); args["path"] != "/workspace/a.txt" {
		t.Fatalf("streamed tool args not updated: %#v", streamed.steps[0].Args)
	}
	if countKind(got, EventPhase) != 1 || countKind(got, EventThinkingDelta) != 1 || countKind(got, EventTextDelta) != 1 || countKind(got, EventToolStart) != 2 {
		t.Fatalf("delta events: %+v", got)
	}
}

func TestGrokSilentAssistantIsNotDropped(t *testing.T) {
	p := &grokStreamParser{}
	var got []StreamEvent
	p.consumeLine([]byte(`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"reason"},{"type":"text","text":"answer"},{"type":"tool_use","id":"g1","name":"mcp__cloud_computer__browser","input":{"action":"open","url":"https://example.com"}}]}}`), func(ev StreamEvent) {
		got = append(got, ev)
	})
	if p.thinking.String() != "reason" || p.text.String() != "answer" {
		t.Fatalf("grok silent turn dropped text: thinking=%q text=%q", p.thinking.String(), p.text.String())
	}
	if len(p.steps) != 1 || p.steps[0].Name != "browser" {
		t.Fatalf("grok tool: %+v", p.steps)
	}
	if countKind(got, EventThinkingDelta) != 1 || countKind(got, EventTextDelta) != 1 || countKind(got, EventToolStart) != 1 {
		t.Fatalf("grok events: %+v", got)
	}

	// A following delta round must not replay the assistant snapshot.
	p.consumeLine([]byte(`{"type":"stream_event","event":{"type":"message_start"}}`), func(StreamEvent) {})
	p.consumeLine([]byte(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":" more"}}}`), func(StreamEvent) {})
	p.consumeLine([]byte(`{"type":"assistant","message":{"content":[{"type":"text","text":" more"}]}}`), func(StreamEvent) {})
	if p.text.String() != "answer more" {
		t.Fatalf("grok delta duplicated: %q", p.text.String())
	}
}

func TestGrokSkipsReplayedTextDelta(t *testing.T) {
	p := &grokStreamParser{}
	sent := "上一版又丑又是静图。我按这个意见重画。"
	p.consumeLine([]byte(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"`+sent+`"}}}`), nil)
	p.consumeLine([]byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"`+sent+`"}]}}`), nil)
	p.consumeLine([]byte(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"`+sent+`"}}}`), nil)
	if p.text.String() != sent {
		t.Fatalf("replayed grok text: %q", p.text.String())
	}
}

func TestGrokACPThoughtMessageAndUseTool(t *testing.T) {
	p := &grokStreamParser{}
	var got []StreamEvent
	emit := func(ev StreamEvent) { got = append(got, ev) }
	p.consumeLine([]byte(`{"method":"session/update","params":{"sessionId":"grok-acp-1","update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"plan"}}}}`), emit)
	p.consumeLine([]byte(`{"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello"}}}}`), emit)
	p.consumeLine([]byte(`{"method":"session/update","params":{"update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"search_tool","rawInput":{"query":"file_list"}}}}`), emit)
	p.consumeLine([]byte(`{"method":"session/update","params":{"update":{"sessionUpdate":"tool_call","toolCallId":"c2","title":"use_tool","rawInput":{"tool_name":"cloud_computer__file_list","tool_input":{"path":"/workspace"}}}}}`), emit)
	p.consumeLine([]byte(`{"method":"session/update","params":{"update":{"sessionUpdate":"tool_call_update","toolCallId":"c2","status":"completed","title":"cloud_computer__file_list","rawInput":{"tool_name":"cloud_computer__file_list","tool_input":{"path":"/workspace"}},"rawOutput":{"type":"MCP","output":{"OkayOutput":"README.txt"}}}}}`), emit)
	if p.sessionID != "grok-acp-1" {
		t.Fatalf("session %q", p.sessionID)
	}
	if p.thinking.String() != "plan" || p.text.String() != "hello" {
		t.Fatalf("acp text thinking=%q text=%q", p.thinking.String(), p.text.String())
	}
	if len(p.steps) != 1 || p.steps[0].Name != "file_list" || !p.steps[0].Done || p.steps[0].Output != "README.txt" {
		t.Fatalf("acp tool %+v", p.steps)
	}
	if args, _ := p.steps[0].Args.(map[string]any); args["path"] != "/workspace" {
		t.Fatalf("acp args %#v", p.steps[0].Args)
	}
	if countKind(got, EventThinkingDelta) != 1 || countKind(got, EventTextDelta) != 1 || countKind(got, EventToolStart) != 1 || countKind(got, EventToolEnd) != 1 {
		t.Fatalf("acp events %+v", got)
	}
}

func TestAntigravityCallMCPToolUnwrap(t *testing.T) {
	a := &AntigravityAdapter{}
	var text, think strings.Builder
	var steps []model.ToolStep
	var got []StreamEvent
	emit := func(ev StreamEvent) { got = append(got, ev) }
	a.handleNotification(rpcEnvelope{
		Method: "session/update",
		Params: json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"call_mcp_tool","rawInput":{"ToolName":"mcp__cloud_computer__bash_exec","Arguments":{"cmd":"ls"}}}}`),
	}, &text, &think, &steps, emit)
	if len(got) != 1 || got[0].Kind != EventToolStart || got[0].Step.Name != "bash_exec" {
		t.Fatalf("tool_call unwrap: %+v", got)
	}
	if args, _ := got[0].Step.Args.(map[string]any); args["cmd"] != "ls" {
		t.Fatalf("tool_call args: %#v", got[0].Step.Args)
	}

	a.handleNotification(rpcEnvelope{
		Method: "session/update",
		Params: json.RawMessage(`{"update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","title":"call_mcp_tool","status":"completed","rawInput":{"toolName":"mcp__cloud_computer__browser","arguments":{"action":"snapshot"}},"rawOutput":{"ok":true}}}`),
	}, &text, &think, &steps, emit)
	if len(steps) != 1 || steps[0].Name != "browser" || !steps[0].Done {
		t.Fatalf("tool_call_update unwrap: %+v", steps)
	}
	if args, _ := steps[0].Args.(map[string]any); args["action"] != "snapshot" {
		t.Fatalf("tool_call_update args: %#v", steps[0].Args)
	}

	direct := []StreamEvent{}
	a.handleNotification(rpcEnvelope{
		Method: "session/update",
		Params: json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"c2","title":"file_list","rawInput":{"path":"/workspace"}}}`),
	}, &text, &think, &steps, func(ev StreamEvent) { direct = append(direct, ev) })
	if len(direct) != 1 || direct[0].Step.Name != "file_list" {
		t.Fatalf("plain tool call: %+v", direct)
	}
	if args, _ := direct[0].Step.Args.(map[string]any); args["path"] != "/workspace" {
		t.Fatalf("plain tool args should stay intact: %#v", direct[0].Step.Args)
	}
}

type scriptedAdapter struct {
	kind model.EngineKind
	fn   func(TurnRequest) (TurnResult, error)
}

func (s *scriptedAdapter) Kind() model.EngineKind { return s.kind }
func (s *scriptedAdapter) Available() bool        { return true }
func (s *scriptedAdapter) RunTurn(_ context.Context, req TurnRequest) (TurnResult, error) {
	return s.fn(req)
}

func TestCoordinatorTimelinePhaseAndPartialPersist(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "zeno.db"), filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u := model.User{ID: "u1", Email: "a@example.com", Username: "alice", Role: "user", CreatedAt: time.Now()}
	if err := st.CreateUser(u, "hash"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := st.UpsertProfile(store.ProfileInput{
		ID: "p1", Name: "Claude", Engine: model.EngineClaude, AuthMode: model.AuthModeAPIKey, ModelID: "claude", Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}
	th := model.Thread{
		ID: "th1", UserID: u.ID, Title: "New Thread", ProfileID: "p1", Engine: model.EngineClaude, ModelID: "claude",
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := st.CreateThread(th); err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	bus := events.NewBus()
	ch, unsub := bus.Subscribe(u.ID)
	defer unsub()

	adapter := &scriptedAdapter{kind: model.EngineClaude, fn: func(req TurnRequest) (TurnResult, error) {
		req.Emit(StreamEvent{Kind: EventPhase, Text: "thinking"})
		req.Emit(StreamEvent{Kind: EventThinkingDelta, Text: "look"})
		req.Emit(StreamEvent{Kind: EventTextDelta, Text: "checking "})
		req.Emit(StreamEvent{Kind: EventToolStart, Step: model.ToolStep{ID: "s1", Name: "bash_exec"}})
		time.Sleep(20 * time.Millisecond)
		req.Emit(StreamEvent{Kind: EventToolStart, Step: model.ToolStep{ID: "s1", Name: "bash_exec", Args: map[string]any{"cmd": "ls"}}})
		req.Emit(StreamEvent{Kind: EventToolEnd, Step: model.ToolStep{ID: "s1", Output: "a.txt"}})

		items, err := st.ListThreadItems(th.ID)
		if err != nil {
			t.Errorf("mid-turn list: %v", err)
		}
		var assistant model.ThreadItem
		for _, it := range items {
			if it.Role == "assistant" {
				assistant = it
			}
		}
		if assistant.Status != "running" || assistant.Phase != "tool" || assistant.Thinking != "look" || assistant.Text != "checking " {
			t.Errorf("mid-turn state: status=%s phase=%s thinking=%q text=%q", assistant.Status, assistant.Phase, assistant.Thinking, assistant.Text)
		}
		if len(assistant.Timeline) != 3 || assistant.Timeline[0].Kind != "thinking" || assistant.Timeline[0].Text != "look" || assistant.Timeline[1].Kind != "text" || assistant.Timeline[2].Kind != "tool" || assistant.Timeline[2].StepID != "s1" {
			t.Errorf("mid-turn timeline: %+v", assistant.Timeline)
		}
		if len(assistant.Steps) != 1 || assistant.Steps[0].Name != "bash_exec" || assistant.Steps[0].StartedAt == 0 || assistant.Steps[0].DurationMs < 1 || !assistant.Steps[0].Done {
			t.Errorf("mid-turn step: %+v", assistant.Steps)
		}

		req.Emit(StreamEvent{Kind: EventTextDelta, Text: "done"})
		return TurnResult{ProviderThreadID: "claude-1", Text: "checking done"}, nil
	}}
	coord := NewCoordinator(config.Default(), st, lease.NewStore(), bus, "http://127.0.0.1:1", "http://127.0.0.1:2/mcp", adapter)
	if _, _, err := coord.StartTurn(u, th.ID, "list files", "p1", nil); err != nil {
		t.Fatalf("StartTurn: %v", err)
	}

	var kinds []string
	timeout := time.After(3 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Type == "agui" {
				if kind := aguiEventType(ev.Payload); kind != "" {
					kinds = append(kinds, kind)
				}
			}
			if ev.Type == "turn_done" {
				goto finished
			}
		case <-timeout:
			t.Fatal("timed out waiting for turn_done")
		}
	}
finished:
	joined := strings.Join(kinds, ",")
	for _, kind := range []string{"RUN_STARTED", "REASONING_MESSAGE_CONTENT", "TEXT_MESSAGE_CONTENT", "TOOL_CALL_START", "TOOL_CALL_RESULT", "ACTIVITY_SNAPSHOT", "RUN_FINISHED"} {
		if !strings.Contains(joined, kind) {
			t.Fatalf("missing %s in %v", kind, kinds)
		}
	}
	items, err := st.ListThreadItems(th.ID)
	if err != nil {
		t.Fatalf("ListThreadItems: %v", err)
	}
	var assistant model.ThreadItem
	for _, it := range items {
		if it.Role == "assistant" {
			assistant = it
		}
	}
	if assistant.Status != "completed" || assistant.Phase != "" || assistant.Text != "checking done" {
		t.Fatalf("final item: status=%s phase=%q text=%q", assistant.Status, assistant.Phase, assistant.Text)
	}
	if len(assistant.Timeline) != 4 ||
		assistant.Timeline[0].Kind != "thinking" || assistant.Timeline[0].Text != "look" ||
		assistant.Timeline[1].Kind != "text" || assistant.Timeline[1].Text != "checking " ||
		assistant.Timeline[2].Kind != "tool" || assistant.Timeline[2].StepID != "s1" ||
		assistant.Timeline[3].Kind != "text" || assistant.Timeline[3].Text != "done" {
		t.Fatalf("final timeline: %+v", assistant.Timeline)
	}
	if len(assistant.Steps) != 1 || assistant.Steps[0].StartedAt == 0 || assistant.Steps[0].DurationMs < 1 {
		t.Fatalf("final step timing: %+v", assistant.Steps)
	}
	if args, _ := assistant.Steps[0].Args.(map[string]any); args["cmd"] != "ls" || assistant.Steps[0].Output != "a.txt" {
		t.Fatalf("final step payload: %+v", assistant.Steps[0])
	}
}

func aguiEventType(payload any) string {
	switch ev := payload.(type) {
	case agui.Event:
		kind, _ := ev["type"].(string)
		return kind
	case map[string]any:
		kind, _ := ev["type"].(string)
		return kind
	default:
		return ""
	}
}

func countKind(events []StreamEvent, kind StreamEventKind) int {
	n := 0
	for _, ev := range events {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}
