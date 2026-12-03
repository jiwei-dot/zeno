package brain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/events"
)

func TestSharedKeyOpensAfterProviderRename(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ZENO_MASTER_KEY_FILE", filepath.Join(dir, "master.key"))
	cfg := config.Default()
	cfg.DataDir = filepath.Join(dir, "data")
	mgr, err := NewManager(cfg, events.NewBus(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.UpdateConfig(BrainConfig{
		Provider: "custom-openai",
		API:      "openai-completions",
		BaseURL:  "https://api.deepseek.com",
		APIKey:   "sk-test-key-value",
		ModelID:  "deepseek-flash",
	}); err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	mgr.brainCfg.Provider = "anthropic"
	mgr.brainCfg.API = "anthropic-messages"
	mgr.brainCfg.BaseURL = "https://api.deepseek.com/anthropic"
	mgr.mu.Unlock()

	_, _, key, _, _, err := mgr.Upstream("someone")
	if err != nil {
		t.Fatal(err)
	}
	if key != "sk-test-key-value" {
		t.Fatalf("key did not open after the provider rename")
	}
	_, _, key, _, _, err = mgr.Upstream("someone")
	if err != nil || key != "sk-test-key-value" {
		t.Fatalf("second open: %v", err)
	}
}

func TestSkillsCount(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	workDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(workDir, "skills", "demo"), 0o755)
	_ = os.WriteFile(filepath.Join(workDir, "skills", "demo", "SKILL.md"), []byte("---\nname: demo\ndescription: test\n---\n"), 0o644)

	mgr, err := NewManager(cfg, events.NewBus(), workDir)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	st := mgr.Status("alice")
	if st.SkillsCount != 1 {
		t.Fatalf("expected SkillsCount=1, got %+v", st)
	}
}

func TestCurrentSessionIgnoresLegacyJSONL(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	mgr, err := NewManager(cfg, events.NewBus(), t.TempDir())
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}

	legacy := filepath.Join(cfg.DataDir, "brain", "sessions", "bob.jsonl")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	if err := os.WriteFile(legacy, []byte("{\"type\":\"message\"}\n"), 0o644); err != nil {
		t.Fatalf("write legacy: %v", err)
	}

	hist, err := mgr.History("bob")
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(hist) != 0 {
		t.Fatalf("legacy jsonl was treated as a session: %+v", hist)
	}
	if st := mgr.Status("bob"); st.HasCheckpoint || st.SessionFile != "" {
		t.Fatalf("status followed the legacy file: %+v", st)
	}

	if err := mgr.ResetSession("bob"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	first := mgr.Status("bob").SessionFile
	if !strings.Contains(first, filepath.Join("brain", "users", "bob", "sessions")) {
		t.Fatalf("session dir = %s", first)
	}
	if strings.Contains(first, filepath.Join("brain", "sessions")) {
		t.Fatalf("session dir still uses the legacy folder: %s", first)
	}

	if err := mgr.ResetSession("bob"); err != nil {
		t.Fatalf("second reset: %v", err)
	}
	second := mgr.Status("bob").SessionFile
	if first == second {
		t.Fatalf("new session reused %s", first)
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatalf("previous session directory was removed: %v", err)
	}
}

func TestHistoryReadsClaudeTranscript(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	mgr, err := NewManager(cfg, events.NewBus(), t.TempDir())
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	if err := mgr.ResetSession("bob"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	dir := mgr.Status("bob").SessionFile
	body := strings.Join([]string{
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"把视频剪成一分钟"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"先看文件"},{"type":"tool_use","id":"c1","name":"Skill","input":{"skill":"cut-video"}}]}}`,
		`{"type":"user","uuid":"u2","timestamp":"2026-01-01T00:00:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"loaded"}]}}`,
		`{"type":"assistant","uuid":"a2","timestamp":"2026-01-01T00:00:04Z","message":{"role":"assistant","content":[{"type":"text","text":"剪好了"}]}}`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(body+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hist, err := mgr.History("bob")
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 3 || hist[0].Text != "把视频剪成一分钟" || hist[1].Thinking != "先看文件" || len(hist[1].ToolCalls) != 1 || !hist[1].ToolCalls[0].Done || hist[2].Text != "剪好了" {
		t.Fatalf("history = %+v", hist)
	}
	sessions := mgr.Sessions("bob")
	if len(sessions) != 1 || sessions[0].Title != "把视频剪成一分钟" || !sessions[0].Current {
		t.Fatalf("sessions = %+v", sessions)
	}
	if err := mgr.OpenSession("bob", "00000000-0000-4000-8000-000000000000"); err == nil {
		t.Fatal("opened a session that is not this user's")
	}
}

func TestTranscriptParserAlignsWithT3CodeRules(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	mgr, err := NewManager(cfg, events.NewBus(), t.TempDir())
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	if err := mgr.ResetSession("bob"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	dir := mgr.Status("bob").SessionFile
	lines := []string{
		`{"type":"queue-operation","operation":"enqueue"}`,
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"看下视频"}}`,
		`{"type":"attachment","uuid":"att1"}`,
		// Synthetic / sidechain / teamName / parent_tool_use_id must be filtered out
		`{"type":"assistant","uuid":"a_syn","timestamp":"2026-01-01T00:00:02Z","message":{"id":"m0","model":"<synthetic>","stop_reason":"end_turn","content":[{"type":"text","text":"Goal set"}]}}`,
		`{"type":"assistant","uuid":"a_side","isSidechain":true,"timestamp":"2026-01-01T00:00:02Z","message":{"id":"ms","stop_reason":"end_turn","content":[{"type":"text","text":"sidechain"}]}}`,
		// Split rows sharing message.id = "m1"
		`{"type":"assistant","uuid":"a1a","timestamp":"2026-01-01T00:00:02Z","message":{"id":"m1","model":"deepseek-flash","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"先查一下"}]}}`,
		`{"type":"assistant","uuid":"a1b","timestamp":"2026-01-01T00:00:03Z","message":{"id":"m1","model":"deepseek-flash","stop_reason":"tool_use","content":[{"type":"text","text":"我先看一下目录。"}]}}`,
		`{"type":"assistant","uuid":"a1c","timestamp":"2026-01-01T00:00:04Z","message":{"id":"m1","model":"deepseek-flash","stop_reason":"tool_use","content":[{"type":"tool_use","id":"c1","name":"mcp__cloud_computer__bash_exec","input":{"cmd":"ls /workspace"}}]}}`,
		// Subagent call must be ignored
		`{"type":"assistant","uuid":"a_sub","parent_tool_use_id":"c1","timestamp":"2026-01-01T00:00:05Z","message":{"id":"m_sub","stop_reason":"end_turn","content":[{"type":"text","text":"nested"}]}}`,
		// Structured toolUseResult
		`{"type":"user","uuid":"u2","timestamp":"2026-01-01T00:00:06Z","toolUseResult":{"stdout":"demo.mp4\n","stderr":""},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":[]}]}}`,
		// Final assistant message
		`{"type":"assistant","uuid":"a2a","timestamp":"2026-01-01T00:00:07Z","message":{"id":"m2","model":"deepseek-flash","stop_reason":"end_turn","content":[{"type":"thinking","thinking":"找到了"}]}}`,
		`{"type":"assistant","uuid":"a2b","timestamp":"2026-01-01T00:00:08Z","message":{"id":"m2","model":"deepseek-flash","stop_reason":"end_turn","content":[{"type":"text","text":"目录里有 demo.mp4。"}]}}`,
	}
	if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hist, err := mgr.History("bob")
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 3 {
		t.Fatalf("expected 3 coalesced entries, got %d: %+v", len(hist), hist)
	}
	if hist[1].Phase != "commentary" || len(hist[1].ToolCalls) != 1 || hist[1].ToolCalls[0].Output != "demo.mp4" {
		t.Fatalf("unexpected pre-tool entry: %+v", hist[1])
	}
	if hist[2].Phase != "final_answer" || hist[2].Thinking != "找到了" || hist[2].Text != "目录里有 demo.mp4。" {
		t.Fatalf("unexpected final entry: %+v", hist[2])
	}
}
