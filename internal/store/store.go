package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/secret"
	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

// Store persists all Zeno v2 control-plane state in a single SQLite WAL database.
type Store struct {
	db  *sql.DB
	box *secret.Box
}

// ProfileInput is used by admin endpoints to create or update an EngineProfile.
type ProfileInput struct {
	ID              string
	Name            string
	Engine          model.EngineKind
	AuthMode        model.AuthMode
	APIFormat       model.APIFormat
	BaseURL         string
	APIKey          string
	KeepExistingKey bool
	ModelID         string
	Enabled         bool
	IsDefault       bool
	SortOrder       int
}

// Open initializes the SQLite database at dbPath and loads the AES-256-GCM master key.
func Open(dbPath, masterKeyPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir db dir: %w", err)
	}
	box, err := secret.Load(masterKeyPath)
	if err != nil {
		return nil, fmt.Errorf("load master key: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite handles concurrent readers well under WAL, while serializing writers in Go avoids SQLITE_BUSY.
	db.SetMaxOpenConns(1)

	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=5000;",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("sqlite pragma %s: %w", pragma, err)
		}
	}

	s := &Store{db: db, box: box}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate sqlite: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS users (
	id TEXT PRIMARY KEY,
	email TEXT NOT NULL UNIQUE,
	username TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	role TEXT NOT NULL,
	created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS verification_codes (
	email TEXT PRIMARY KEY,
	code_hash TEXT NOT NULL,
	expires_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS web_sessions (
	token_hash TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_web_sessions_user ON web_sessions(user_id);

CREATE TABLE IF NOT EXISTS engine_profiles (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	engine TEXT NOT NULL,
	auth_mode TEXT NOT NULL,
	api_format TEXT NOT NULL DEFAULT '',
	base_url TEXT NOT NULL DEFAULT '',
	api_key_sealed TEXT NOT NULL DEFAULT '',
	model_id TEXT NOT NULL,
	enabled INTEGER NOT NULL DEFAULT 1,
	is_default INTEGER NOT NULL DEFAULT 0,
	sort_order INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sandboxes (
	user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	container_name TEXT NOT NULL,
	workspace_dir TEXT NOT NULL,
	state TEXT NOT NULL,
	last_resume_tier TEXT NOT NULL DEFAULT '',
	last_resume_ms INTEGER NOT NULL DEFAULT 0,
	last_active_at INTEGER NOT NULL,
	takeover_active INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS threads (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	title TEXT NOT NULL,
	profile_id TEXT NOT NULL DEFAULT '',
	engine TEXT NOT NULL,
	model_id TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_threads_user_updated ON threads(user_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS thread_provider_sessions (
	thread_id TEXT NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
	engine TEXT NOT NULL,
	provider_thread_id TEXT NOT NULL,
	last_synced_item_id TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (thread_id, engine)
);

CREATE TABLE IF NOT EXISTS thread_items (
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
	timeline_json TEXT NOT NULL DEFAULT '[]',
	phase TEXT NOT NULL DEFAULT '',
	attachments_json TEXT NOT NULL DEFAULT '[]',
	status TEXT NOT NULL,
	error_msg TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_thread_items_thread_seq ON thread_items(thread_id, seq ASC);
`
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}
	// Existing databases created before timeline_json need the column added.
	// Fresh databases already have it from the CREATE TABLE above; ignore the duplicate-column error.
	if _, err := s.db.Exec(`ALTER TABLE thread_items ADD COLUMN timeline_json TEXT NOT NULL DEFAULT '[]'`); err != nil && !duplicateColumn(err) {
		return err
	}
	if _, err := s.db.Exec(`ALTER TABLE thread_items ADD COLUMN phase TEXT NOT NULL DEFAULT ''`); err != nil && !duplicateColumn(err) {
		return err
	}
	return nil
}

func duplicateColumn(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "duplicate column")
}

// --- Users & Auth ---

func (s *Store) CountUsers() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

func (s *Store) CreateUser(u model.User, passwordHash string) error {
	_, err := s.db.Exec(
		`INSERT INTO users (id, email, username, password_hash, role, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		u.ID, strings.ToLower(u.Email), strings.ToLower(u.Username), passwordHash, u.Role, u.CreatedAt.UnixMilli(),
	)
	return err
}

func (s *Store) GetUserByEmail(email string) (model.User, string, error) {
	return s.scanUser(`SELECT id, email, username, password_hash, role, created_at FROM users WHERE email = ?`, strings.ToLower(strings.TrimSpace(email)))
}

func (s *Store) GetUserByUsername(username string) (model.User, string, error) {
	return s.scanUser(`SELECT id, email, username, password_hash, role, created_at FROM users WHERE username = ?`, strings.ToLower(strings.TrimSpace(username)))
}

func (s *Store) GetUserByID(id string) (model.User, error) {
	u, _, err := s.scanUser(`SELECT id, email, username, password_hash, role, created_at FROM users WHERE id = ?`, id)
	return u, err
}

func (s *Store) scanUser(query, arg string) (model.User, string, error) {
	var u model.User
	var hash string
	var createdMs int64
	err := s.db.QueryRow(query, arg).Scan(&u.ID, &u.Email, &u.Username, &hash, &u.Role, &createdMs)
	if errors.Is(err, sql.ErrNoRows) {
		return model.User{}, "", ErrNotFound
	}
	if err != nil {
		return model.User{}, "", err
	}
	u.CreatedAt = time.UnixMilli(createdMs)
	return u, hash, nil
}

func (s *Store) ListUsers() ([]model.User, error) {
	rows, err := s.db.Query(`SELECT id, email, username, role, created_at FROM users ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.User
	for rows.Next() {
		var u model.User
		var createdMs int64
		if err := rows.Scan(&u.ID, &u.Email, &u.Username, &u.Role, &createdMs); err != nil {
			return nil, err
		}
		u.CreatedAt = time.UnixMilli(createdMs)
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) SaveVerificationCode(email, codeHash string, expiresAt time.Time) error {
	now := time.Now().UnixMilli()
	_, err := s.db.Exec(
		`INSERT INTO verification_codes (email, code_hash, expires_at, created_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(email) DO UPDATE SET code_hash=excluded.code_hash, expires_at=excluded.expires_at, created_at=excluded.created_at`,
		strings.ToLower(strings.TrimSpace(email)), codeHash, expiresAt.UnixMilli(), now,
	)
	return err
}

func (s *Store) VerifyAndConsumeCode(email, codeHash string, now time.Time) (bool, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var stored string
	var expiresMs int64
	err := s.db.QueryRow(`SELECT code_hash, expires_at FROM verification_codes WHERE email = ?`, email).Scan(&stored, &expiresMs)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if now.UnixMilli() > expiresMs || stored != codeHash {
		return false, nil
	}
	_, _ = s.db.Exec(`DELETE FROM verification_codes WHERE email = ?`, email)
	return true, nil
}

func (s *Store) CreateWebSession(tokenHash, userID string, expiresAt time.Time) error {
	_, err := s.db.Exec(
		`INSERT INTO web_sessions (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		tokenHash, userID, expiresAt.UnixMilli(), time.Now().UnixMilli(),
	)
	return err
}

func (s *Store) GetUserBySessionHash(tokenHash string, now time.Time) (model.User, error) {
	var u model.User
	var expiresMs, createdMs int64
	err := s.db.QueryRow(
		`SELECT u.id, u.email, u.username, u.role, u.created_at, ws.expires_at
		 FROM web_sessions ws JOIN users u ON u.id = ws.user_id
		 WHERE ws.token_hash = ?`,
		tokenHash,
	).Scan(&u.ID, &u.Email, &u.Username, &u.Role, &createdMs, &expiresMs)
	if errors.Is(err, sql.ErrNoRows) {
		return model.User{}, ErrNotFound
	}
	if err != nil {
		return model.User{}, err
	}
	if now.UnixMilli() > expiresMs {
		_, _ = s.db.Exec(`DELETE FROM web_sessions WHERE token_hash = ?`, tokenHash)
		return model.User{}, ErrNotFound
	}
	u.CreatedAt = time.UnixMilli(createdMs)
	return u, nil
}

func (s *Store) DeleteWebSession(tokenHash string) error {
	_, err := s.db.Exec(`DELETE FROM web_sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// --- Engine Profiles ---

func (s *Store) SeedDefaultProfiles() error {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM engine_profiles`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	defaults := []ProfileInput{
		{
			ID:        "codex-default",
			Name:      "Codex (Host Login)",
			Engine:    model.EngineCodex,
			AuthMode:  model.AuthModeHostLogin,
			ModelID:   "gpt-6-luna",
			Enabled:   true,
			IsDefault: true,
			SortOrder: 10,
		},
		{
			ID:        "antigravity-default",
			Name:      "Antigravity (Host Login)",
			Engine:    model.EngineAntigravity,
			AuthMode:  model.AuthModeHostLogin,
			ModelID:   "gemini-4-neon-high",
			Enabled:   true,
			IsDefault: false,
			SortOrder: 20,
		},
		{
			ID:        "grok-default",
			Name:      "Grok (Host Login)",
			Engine:    model.EngineGrok,
			AuthMode:  model.AuthModeHostLogin,
			ModelID:   "grok-4.7",
			Enabled:   true,
			IsDefault: false,
			SortOrder: 25,
		},
		{
			ID:        "claude-deepseek",
			Name:      "Claude SDK + DeepSeek (API Key)",
			Engine:    model.EngineClaude,
			AuthMode:  model.AuthModeAPIKey,
			APIFormat: model.APIFormatAnthropic,
			BaseURL:   "https://api.deepseek.com/anthropic",
			ModelID:   "deepseek-chat",
			Enabled:   false,
			IsDefault: false,
			SortOrder: 30,
		},
	}
	for _, p := range defaults {
		if err := s.UpsertProfile(p); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) UpsertProfile(in ProfileInput) error {
	if strings.TrimSpace(in.ID) == "" {
		return fmt.Errorf("profile id required")
	}
	if strings.TrimSpace(in.Name) == "" {
		in.Name = in.ID
	}
	if strings.TrimSpace(in.ModelID) == "" {
		return fmt.Errorf("model_id required")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	sealed := ""
	if in.KeepExistingKey && in.APIKey == "" {
		_ = tx.QueryRow(`SELECT api_key_sealed FROM engine_profiles WHERE id = ?`, in.ID).Scan(&sealed)
	} else if in.APIKey != "" {
		sealed, err = s.box.Seal("platform", in.ID, in.APIKey)
		if err != nil {
			return fmt.Errorf("seal api key: %w", err)
		}
	}

	if in.IsDefault {
		if _, err := tx.Exec(`UPDATE engine_profiles SET is_default = 0`); err != nil {
			return err
		}
	}

	enabledInt := 0
	if in.Enabled {
		enabledInt = 1
	}
	defaultInt := 0
	if in.IsDefault {
		defaultInt = 1
	}

	_, err = tx.Exec(
		`INSERT INTO engine_profiles (id, name, engine, auth_mode, api_format, base_url, api_key_sealed, model_id, enabled, is_default, sort_order, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   name=excluded.name,
		   engine=excluded.engine,
		   auth_mode=excluded.auth_mode,
		   api_format=excluded.api_format,
		   base_url=excluded.base_url,
		   api_key_sealed=excluded.api_key_sealed,
		   model_id=excluded.model_id,
		   enabled=excluded.enabled,
		   is_default=excluded.is_default,
		   sort_order=excluded.sort_order,
		   updated_at=excluded.updated_at`,
		in.ID, in.Name, string(in.Engine), string(in.AuthMode), string(in.APIFormat), strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"),
		sealed, in.ModelID, enabledInt, defaultInt, in.SortOrder, time.Now().UnixMilli(),
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListProfiles(enabledOnly bool) ([]model.EngineProfile, error) {
	q := `SELECT id, name, engine, auth_mode, api_format, base_url, api_key_sealed, model_id, enabled, is_default, sort_order, updated_at
	      FROM engine_profiles`
	if enabledOnly {
		q += ` WHERE enabled = 1`
	}
	q += ` ORDER BY is_default DESC, sort_order ASC, name ASC`

	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.EngineProfile
	for rows.Next() {
		p, _, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) GetProfile(id string) (model.EngineProfile, error) {
	row := s.db.QueryRow(
		`SELECT id, name, engine, auth_mode, api_format, base_url, api_key_sealed, model_id, enabled, is_default, sort_order, updated_at
		 FROM engine_profiles WHERE id = ?`, id,
	)
	p, _, err := scanProfile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.EngineProfile{}, ErrNotFound
	}
	return p, err
}

// ResolveProfileSecret decrypts the profile's API key for a single outbound request.
func (s *Store) ResolveProfileSecret(id string) (model.EngineProfile, string, error) {
	row := s.db.QueryRow(
		`SELECT id, name, engine, auth_mode, api_format, base_url, api_key_sealed, model_id, enabled, is_default, sort_order, updated_at
		 FROM engine_profiles WHERE id = ?`, id,
	)
	p, sealed, err := scanProfile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.EngineProfile{}, "", ErrNotFound
	}
	if err != nil {
		return model.EngineProfile{}, "", err
	}
	if sealed == "" {
		return p, "", nil
	}
	plain, err := s.box.Open("platform", p.ID, sealed)
	if err != nil {
		return model.EngineProfile{}, "", fmt.Errorf("open api key: %w", err)
	}
	return p, plain, nil
}

func (s *Store) DeleteProfile(id string) error {
	res, err := s.db.Exec(`DELETE FROM engine_profiles WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProfile(r rowScanner) (model.EngineProfile, string, error) {
	var p model.EngineProfile
	var engine, authMode, apiFormat, sealed string
	var enabledInt, defaultInt int
	var updatedMs int64
	err := r.Scan(
		&p.ID, &p.Name, &engine, &authMode, &apiFormat, &p.BaseURL, &sealed, &p.ModelID,
		&enabledInt, &defaultInt, &p.SortOrder, &updatedMs,
	)
	if err != nil {
		return model.EngineProfile{}, "", err
	}
	p.Engine = model.EngineKind(engine)
	p.AuthMode = model.AuthMode(authMode)
	p.APIFormat = model.APIFormat(apiFormat)
	p.APIKeySet = sealed != ""
	p.Enabled = enabledInt != 0
	p.IsDefault = defaultInt != 0
	p.UpdatedAt = time.UnixMilli(updatedMs)
	return p, sealed, nil
}

// --- Sandboxes ---

func (s *Store) GetSandbox(userID string) (model.Sandbox, error) {
	var sb model.Sandbox
	var state string
	var lastActiveMs int64
	var takeoverInt int
	err := s.db.QueryRow(
		`SELECT user_id, container_name, workspace_dir, state, last_resume_tier, last_resume_ms, last_active_at, takeover_active, last_error
		 FROM sandboxes WHERE user_id = ?`, userID,
	).Scan(
		&sb.UserID, &sb.ContainerName, &sb.WorkspaceDir, &state,
		&sb.LastResumeTier, &sb.LastResumeMs, &lastActiveMs, &takeoverInt, &sb.LastError,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Sandbox{}, ErrNotFound
	}
	if err != nil {
		return model.Sandbox{}, err
	}
	sb.State = model.SandboxState(state)
	sb.LastActiveAt = time.UnixMilli(lastActiveMs)
	sb.TakeoverActive = takeoverInt != 0
	return sb, nil
}

func (s *Store) UpsertSandbox(sb model.Sandbox) error {
	takeoverInt := 0
	if sb.TakeoverActive {
		takeoverInt = 1
	}
	_, err := s.db.Exec(
		`INSERT INTO sandboxes (user_id, container_name, workspace_dir, state, last_resume_tier, last_resume_ms, last_active_at, takeover_active, last_error)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(user_id) DO UPDATE SET
		   container_name=excluded.container_name,
		   workspace_dir=excluded.workspace_dir,
		   state=excluded.state,
		   last_resume_tier=excluded.last_resume_tier,
		   last_resume_ms=excluded.last_resume_ms,
		   last_active_at=excluded.last_active_at,
		   takeover_active=excluded.takeover_active,
		   last_error=excluded.last_error`,
		sb.UserID, sb.ContainerName, sb.WorkspaceDir, string(sb.State),
		sb.LastResumeTier, sb.LastResumeMs, sb.LastActiveAt.UnixMilli(), takeoverInt, sb.LastError,
	)
	return err
}

// --- Threads & Items ---

func (s *Store) CreateThread(t model.Thread) error {
	_, err := s.db.Exec(
		`INSERT INTO threads (id, user_id, title, profile_id, engine, model_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.UserID, t.Title, t.ProfileID, string(t.Engine), t.ModelID, t.CreatedAt.UnixMilli(), t.UpdatedAt.UnixMilli(),
	)
	return err
}

func (s *Store) ListThreads(userID string) ([]model.Thread, error) {
	rows, err := s.db.Query(
		`SELECT id, user_id, title, profile_id, engine, model_id, created_at, updated_at
		 FROM threads WHERE user_id = ? ORDER BY updated_at DESC`, userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Thread
	for rows.Next() {
		t, err := scanThread(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) GetThread(userID, threadID string) (model.Thread, error) {
	row := s.db.QueryRow(
		`SELECT id, user_id, title, profile_id, engine, model_id, created_at, updated_at
		 FROM threads WHERE id = ? AND user_id = ?`, threadID, userID,
	)
	t, err := scanThread(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Thread{}, ErrNotFound
	}
	return t, err
}

func (s *Store) UpdateThread(userID, threadID, title, profileID string, engine model.EngineKind, modelID string) error {
	res, err := s.db.Exec(
		`UPDATE threads SET title = ?, profile_id = ?, engine = ?, model_id = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
		title, profileID, string(engine), modelID, time.Now().UnixMilli(), threadID, userID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) TouchThread(threadID string) error {
	_, err := s.db.Exec(`UPDATE threads SET updated_at = ? WHERE id = ?`, time.Now().UnixMilli(), threadID)
	return err
}

func (s *Store) DeleteThread(userID, threadID string) error {
	res, err := s.db.Exec(`DELETE FROM threads WHERE id = ? AND user_id = ?`, threadID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func scanThread(r rowScanner) (model.Thread, error) {
	var t model.Thread
	var engine string
	var createdMs, updatedMs int64
	err := r.Scan(&t.ID, &t.UserID, &t.Title, &t.ProfileID, &engine, &t.ModelID, &createdMs, &updatedMs)
	if err != nil {
		return model.Thread{}, err
	}
	t.Engine = model.EngineKind(engine)
	t.CreatedAt = time.UnixMilli(createdMs)
	t.UpdatedAt = time.UnixMilli(updatedMs)
	return t, nil
}

func (s *Store) GetProviderSession(threadID string, engine model.EngineKind) (providerThreadID string, lastSyncedItemID string, err error) {
	err = s.db.QueryRow(
		`SELECT provider_thread_id, last_synced_item_id FROM thread_provider_sessions WHERE thread_id = ? AND engine = ?`,
		threadID, string(engine),
	).Scan(&providerThreadID, &lastSyncedItemID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return providerThreadID, lastSyncedItemID, err
}

func (s *Store) SetProviderSession(threadID string, engine model.EngineKind, providerThreadID, lastSyncedItemID string) error {
	_, err := s.db.Exec(
		`INSERT INTO thread_provider_sessions (thread_id, engine, provider_thread_id, last_synced_item_id, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(thread_id, engine) DO UPDATE SET
		   provider_thread_id=excluded.provider_thread_id,
		   last_synced_item_id=excluded.last_synced_item_id,
		   updated_at=excluded.updated_at`,
		threadID, string(engine), providerThreadID, lastSyncedItemID, time.Now().UnixMilli(),
	)
	return err
}

func (s *Store) UpsertThreadItem(item model.ThreadItem) error {
	stepsJSON, err := json.Marshal(item.Steps)
	if err != nil || len(item.Steps) == 0 {
		stepsJSON = []byte("[]")
	}
	timelineJSON, err := json.Marshal(item.Timeline)
	if err != nil || len(item.Timeline) == 0 {
		timelineJSON = []byte("[]")
	}
	attJSON, err := json.Marshal(item.Attachments)
	if err != nil || len(item.Attachments) == 0 {
		attJSON = []byte("[]")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	err = tx.QueryRow(`SELECT 1 FROM thread_items WHERE id = ?`, item.ID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		var maxSeq int
		_ = tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM thread_items WHERE thread_id = ?`, item.ThreadID).Scan(&maxSeq)
		_, err = tx.Exec(
			`INSERT INTO thread_items (id, thread_id, seq, turn_id, role, engine, model_id, text, thinking, steps_json, timeline_json, phase, attachments_json, status, error_msg, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			item.ID, item.ThreadID, maxSeq+1, item.TurnID, item.Role, string(item.Engine), item.ModelID,
			item.Text, item.Thinking, string(stepsJSON), string(timelineJSON), item.Phase, string(attJSON), item.Status, item.Error,
			item.CreatedAt.UnixMilli(), item.UpdatedAt.UnixMilli(),
		)
	} else if err == nil {
		_, err = tx.Exec(
			`UPDATE thread_items SET text = ?, thinking = ?, steps_json = ?, timeline_json = ?, phase = ?, attachments_json = ?, status = ?, error_msg = ?, updated_at = ? WHERE id = ?`,
			item.Text, item.Thinking, string(stepsJSON), string(timelineJSON), item.Phase, string(attJSON), item.Status, item.Error, item.UpdatedAt.UnixMilli(), item.ID,
		)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE threads SET updated_at = ? WHERE id = ?`, item.UpdatedAt.UnixMilli(), item.ThreadID); err != nil {
		return err
	}
	return tx.Commit()
}

const threadItemCols = `id, thread_id, turn_id, role, engine, model_id, text, thinking, steps_json, attachments_json, timeline_json, phase, status, error_msg, created_at, updated_at`

func (s *Store) ListThreadItems(threadID string) ([]model.ThreadItem, error) {
	rows, err := s.db.Query(
		`SELECT `+threadItemCols+` FROM thread_items WHERE thread_id = ? ORDER BY seq ASC`, threadID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanThreadItems(rows)
}

func (s *Store) ListItemsSince(threadID, afterItemID string) ([]model.ThreadItem, error) {
	if afterItemID == "" {
		return s.ListThreadItems(threadID)
	}
	var seq int
	err := s.db.QueryRow(`SELECT seq FROM thread_items WHERE id = ? AND thread_id = ?`, afterItemID, threadID).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return s.ListThreadItems(threadID)
	}
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(
		`SELECT `+threadItemCols+` FROM thread_items WHERE thread_id = ? AND seq > ? ORDER BY seq ASC`, threadID, seq,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanThreadItems(rows)
}

func scanThreadItems(rows *sql.Rows) ([]model.ThreadItem, error) {
	var out []model.ThreadItem
	for rows.Next() {
		var it model.ThreadItem
		var engine, stepsRaw, attRaw, timelineRaw string
		var createdMs, updatedMs int64
		if err := rows.Scan(
			&it.ID, &it.ThreadID, &it.TurnID, &it.Role, &engine, &it.ModelID,
			&it.Text, &it.Thinking, &stepsRaw, &attRaw, &timelineRaw, &it.Phase, &it.Status, &it.Error, &createdMs, &updatedMs,
		); err != nil {
			return nil, err
		}
		it.Engine = model.EngineKind(engine)
		it.CreatedAt = time.UnixMilli(createdMs)
		it.UpdatedAt = time.UnixMilli(updatedMs)
		_ = json.Unmarshal([]byte(stepsRaw), &it.Steps)
		_ = json.Unmarshal([]byte(attRaw), &it.Attachments)
		if timelineRaw != "" {
			_ = json.Unmarshal([]byte(timelineRaw), &it.Timeline)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// RecoverInterruptedTurns marks any leftover 'running' assistant items from an unexpected
// crash or power loss as 'stopped' so the UI never displays a stuck spinner on restart.
func (s *Store) RecoverInterruptedTurns() (int64, error) {
	res, err := s.db.Exec(
		`UPDATE thread_items SET status = 'stopped', error_msg = CASE WHEN error_msg = '' THEN 'interrupted by server restart' ELSE error_msg END, updated_at = ? WHERE status = 'running'`,
		time.Now().UnixMilli(),
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
