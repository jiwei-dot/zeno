package brain

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jiwei/agent-sandbox/internal/agent"
	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/redact"
	"github.com/jiwei/agent-sandbox/internal/secret"
)

// BrainConfig defines the shared model the Claude agent uses.
type BrainConfig struct {
	Provider       string            `json:"provider"`
	API            string            `json:"api"`
	BaseURL        string            `json:"base_url"`
	APIKey         string            `json:"api_key"`
	ModelID        string            `json:"model_id"`
	ContextWindow  int               `json:"context_window"`
	ThinkingLevel  string            `json:"thinking_level"`
	IdleReclaimSec int               `json:"idle_reclaim_sec"`
	Providers      []ProviderAccount `json:"providers,omitempty"`
}

// BrainStatus describes a user's agent runtime and current session directory.
type BrainStatus struct {
	UserID        string `json:"user_id"`
	Running       bool   `json:"running"`
	Streaming     bool   `json:"streaming"`
	PID           int    `json:"pid,omitempty"`
	SessionFile   string `json:"session_file"`
	HasCheckpoint bool   `json:"has_checkpoint"`
	SessionBytes  int64  `json:"session_bytes"`
	SkillsCount   int    `json:"skills_count"`
	Configured    bool   `json:"configured"`
	ModelID       string `json:"model_id,omitempty"`
}

// HistoryToolCall is one tool invocation hydrated from the current session.
type HistoryToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Args      any    `json:"args,omitempty"`
	Output    string `json:"output,omitempty"`
	IsError   bool   `json:"is_error,omitempty"`
	Done      bool   `json:"done"`
	Timestamp string `json:"timestamp,omitempty"`
}

// HistoryMessage is one turn hydrated from the current session transcript.
type HistoryMessage struct {
	ID         string            `json:"id"`
	Role       string            `json:"role"`
	Text       string            `json:"text,omitempty"`
	Thinking   string            `json:"thinking,omitempty"`
	Phase      string            `json:"phase,omitempty"`
	StopReason string            `json:"stop_reason,omitempty"`
	ToolCalls  []HistoryToolCall `json:"tool_calls,omitempty"`
	Timestamp  string            `json:"timestamp,omitempty"`
}

// Manager stores model config and session history, and forwards each turn to the Claude agent.
type Manager struct {
	cfg        config.Config
	bus        *events.Bus
	mcpBaseURL string
	skillsDir  string

	mu        sync.Mutex
	brainCfg  BrainConfig
	tenantOf  func(userID string) string
	tenantCfg map[string]BrainConfig
	box       *secret.Box
	agentChat func(context.Context, string, agent.Turn) (agent.Reply, error)
	turns     map[string]*sync.Mutex
	cancels   map[string]context.CancelFunc
	active    map[string]bool
}

// NewManager stores sessions and model config under data/brain and reads skills from skills/.
func NewManager(cfg config.Config, bus *events.Bus, workDir string) (*Manager, error) {
	brainDir := filepath.Join(cfg.DataDir, "brain")
	if err := os.MkdirAll(filepath.Join(brainDir, "users"), 0o755); err != nil {
		return nil, err
	}

	port := "8090"
	if _, p, err := net.SplitHostPort(cfg.ListenAddr); err == nil && p != "" {
		port = p
	}

	m := &Manager{
		cfg:        cfg,
		bus:        bus,
		mcpBaseURL: fmt.Sprintf("http://127.0.0.1:%s/mcp", port),
		skillsDir:  filepath.Join(workDir, "skills"),
		tenantCfg:  make(map[string]BrainConfig),
		turns:      map[string]*sync.Mutex{},
		cancels:    make(map[string]context.CancelFunc),
		active:     make(map[string]bool),
		brainCfg: BrainConfig{
			Provider:       "custom-openai",
			API:            "openai-completions",
			BaseURL:        "http://127.0.0.1:3000/v1",
			ModelID:        "gpt-4o",
			IdleReclaimSec: 300,
		},
	}
	box, err := secret.Load(masterKeyPath())
	if err != nil {
		return nil, err
	}
	m.box = box
	m.loadConfig()
	m.loadTenantConfigs()
	m.sealStored()
	return m, nil
}

