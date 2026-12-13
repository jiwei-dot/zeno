package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/auth"
	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/engine"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/lease"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/sandbox"
	"github.com/jiwei/agent-sandbox/internal/store"
)

type testRuntime struct{}

func (testRuntime) Inspect(context.Context, string) (sandbox.ContainerStatus, error) {
	return sandbox.ContainerStatus{Exists: true, State: model.StateRunning, AgentPort: 18100, VNCPort: 5910}, nil
}
func (testRuntime) CreateAndStart(context.Context, string, string, string) (int, int, error) {
	return 18100, 5910, nil
}
func (testRuntime) StartExisting(context.Context, string) (int, int, error) { return 18100, 5910, nil }
func (testRuntime) Pause(context.Context, string) error                     { return nil }
func (testRuntime) Unpause(context.Context, string) error                   { return nil }
func (testRuntime) Stop(context.Context, string) error                      { return nil }
func (testRuntime) Remove(context.Context, string) error                    { return nil }
func (testRuntime) WaitReady(context.Context, string) error                 { return nil }
func (testRuntime) SyncTime(context.Context, string) error                  { return nil }
func (testRuntime) Exec(context.Context, string, model.ExecRequest) (*model.ExecResult, error) {
	return &model.ExecResult{Stdout: "ok"}, nil
}
func (testRuntime) ReadFile(context.Context, string, model.FileReadRequest) (*model.FileReadResult, error) {
	return &model.FileReadResult{}, nil
}
func (testRuntime) WriteFile(context.Context, string, model.FileWriteRequest) error { return nil }
func (testRuntime) ListFiles(context.Context, string, string) ([]model.FileEntry, error) {
	return nil, nil
}
func (testRuntime) BrowserAction(context.Context, string, model.BrowserActionRequest) (*model.BrowserActionResult, error) {
	return &model.BrowserActionResult{OK: true}, nil
}
func (testRuntime) DesktopAction(context.Context, string, model.DesktopActionRequest) (*model.DesktopActionResult, error) {
	return &model.DesktopActionResult{OK: true}, nil
}
func (testRuntime) Screenshot(context.Context, string) ([]byte, error) { return []byte("png"), nil }

type testAdapter struct{ kind model.EngineKind }

func (a testAdapter) Kind() model.EngineKind { return a.kind }
func (a testAdapter) Available() bool        { return true }
func (a testAdapter) RunTurn(_ context.Context, req engine.TurnRequest) (engine.TurnResult, error) {
	if req.Emit != nil {
		req.Emit(engine.StreamEvent{Kind: engine.EventTextDelta, Text: "done: " + req.Prompt})
	}
	return engine.TurnResult{ProviderThreadID: "pt-1", Text: "done: " + req.Prompt}, nil
}

func TestEndToEndAuthProfilesAndThreads(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "zeno.db"), filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	cfg := config.Default()
	cfg.DataDir = dir
	cfg.MaxUsers = 10

	bus := events.NewBus()
	authSvc := auth.NewService(st, nil, nil, cfg.MaxUsers)
	sbMgr := sandbox.NewManager(cfg, st, testRuntime{}, bus)
	leases := lease.NewStore()
	coord := engine.NewCoordinator(cfg, st, leases, bus, "", "", testAdapter{kind: model.EngineCodex})
	h := NewHTTPHandler(cfg, st, authSvc, sbMgr, coord, bus, nil)
	ts := httptest.NewServer(h)
	defer ts.Close()

	// 1. Register admin user (alice)
	res, err := http.Post(ts.URL+"/api/auth/register", "application/json",
		bytes.NewBufferString(`{"email":"alice@example.com","username":"alice","password":"password123"}`))
	if err != nil || res.StatusCode != http.StatusCreated {
		t.Fatalf("register alice failed: res=%v err=%v", res, err)
	}
	aliceCookie := res.Cookies()[0]
	_ = res.Body.Close()

	// 2. Register normal user (bob)
	res2, err := http.Post(ts.URL+"/api/auth/register", "application/json",
		bytes.NewBufferString(`{"email":"bob@example.com","username":"bob","password":"password123"}`))
	if err != nil || res2.StatusCode != http.StatusCreated {
		t.Fatalf("register bob failed: res=%v err=%v", res2, err)
	}
	bobCookie := res2.Cookies()[0]
	_ = res2.Body.Close()

	// 3. Admin configures a profile; response never returns raw api_key.
	reqProf, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/admin/profiles/codex-main",
		bytes.NewBufferString(`{"name":"Codex Main","engine":"codex","auth_mode":"api_key","base_url":"https://api.openai.com/v1","api_key":"sk-super-secret","model_id":"gpt-6-luna","enabled":true,"is_default":true}`))
	reqProf.AddCookie(aliceCookie)
	profResp, err := http.DefaultClient.Do(reqProf)
	if err != nil || profResp.StatusCode != http.StatusOK {
		t.Fatalf("admin upsert profile failed: resp=%v err=%v", profResp, err)
	}
	var profBody bytes.Buffer
	_, _ = profBody.ReadFrom(profResp.Body)
	_ = profResp.Body.Close()
	if bytes.Contains(profBody.Bytes(), []byte("sk-super-secret")) {
		t.Fatalf("profile response leaked api key: %s", profBody.String())
	}

	// 4. Normal user cannot call /api/admin/profiles.
	reqForbidden, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/admin/profiles", nil)
	reqForbidden.AddCookie(bobCookie)
	forbResp, err := http.DefaultClient.Do(reqForbidden)
	if err != nil || forbResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %v err=%v", forbResp, err)
	}
	_ = forbResp.Body.Close()

	// 5. Alice creates a thread and starts a turn; Bob cannot read Alice's thread.
	reqTh, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/threads", bytes.NewBufferString(`{"title":"Work"}`))
	reqTh.AddCookie(aliceCookie)
	thResp, err := http.DefaultClient.Do(reqTh)
	if err != nil || thResp.StatusCode != http.StatusCreated {
		t.Fatalf("create thread failed: %v err=%v", thResp, err)
	}
	var created struct {
		Thread model.Thread `json:"thread"`
	}
	_ = json.NewDecoder(thResp.Body).Decode(&created)
	_ = thResp.Body.Close()

	reqBobRead, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/threads/"+created.Thread.ID, nil)
	reqBobRead.AddCookie(bobCookie)
	bobReadResp, _ := http.DefaultClient.Do(reqBobRead)
	if bobReadResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 when bob accesses alice thread, got %d", bobReadResp.StatusCode)
	}
	_ = bobReadResp.Body.Close()

	reqTurn, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/threads/"+created.Thread.ID+"/turns",
		bytes.NewBufferString(`{"message":"hello cloud pc"}`))
	reqTurn.AddCookie(aliceCookie)
	turnResp, err := http.DefaultClient.Do(reqTurn)
	if err != nil || turnResp.StatusCode != http.StatusAccepted {
		t.Fatalf("start turn failed: %v err=%v", turnResp, err)
	}
	_ = turnResp.Body.Close()

	// Poll briefly for async turn completion.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		reqGet, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/threads/"+created.Thread.ID, nil)
		reqGet.AddCookie(aliceCookie)
		gr, _ := http.DefaultClient.Do(reqGet)
		var out struct {
			Items   []model.ThreadItem `json:"items"`
			Running bool               `json:"running"`
		}
		_ = json.NewDecoder(gr.Body).Decode(&out)
		_ = gr.Body.Close()
		if !out.Running && len(out.Items) == 2 && out.Items[1].Status == "completed" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out waiting for completed turn item")
}
