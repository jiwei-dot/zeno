package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/model"
)

func TestStoreProfilesSecretsAndThreads(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "zeno.db"), filepath.Join(dir, "keys", "master.key"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Sealed API key roundtrip and listing never exposes secret.
	err = st.UpsertProfile(ProfileInput{
		ID:        "p1",
		Name:      "DeepSeek",
		Engine:    model.EngineClaude,
		AuthMode:  model.AuthModeAPIKey,
		APIFormat: model.APIFormatAnthropic,
		BaseURL:   "https://api.deepseek.com/anthropic/",
		APIKey:    "sk-secret-123456",
		ModelID:   "deepseek-chat",
		Enabled:   true,
		IsDefault: true,
	})
	if err != nil {
		t.Fatalf("UpsertProfile: %v", err)
	}

	list, err := st.ListProfiles(false)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListProfiles: len=%d err=%v", len(list), err)
	}
	if !list[0].APIKeySet || list[0].BaseURL != "https://api.deepseek.com/anthropic" {
		t.Fatalf("unexpected profile metadata: %+v", list[0])
	}

	_, plain, err := st.ResolveProfileSecret("p1")
	if err != nil || plain != "sk-secret-123456" {
		t.Fatalf("ResolveProfileSecret: plain=%q err=%v", plain, err)
	}

	// KeepExistingKey preserves sealed secret when edited without entering a new key.
	err = st.UpsertProfile(ProfileInput{
		ID:              "p1",
		Name:            "DeepSeek Updated",
		Engine:          model.EngineClaude,
		AuthMode:        model.AuthModeAPIKey,
		APIFormat:       model.APIFormatAnthropic,
		BaseURL:         "https://api.deepseek.com/anthropic",
		KeepExistingKey: true,
		ModelID:         "deepseek-reasoner",
		Enabled:         true,
		IsDefault:       true,
	})
	if err != nil {
		t.Fatalf("UpsertProfile KeepExistingKey: %v", err)
	}
	_, plain2, err := st.ResolveProfileSecret("p1")
	if err != nil || plain2 != "sk-secret-123456" {
		t.Fatalf("expected preserved key, got %q err=%v", plain2, err)
	}

	// User + Thread + Items + Provider session + delta lookup.
	now := time.Now()
	if err := st.CreateUser(model.User{
		ID:        "u1",
		Email:     "alice@example.com",
		Username:  "alice",
		Role:      "admin",
		CreatedAt: now,
	}, "hash"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	th := model.Thread{
		ID:        "th1",
		UserID:    "u1",
		Title:     "Test Thread",
		ProfileID: "p1",
		Engine:    model.EngineClaude,
		ModelID:   "deepseek-chat",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := st.CreateThread(th); err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	it1 := model.ThreadItem{ID: "i1", ThreadID: "th1", TurnID: "t1", Role: "user", Text: "hi", Status: "completed", CreatedAt: now, UpdatedAt: now}
	it2 := model.ThreadItem{ID: "i2", ThreadID: "th1", TurnID: "t1", Role: "assistant", Engine: model.EngineClaude, Text: "hello", Status: "completed", CreatedAt: now, UpdatedAt: now}
	it3 := model.ThreadItem{ID: "i3", ThreadID: "th1", TurnID: "t2", Role: "user", Text: "switch", Status: "completed", CreatedAt: now, UpdatedAt: now}
	for _, it := range []model.ThreadItem{it1, it2, it3} {
		if err := st.UpsertThreadItem(it); err != nil {
			t.Fatalf("UpsertThreadItem: %v", err)
		}
	}

	if err := st.SetProviderSession("th1", model.EngineClaude, "claude-sess-1", "i2"); err != nil {
		t.Fatalf("SetProviderSession: %v", err)
	}
	pid, lastID, err := st.GetProviderSession("th1", model.EngineClaude)
	if err != nil || pid != "claude-sess-1" || lastID != "i2" {
		t.Fatalf("GetProviderSession: pid=%q last=%q err=%v", pid, lastID, err)
	}
	delta, err := st.ListItemsSince("th1", "i2")
	if err != nil || len(delta) != 1 || delta[0].ID != "i3" {
		t.Fatalf("ListItemsSince: got %+v err=%v", delta, err)
	}
}

func TestTimelineJSONMigrationAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "legacy.db")
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	legacy := `
CREATE TABLE users (
	id TEXT PRIMARY KEY,
	email TEXT NOT NULL UNIQUE,
	username TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	role TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE TABLE threads (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	title TEXT NOT NULL,
	profile_id TEXT NOT NULL DEFAULT '',
	engine TEXT NOT NULL,
	model_id TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE thread_items (
	id TEXT PRIMARY KEY,
	thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
	seq INTEGER NOT NULL,
	turn_id TEXT NOT NULL,
	role TEXT NOT NULL,
	engine TEXT NOT NULL DEFAULT '',
	model_id TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL DEFAULT '',
	thinking TEXT NOT NULL DEFAULT '',
	steps_json TEXT NOT NULL DEFAULT '[]',
	attachments_json TEXT NOT NULL DEFAULT '[]',
	status TEXT NOT NULL,
	error_msg TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
INSERT INTO users (id, email, username, password_hash, role, created_at) VALUES ('u1', 'a@example.com', 'alice', 'hash', 'user', 1);
INSERT INTO threads (id, user_id, title, profile_id, engine, model_id, created_at, updated_at) VALUES ('th1', 'u1', 'Legacy', '', 'claude', 'm', 1, 1);
INSERT INTO thread_items (id, thread_id, seq, turn_id, role, engine, model_id, text, thinking, steps_json, attachments_json, status, error_msg, created_at, updated_at)
VALUES ('i1', 'th1', 1, 't1', 'assistant', 'claude', 'm', 'old answer', 'old thought', '[{"id":"s1","name":"file_read","done":true}]', '[]', 'completed', '', 1, 1);
`
	if _, err := raw.Exec(legacy); err != nil {
		t.Fatalf("legacy schema: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close legacy: %v", err)
	}

	st, err := Open(dbPath, filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("Open migrated: %v", err)
	}
	items, err := st.ListThreadItems("th1")
	if err != nil {
		t.Fatalf("ListThreadItems: %v", err)
	}
	if len(items) != 1 || items[0].Text != "old answer" || items[0].Thinking != "old thought" || len(items[0].Timeline) != 0 {
		t.Fatalf("legacy row not preserved: %+v", items)
	}
	if len(items[0].Steps) != 1 || items[0].Steps[0].Name != "file_read" {
		t.Fatalf("legacy steps: %+v", items[0].Steps)
	}

	now := time.UnixMilli(50)
	updated := items[0]
	updated.Timeline = []model.TimelineBlock{
		{Kind: "thinking", Text: "plan"},
		{Kind: "tool", StepID: "s1"},
		{Kind: "text", Text: "ok"},
	}
	updated.Steps = []model.ToolStep{{ID: "s1", Name: "bash_exec", StartedAt: 10, DurationMs: 27, Done: true}}
	updated.Text = "ok"
	updated.Phase = "tool"
	updated.UpdatedAt = now
	if err := st.UpsertThreadItem(updated); err != nil {
		t.Fatalf("UpsertThreadItem: %v", err)
	}
	since, err := st.ListItemsSince("th1", "")
	if err != nil || len(since) != 1 {
		t.Fatalf("ListItemsSince: %+v err=%v", since, err)
	}
	got := since[0]
	if len(got.Timeline) != 3 || got.Timeline[0].Text != "plan" || got.Timeline[1].StepID != "s1" || got.Timeline[2].Kind != "text" {
		t.Fatalf("timeline roundtrip: %+v", got.Timeline)
	}
	if len(got.Steps) != 1 || got.Steps[0].StartedAt != 10 || got.Steps[0].DurationMs != 27 {
		t.Fatalf("step timing roundtrip: %+v", got.Steps)
	}
	if got.Phase != "tool" {
		t.Fatalf("phase roundtrip: %q", got.Phase)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(dbPath, filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	again, err := reopened.ListThreadItems("th1")
	if err != nil || len(again) != 1 || len(again[0].Timeline) != 3 || again[0].Timeline[1].StepID != "s1" || again[0].Phase != "tool" {
		t.Fatalf("timeline after idempotent migration: %+v err=%v", again, err)
	}
}