func masterKeyPath() string {
	if p := os.Getenv("ZENO_MASTER_KEY_FILE"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "zeno-master.key")
	}
	return filepath.Join(home, ".config", "zeno", "master.key")
}

// SetTenantResolver maps a sandbox user id to the tenant whose model credentials should run.
func (m *Manager) SetTenantResolver(fn func(userID string) string) {
	m.mu.Lock()
	m.tenantOf = fn
	m.mu.Unlock()
}

// GetConfig returns the current BrainConfig (with APIKey masked for GET responses if requested).
func (m *Manager) GetConfig(maskSecret bool) BrainConfig {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.brainCfg
	if cp.ContextWindow <= 0 {
		cp.ContextWindow = 1000000
	}
	if cp.ThinkingLevel == "" {
		cp.ThinkingLevel = "low"
	}
	if maskSecret {
		cp = maskConfig(cp)
	}
	return cp
}

// EffectiveConfig resolves the model config a user will actually run, including tenant override.
func (m *Manager) EffectiveConfig(userID string, mask bool) BrainConfig {
	cfg := m.resolve(userID)
	if cfg.ContextWindow <= 0 {
		cfg.ContextWindow = 1000000
	}
	if cfg.ThinkingLevel == "" {
		cfg.ThinkingLevel = "low"
	}
	if mask {
		cfg = maskConfig(cfg)
	}
	return cfg
}

// TenantView returns the config a tenant admin edits. shared is true when the API key still comes from the deployment default.
func (m *Manager) TenantView(tenantID string, mask bool) (BrainConfig, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	local, ok := m.tenantCfg[tenantID]
	shared := tenantID == "" || !ok || local.APIKey == ""
	cfg := m.brainCfg
	if ok && tenantID != "" {
		cfg = overlay(m.brainCfg, local)
	}
	if cfg.ContextWindow <= 0 {
		cfg.ContextWindow = 1000000
	}
	if cfg.ThinkingLevel == "" {
		cfg.ThinkingLevel = "low"
	}
	if mask {
		cfg = maskConfig(cfg)
	}
	return cfg, shared
}

// UpdateTenantConfig stores a tenant override. Empty or masked keys do not copy the deployment secret into the tenant file.
func (m *Manager) UpdateTenantConfig(tenantID string, next BrainConfig) error {
	if strings.TrimSpace(tenantID) == "" {
		return fmt.Errorf("tenant id required")
	}
	m.mu.Lock()
	prev := m.tenantCfg[tenantID]
	stored := normalizeBrain(prev, next)
	m.sealLocked(tenantID, &stored)
	m.tenantCfg[tenantID] = stored
	m.saveTenantLocked(tenantID)
	m.mu.Unlock()
	return nil
}

// UpdateConfig persists the shared model config. The next turn uses it.
func (m *Manager) UpdateConfig(next BrainConfig) error {
	m.mu.Lock()
	m.brainCfg = normalizeBrain(m.brainCfg, next)
	m.saveConfigLocked()
	m.mu.Unlock()
	return nil
}

// Status returns model state and the current session directory for a user.
func (m *Manager) Status(userID string) BrainStatus {
	dir := m.currentSessionDir(userID)
	bcfg := m.resolve(userID)
	m.mu.Lock()
	streaming := m.active[userID]
	m.mu.Unlock()
	st := BrainStatus{
		Streaming:     streaming,
		UserID:        userID,
		SessionFile:   dir,
		HasCheckpoint: sessionHasTranscript(dir),
		Configured:    bcfg.ModelID != "" && (bcfg.APIKey != "" || bcfg.BaseURL != ""),
		ModelID:       bcfg.ModelID,
		SkillsCount:   m.countSkills(),
	}
	if st.HasCheckpoint {
		st.SessionBytes = sessionBytes(dir)
	}
	return st
}

// History returns the turns of the user's current Claude session.
// The old per-user jsonl is not read.
func (m *Manager) History(userID string) ([]HistoryMessage, error) {
	dir := m.currentSessionDir(userID)
	if dir == "" {
		return []HistoryMessage{}, nil
	}
	return parseClaudeTranscript(filepath.Join(dir, transcriptName))
}

// TenantID resolves the tenant for a sandbox user.
func (m *Manager) TenantID(userID string) string {
	m.mu.Lock()
	fn := m.tenantOf
	m.mu.Unlock()
	if fn == nil {
		return ""
	}
	return fn(userID)
}

// ModelFor returns the configured model id without revealing the provider key.
func (m *Manager) ModelFor(userID string) string {
	return m.EffectiveConfig(userID, true).ModelID
}

// SetAgent installs the container-backed Claude agent.
func (m *Manager) SetAgent(chat func(context.Context, string, agent.Turn) (agent.Reply, error)) {
	m.mu.Lock()
	m.agentChat = chat
	m.mu.Unlock()
}

// Upstream returns the provider the administrator assigned for every tenant.
// Tenants do not keep their own keys. The plaintext exists only for this call.
func (m *Manager) Upstream(string) (providerID, baseURL, apiKey, modelID, api string, err error) {
	m.mu.Lock()
	cfg := m.brainCfg
	m.mu.Unlock()
	if cfg.APIKey == "" {
		return "", "", "", "", "", fmt.Errorf("provider is not configured")
	}
	providerID = cfg.Provider
	if providerID == "" {
		providerID = "global"
	}
	apiKey, err = m.openSharedKey(cfg)
	if err != nil {
		return "", "", "", "", "", err
	}
	return providerID, cfg.BaseURL, apiKey, cfg.ModelID, cfg.API, nil
}

// openSharedKey decrypts the one admin key. A provider rename used to leave the
// ciphertext bound to the previous provider id, so opening only the current id failed.
func (m *Manager) openSharedKey(cfg BrainConfig) (string, error) {
	if cfg.APIKey == "" {
		return "", fmt.Errorf("provider is not configured")
	}
	current := cfg.Provider
	if current == "" {
		current = "global"
	}
	plain, openedAs, err := m.openKey(cfg.APIKey, current, cfg)
	if err != nil {
		return "", err
	}
	if openedAs != current {
		m.resealSharedKey(plain)
	}
	return plain, nil
}

func (m *Manager) openKey(sealed, current string, cfg BrainConfig) (plain, openedAs string, err error) {
	ids := []string{current, "global", "custom-openai", "deepseek"}
	for _, p := range cfg.Providers {
		if p.ID != "" {
			ids = append(ids, p.ID)
		}
	}
	seen := map[string]bool{}
	var last error
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		got, openErr := m.OpenProviderKey("global", id, sealed)
		if openErr == nil && got != "" {
			return got, id, nil
		}
		last = openErr
	}
	if last == nil {
		last = fmt.Errorf("provider is not configured")
	}
	return "", "", last
}

func (m *Manager) resealSharedKey(plain string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.brainCfg.APIKey = plain
	for i := range m.brainCfg.Providers {
		opened, _, err := m.openKey(m.brainCfg.Providers[i].APIKey, m.brainCfg.Providers[i].ID, m.brainCfg)
		if err == nil && opened != "" {
			m.brainCfg.Providers[i].APIKey = opened
		}
	}
	m.saveConfigLocked()
}

// Prompt sends a user message to the current session, resuming it when a transcript exists.
// Incremental events are published while the turn runs; Abort cancels the
// in-flight context and the container-side turn.
func (m *Manager) Prompt(ctx context.Context, userID, message string) error {
	if strings.TrimSpace(message) == "" {
		return fmt.Errorf("message required")
	}
	lock := m.lockUser(userID)
	lock.Lock()
	defer lock.Unlock()

	m.mu.Lock()
	chat := m.agentChat
	m.mu.Unlock()
	if chat == nil {
		return fmt.Errorf("agent is not running")
	}
	if m.readCurrentSessionID(userID) == "" {
		if err := m.ResetSession(userID); err != nil {
			return err
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.cancels[userID] = cancel
	m.active[userID] = true
	m.mu.Unlock()
	defer func() {
		cancel()
		m.mu.Lock()
		delete(m.cancels, userID)
		m.active[userID] = false
		m.mu.Unlock()
		m.publish(userID, "brain_state", "brain", "", m.Status(userID))
	}()

	m.publish(userID, "brain_state", "brain", "running", m.Status(userID))
	m.publish(userID, "brain_user", "", message, nil)

	turn := m.turnFor(userID, message)
	emittedText, emittedThinking, emittedTools := false, false, false
	turn.Emit = func(ev agent.Event) {
		switch ev.Kind {
		case agent.EventThinkingDelta:
			emittedThinking = true
			m.publish(userID, "brain_thinking_delta", "", redact.Text(ev.Text), nil)
		case agent.EventThinkingEnd:
			m.publish(userID, "brain_thinking_end", "", "", nil)
		case agent.EventTextDelta:
			emittedText = true
			m.publish(userID, "brain_delta", "", redact.Text(ev.Text), nil)
		case agent.EventTextEnd:
			var meta map[string]any
			if ev.Phase != "" {
				meta = map[string]any{"phase": ev.Phase}
			}
			m.publish(userID, "brain_text_end", "", "", meta)
		case agent.EventToolStart:
			emittedTools = true
			m.publish(userID, "brain_tool", ev.Step.Name, "", map[string]any{"id": ev.Step.ID, "args": ev.Step.Args})
		case agent.EventToolEnd:
			m.publish(userID, "brain_tool_end", ev.Step.Name, ev.Step.Output, map[string]any{
				"id": ev.Step.ID, "is_error": ev.Step.IsError, "output": ev.Step.Output,
			})
		}
	}

	reply, err := chat(runCtx, userID, turn)
	if err != nil && turn.Resume && resumeMissing(err) && runCtx.Err() == nil {
		if resetErr := m.ResetSession(userID); resetErr != nil {
			m.publish(userID, "brain_delta", "", readableAgentError(err), nil)
			m.publish(userID, "brain_settled", "", "", nil)
			return err
		}
		turn = m.turnFor(userID, message)
		turn.Emit = func(ev agent.Event) {
			// The retry restarts the visible turn from scratch.
			switch ev.Kind {
			case agent.EventThinkingDelta:
				emittedThinking = true
				m.publish(userID, "brain_thinking_delta", "", redact.Text(ev.Text), nil)
			case agent.EventThinkingEnd:
				m.publish(userID, "brain_thinking_end", "", "", nil)
			case agent.EventTextDelta:
				emittedText = true
				m.publish(userID, "brain_delta", "", redact.Text(ev.Text), nil)
			case agent.EventTextEnd:
				var meta map[string]any
				if ev.Phase != "" {
					meta = map[string]any{"phase": ev.Phase}
				}
				m.publish(userID, "brain_text_end", "", "", meta)
			case agent.EventToolStart:
				emittedTools = true
				m.publish(userID, "brain_tool", ev.Step.Name, "", map[string]any{"id": ev.Step.ID, "args": ev.Step.Args})
			case agent.EventToolEnd:
				m.publish(userID, "brain_tool_end", ev.Step.Name, ev.Step.Output, map[string]any{
					"id": ev.Step.ID, "is_error": ev.Step.IsError, "output": ev.Step.Output,
				})
			}
		}
		reply, err = chat(runCtx, userID, turn)
		if err == nil {
			reply.Text = "上一段接不上，这段从头开始。\n\n" + reply.Text
		}
	}
	if reply.SessionID != "" && reply.SessionID != turn.SessionID && validSessionID(reply.SessionID) {
		_ = os.WriteFile(filepath.Join(turn.SessionDir, "claude-id"), []byte(reply.SessionID+"\n"), 0o600)
	}

	// Fallback for a provider or SDK build that does not emit partial events.
	if !emittedThinking && reply.Thinking != "" {
		m.publish(userID, "brain_thinking_delta", "", redact.Text(reply.Thinking), nil)
		m.publish(userID, "brain_thinking_end", "", "", nil)
	}
	if !emittedText && reply.Text != "" {
		m.publish(userID, "brain_delta", "", redact.Text(reply.Text), nil)
		m.publish(userID, "brain_text_end", "", "", map[string]any{"phase": "final_answer"})
	}
	if !emittedTools {
		for _, step := range reply.Steps {
			m.publish(userID, "brain_tool", step.Name, "", map[string]any{"id": step.ID, "args": step.Args})
			m.publish(userID, "brain_tool_end", step.Name, step.Output, map[string]any{
				"id": step.ID, "is_error": step.IsError, "output": step.Output,
			})
		}
	}

	if err != nil {
		if runCtx.Err() != nil || ctx.Err() != nil {
			m.publish(userID, "brain_settled", "", "", map[string]any{"stopped": true})
			return nil
		}
		if reply.Text == "" && !emittedText {
			m.publish(userID, "brain_error", "", readableAgentError(err), nil)
			return err
		}
		m.publish(userID, "brain_settled", "", "", nil)
		return err
	}
	m.publish(userID, "brain_settled", "", "", nil)
	return nil
}

func readableAgentError(err error) string {
	s := strings.TrimSpace(err.Error())
	s = strings.TrimPrefix(s, "agent turn failed: ")
	s = strings.TrimPrefix(s, "Error: Claude Code returned an error result: ")
	s = strings.TrimPrefix(s, "API Error: ")
	if strings.Contains(s, "provider is not configured") {
		return "模型没有配好"
	}
	if strings.Contains(s, "sdk.mjs") || strings.Contains(s, "throw new") || len(s) > 160 {
		return "这次没有完成"
	}
	if s == "" {
		return "这次没有完成"
	}
	return s
}

func (m *Manager) turnFor(userID, message string) agent.Turn {
	id := m.readCurrentSessionID(userID)
	dir := m.sessionDir(userID, id)
	return agent.Turn{
		Message:    message,
		SessionID:  m.claudeSessionID(dir, id),
		Resume:     sessionHasTranscript(dir),
		SessionDir: dir,
		SkillDirs:  m.skillDirs(userID),
	}
}

func (m *Manager) claudeSessionID(dir, fallback string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "claude-id"))
	id := strings.TrimSpace(string(raw))
	if err == nil && validSessionID(id) {
		return id
	}
	return fallback
}

func (m *Manager) lockUser(userID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.turns == nil {
		m.turns = map[string]*sync.Mutex{}
	}
	mu := m.turns[userID]
	if mu == nil {
		mu = &sync.Mutex{}
		m.turns[userID] = mu
	}
	return mu
}

func resumeMissing(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "resume") || strings.Contains(s, "no conversation") || strings.Contains(s, "session not found")
}

// Abort cancels the in-flight turn for a user. The runner then kills the
// container-side node process so no orphan keeps the session busy.
func (m *Manager) Abort(userID string) error {
	m.mu.Lock()
	cancel := m.cancels[userID]
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// Reclaim keeps the session file. There is no separate brain process to stop.
func (m *Manager) Reclaim(userID, reason string) error {
	return nil
}

// ResetSession starts a new session directory and points the user at it.
// Earlier sessions stay on disk under that user's sessions directory.
func (m *Manager) ResetSession(userID string) error {
	id, err := newSessionID()
	if err != nil {
		return err
	}
	dir := m.sessionDir(userID, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	pointer := m.currentSessionFile(userID)
	if err := os.MkdirAll(filepath.Dir(pointer), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(pointer, []byte(id+"\n"), 0o600); err != nil {
		return err
	}
	m.publish(userID, "brain_state", "brain", "session reset", m.Status(userID))
	return nil
}

func (m *Manager) currentSessionDir(userID string) string {
	id := m.readCurrentSessionID(userID)
	if id == "" {
		return ""
	}
	return m.sessionDir(userID, id)
}

func (m *Manager) sessionDir(userID, sessionID string) string {
	return filepath.Join(m.userBrainDir(userID), "sessions", sessionID)
}

func (m *Manager) currentSessionFile(userID string) string {
	return filepath.Join(m.userBrainDir(userID), "current-session-id")
}

func (m *Manager) userBrainDir(userID string) string {
	return filepath.Join(m.cfg.DataDir, "brain", "users", sanitizeSessionUser(userID))
}

func (m *Manager) readCurrentSessionID(userID string) string {
	raw, err := os.ReadFile(m.currentSessionFile(userID))
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(raw))
	if !validSessionID(id) {
		return ""
	}
	return id
}

func sanitizeSessionUser(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "user"
	}
	return b.String()
}

func validSessionID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, r := range id {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
				return false
			}
		}
	}
	return true
}

func newSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32], nil
}

func sessionHasTranscript(dir string) bool {
	if dir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, transcriptName))
	return err == nil && !info.IsDir() && info.Size() > 0
}

func sessionBytes(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err == nil {
			n += info.Size()
		}
		return nil
	})
	return n
}

func (m *Manager) configPath() string {
	return filepath.Join(m.cfg.DataDir, "brain", "brain-config.json")
}

func (m *Manager) resolve(userID string) BrainConfig {
	m.mu.Lock()
	fn := m.tenantOf
	m.mu.Unlock()
	var tid string
	if fn != nil && userID != "" {
		tid = fn(userID)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if tid != "" {
		if local, ok := m.tenantCfg[tid]; ok {
			return overlay(m.brainCfg, local)
		}
	}
	return m.brainCfg
}

func (m *Manager) tenantConfigPath(tenantID string) string {
	return filepath.Join(m.cfg.DataDir, "brain", "tenants", tenantID, "brain-config.json")
}

func (m *Manager) loadTenantConfigs() {
	root := filepath.Join(m.cfg.DataDir, "brain", "tenants")
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, e.Name(), "brain-config.json"))
		if err != nil {
			continue
		}
		var cfg BrainConfig
		if json.Unmarshal(raw, &cfg) == nil {
			m.tenantCfg[e.Name()] = cfg
		}
	}
}

func (m *Manager) saveTenantLocked(tenantID string) {
	path := m.tenantConfigPath(tenantID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	raw, err := json.MarshalIndent(m.tenantCfg[tenantID], "", "  ")
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err == nil {
		_ = os.Rename(tmp, path)
	}
}

func (m *Manager) loadConfig() {
	if raw, err := os.ReadFile(m.configPath()); err == nil {
		var loaded BrainConfig
		if err := json.Unmarshal(raw, &loaded); err == nil {
			m.brainCfg = loaded
		}
	}
	if v := os.Getenv("ZENO_LLM_PROVIDER"); v != "" {
		m.brainCfg.Provider = v
	}
	if v := os.Getenv("ZENO_LLM_API"); v != "" {
		m.brainCfg.API = v
	}
	if v := os.Getenv("ZENO_LLM_BASE_URL"); v != "" {
		m.brainCfg.BaseURL = v
	}
	if v := os.Getenv("ZENO_LLM_MODEL"); v != "" {
		m.brainCfg.ModelID = v
	}
}

// Shutdown has no child process to stop. Session files stay on disk.
func (m *Manager) Shutdown() {}

func (m *Manager) saveConfigLocked() {
	m.sealLocked("global", &m.brainCfg)
	_ = writeJSONFile(m.configPath(), m.brainCfg)
}

func (m *Manager) sealStored() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sealLocked("global", &m.brainCfg)
	_ = writeJSONFile(m.configPath(), m.brainCfg)
	for id, cfg := range m.tenantCfg {
		cp := cfg
		m.sealLocked(id, &cp)
		m.tenantCfg[id] = cp
		m.saveTenantLocked(id)
	}
}

func (m *Manager) sealLocked(tenantID string, cfg *BrainConfig) {
	if m.box == nil || cfg == nil {
		return
	}
	for i := range cfg.Providers {
		p := &cfg.Providers[i]
		sealed, err := m.box.Seal(tenantID, p.ID, p.APIKey)
		if err == nil {
			p.APIKey = sealed
		}
	}
	providerID := cfg.Provider
	if providerID == "" {
		providerID = "global"
	}
	sealed, err := m.box.Seal(tenantID, providerID, cfg.APIKey)
	if err == nil {
		cfg.APIKey = sealed
	}
}

// OpenProviderKey decrypts one provider key for a single upstream request.
func (m *Manager) OpenProviderKey(tenantID, providerID, sealed string) (string, error) {
	if m.box == nil {
		return "", fmt.Errorf("master key unavailable")
	}
	return m.box.Open(tenantID, providerID, sealed)
}

func (m *Manager) countSkills() int {
	entries, err := os.ReadDir(m.skillsDir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(m.skillsDir, e.Name(), "SKILL.md")); err == nil {
				n++
			}
		}
	}
	return n
}

func (m *Manager) publish(userID, typ, tool, msg string, data any) {
	if m.bus == nil {
		return
	}
	m.bus.Publish(model.Event{
		Timestamp: time.Now(),
		UserID:    userID,
		Type:      typ,
		Tool:      tool,
		Message:   msg,
		Data:      data,
	})
}

func writeJSONFile(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func setEnv(env []string, key, val string) []string {
	prefix := key + "="
	for i, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			env[i] = prefix + val
			return env
		}
	}
	return append(env, prefix+val)
}
