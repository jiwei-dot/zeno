package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/auth"
	"github.com/jiwei/agent-sandbox/internal/brain"
	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/driver"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/mcp"
	"github.com/jiwei/agent-sandbox/internal/scheduler"
	"github.com/jiwei/agent-sandbox/internal/server"
)

func TestDirectEmailAuthWithoutMailerAndSandboxIsolation(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.Driver = "mock"
	cfg.MaxSlots = 2

	bus := events.NewBus()
	drv := driver.NewMockDriver(cfg)
	sched, err := scheduler.New(cfg, drv, bus)
	if err != nil {
		t.Fatalf("scheduler: %v", err)
	}
	if snap := sched.Snapshot(); len(snap.Sandboxes) != 0 {
		t.Fatalf("expected 0 preset demo sandboxes, got %d", len(snap.Sandboxes))
	}

	brainMgr, err := brain.NewManager(cfg, bus, t.TempDir())
	if err != nil {
		t.Fatalf("brain manager: %v", err)
	}
	authStore, err := auth.NewStore(cfg.DataDir)
	if err != nil {
		t.Fatalf("auth store: %v", err)
	}

	mcpSrv := mcp.NewServer(sched, drv, bus)
	h := server.NewHTTPServer(sched, drv, bus, mcpSrv, brainMgr, authStore, nil)
	ts := httptest.NewServer(h)
	defer ts.Close()

	// 1. /api/auth/me reports email_verification_required=false and /api/cluster requires auth.
	meResp, err := http.Get(ts.URL + "/api/auth/me")
	if err != nil {
		t.Fatalf("get me: %v", err)
	}
	var mePayload struct {
		Authenticated             bool `json:"authenticated"`
		EmailVerificationRequired bool `json:"email_verification_required"`
	}
	_ = json.NewDecoder(meResp.Body).Decode(&mePayload)
	meResp.Body.Close()
	if mePayload.Authenticated || mePayload.EmailVerificationRequired {
		t.Fatalf("unexpected me payload: %+v", mePayload)
	}

	resp, _ := http.Get(ts.URL + "/api/cluster")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", resp.StatusCode)
	}

	// send-code must refuse (503) and never leak preview codes when unconfigured.
	codeReq, _ := json.Marshal(map[string]string{"email": "neo@zeno.app"})
	scResp, _ := http.Post(ts.URL+"/api/auth/send-code", "application/json", bytes.NewReader(codeReq))
	scResp.Body.Close()
	if scResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when mailer unconfigured, got %d", scResp.StatusCode)
	}

	// 2. Direct email+password registration succeeds cleanly without OTP when mailer unconfigured.
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	regBody, _ := json.Marshal(map[string]string{
		"email":        "neo@zeno.app",
		"display_name": "Neo Anderson",
		"password":     "matrix2026",
	})
	regResp, err := client.Post(ts.URL+"/api/auth/register", "application/json", bytes.NewReader(regBody))
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	var regOut struct {
		User struct {
			ID    string `json:"id"`
			Email string `json:"email"`
		} `json:"user"`
	}
	_ = json.NewDecoder(regResp.Body).Decode(&regOut)
	regResp.Body.Close()
	if regResp.StatusCode != http.StatusCreated || !strings.HasPrefix(regOut.User.ID, "u_") || regOut.User.Email != "neo@zeno.app" {
		t.Fatalf("unexpected register output: status=%d out=%+v", regResp.StatusCode, regOut)
	}

	// 3. Authenticated cluster endpoint works and returns only neo's opaque sandbox ID.
	cResp, _ := client.Get(ts.URL + "/api/cluster")
	var snap struct {
		Sandboxes []struct {
			UserID string `json:"user_id"`
		} `json:"sandboxes"`
	}
	_ = json.NewDecoder(cResp.Body).Decode(&snap)
	cResp.Body.Close()
	if cResp.StatusCode != http.StatusOK || len(snap.Sandboxes) != 1 || snap.Sandboxes[0].UserID != regOut.User.ID {
		t.Fatalf("unexpected cluster payload: status=%d snap=%+v", cResp.StatusCode, snap)
	}

	// 4. Cross-user sandbox/brain access must be 403 Forbidden.
	forbResp, _ := client.Get(ts.URL + "/api/brain/u_other000000/status")
	forbResp.Body.Close()
	if forbResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-user access, got %d", forbResp.StatusCode)
	}

	// 4b. Workspace file download works for self, rejects traversal and cross-user access.
	wsFile := filepath.Join(cfg.DataDir, "workspaces", regOut.User.ID, "report.md")
	if err := os.MkdirAll(filepath.Dir(wsFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wsFile, []byte("# Hello Zeno\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dlResp, err := client.Get(ts.URL + "/api/sandboxes/" + regOut.User.ID + "/download?path=/workspace/report.md")
	if err != nil {
		t.Fatal(err)
	}
	dlBytes, _ := io.ReadAll(dlResp.Body)
	dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK || string(dlBytes) != "# Hello Zeno\n" {
		t.Fatalf("unexpected download: status=%d body=%q", dlResp.StatusCode, string(dlBytes))
	}
	if !strings.Contains(dlResp.Header.Get("Content-Disposition"), "report.md") {
		t.Fatalf("missing attachment header: %q", dlResp.Header.Get("Content-Disposition"))
	}
	travResp, _ := client.Get(ts.URL + "/api/sandboxes/" + regOut.User.ID + "/download?path=/etc/passwd")
	travResp.Body.Close()
	if travResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for outside-workspace download, got %d", travResp.StatusCode)
	}

	// 5. Logout revokes access and email login restores it.
	outResp, _ := client.Post(ts.URL+"/api/auth/logout", "application/json", nil)
	outResp.Body.Close()

	afterOut, _ := client.Get(ts.URL + "/api/cluster")
	afterOut.Body.Close()
	if afterOut.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", afterOut.StatusCode)
	}

	loginBody, _ := json.Marshal(map[string]string{
		"email":    "neo@zeno.app",
		"password": "matrix2026",
	})
	loginResp, _ := client.Post(ts.URL+"/api/auth/login", "application/json", bytes.NewReader(loginBody))
	loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on email login, got %d", loginResp.StatusCode)
	}
}

func TestEmailVerificationEnforcedWhenMailerConfigured(t *testing.T) {
	var deliveredCode string
	resendMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		m := regexp.MustCompile(`\d{6}`).FindString(body.Text)
		deliveredCode = m
		w.WriteHeader(http.StatusOK)
	}))
	defer resendMock.Close()

	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.Driver = "mock"
	bus := events.NewBus()
	drv := driver.NewMockDriver(cfg)
	sched, _ := scheduler.New(cfg, drv, bus)
	brainMgr, _ := brain.NewManager(cfg, bus, t.TempDir())
	authStore, _ := auth.NewStore(cfg.DataDir)
	mailer := auth.NewMailer(auth.MailConfig{
		ResendAPIKey: "re_test_123",
		ResendURL:    resendMock.URL,
		From:         "Zeno <noreply@zeno.app>",
	})
	h := server.NewHTTPServer(sched, drv, bus, mcp.NewServer(sched, drv, bus), brainMgr, authStore, mailer)
	ts := httptest.NewServer(h)
	defer ts.Close()

	// 1. Send code succeeds without returning dev_code in HTTP response.
	codeReq, _ := json.Marshal(map[string]string{"email": "trinity@zeno.app"})
	scResp, err := http.Post(ts.URL+"/api/auth/send-code", "application/json", bytes.NewReader(codeReq))
	if err != nil {
		t.Fatalf("send-code: %v", err)
	}
	var scOut map[string]any
	_ = json.NewDecoder(scResp.Body).Decode(&scOut)
	scResp.Body.Close()
	if scResp.StatusCode != http.StatusOK || scOut["dev_code"] != nil {
		t.Fatalf("expected 200 and no dev_code leak, got status=%d body=%+v", scResp.StatusCode, scOut)
	}
	if len(deliveredCode) != 6 {
		t.Fatalf("expected 6-digit code delivered to mail provider, got %q", deliveredCode)
	}

	// 2. Register without code must fail (400).
	badReg, _ := json.Marshal(map[string]string{
		"email":    "trinity@zeno.app",
		"password": "password123",
	})
	badResp, _ := http.Post(ts.URL+"/api/auth/register", "application/json", bytes.NewReader(badReg))
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when omitting code with mailer enabled, got %d", badResp.StatusCode)
	}

	// 3. Register with real delivered code succeeds (201).
	goodReg, _ := json.Marshal(map[string]string{
		"email":    "trinity@zeno.app",
		"code":     deliveredCode,
		"password": "password123",
	})
	goodResp, _ := http.Post(ts.URL+"/api/auth/register", "application/json", bytes.NewReader(goodReg))
	goodResp.Body.Close()
	if goodResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on valid code registration, got %d", goodResp.StatusCode)
	}
}

func TestProductionHealthHeadersRoleGatingAndRateLimit(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.Driver = "mock"
	cfg.MaxSlots = 2

	bus := events.NewBus()
	drv := driver.NewMockDriver(cfg)
	sched, err := scheduler.New(cfg, drv, bus)
	if err != nil {
		t.Fatalf("scheduler: %v", err)
	}
	brainMgr, err := brain.NewManager(cfg, bus, t.TempDir())
	if err != nil {
		t.Fatalf("brain manager: %v", err)
	}
	if err := brainMgr.UpdateConfig(brain.BrainConfig{
		Provider: "custom-openai",
		API:      "openai-completions",
		BaseURL:  "https://secret-upstream.example/v1",
		APIKey:   "sk-super-secret",
		ModelID:  "deepseek-chat",
	}); err != nil {
		t.Fatalf("seed brain config: %v", err)
	}
	authStore, err := auth.NewStore(cfg.DataDir)
	if err != nil {
		t.Fatalf("auth store: %v", err)
	}
	h := server.NewHTTPServer(sched, drv, bus, mcp.NewServer(sched, drv, bus), brainMgr, authStore, nil)
	ts := httptest.NewServer(h)
	defer ts.Close()

	// 1. /healthz and /readyz return 200 OK with security headers.
	hzResp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	hzResp.Body.Close()
	if hzResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", hzResp.StatusCode)
	}
	if hzResp.Header.Get("X-Content-Type-Options") != "nosniff" || hzResp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing expected security headers: %+v", hzResp.Header)
	}

	rzResp, err := http.Get(ts.URL + "/readyz")
	if err != nil {
		t.Fatalf("readyz: %v", err)
	}
	rzResp.Body.Close()
	if rzResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /readyz, got %d", rzResp.StatusCode)
	}

	// 2. First user is admin; second user is non-admin.
	adminJar, _ := cookiejar.New(nil)
	adminClient := &http.Client{Jar: adminJar}
	r1, _ := json.Marshal(map[string]string{"email": "admin@zeno.app", "password": "password123"})
	resp1, _ := adminClient.Post(ts.URL+"/api/auth/register", "application/json", bytes.NewReader(r1))
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusCreated {
		t.Fatalf("register admin failed: %d", resp1.StatusCode)
	}

	userJar, _ := cookiejar.New(nil)
	userClient := &http.Client{Jar: userJar}
	r2, _ := json.Marshal(map[string]string{"email": "customer@zeno.app", "password": "password123"})
	resp2, _ := userClient.Post(ts.URL+"/api/auth/register", "application/json", bytes.NewReader(r2))
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("register customer failed: %d", resp2.StatusCode)
	}

	// Customer starts as owner of a personal tenant. Move them into the admin tenant as a member
	// so they must not see or edit model credentials.
	addBody, _ := json.Marshal(map[string]string{"email": "customer@zeno.app"})
	addResp, err := adminClient.Post(ts.URL+"/api/tenant/members", "application/json", bytes.NewReader(addBody))
	if err != nil {
		t.Fatalf("add member: %v", err)
	}
	addRaw, _ := io.ReadAll(addResp.Body)
	addResp.Body.Close()
	if addResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 adding tenant member, got %d %s", addResp.StatusCode, addRaw)
	}

	// Member GET /api/brain/config hides base_url & api_key and returns editable=false.
	cfgResp, _ := userClient.Get(ts.URL + "/api/brain/config")
	var nonAdminCfg map[string]any
	_ = json.NewDecoder(cfgResp.Body).Decode(&nonAdminCfg)
	cfgResp.Body.Close()
	if cfgResp.StatusCode != http.StatusOK || nonAdminCfg["editable"] != false || nonAdminCfg["base_url"] != nil || nonAdminCfg["model_id"] != "deepseek-chat" {
		t.Fatalf("unexpected non-admin brain config response: status=%d body=%+v", cfgResp.StatusCode, nonAdminCfg)
	}

	// Non-admin POST /api/brain/config must be forbidden (403).
	updBody, _ := json.Marshal(map[string]string{"model_id": "hijacked-model"})
	forbPost, _ := userClient.Post(ts.URL+"/api/brain/config", "application/json", bytes.NewReader(updBody))
	forbPost.Body.Close()
	if forbPost.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on non-admin brain config update, got %d", forbPost.StatusCode)
	}

	// Admin POST /api/brain/config succeeds (200).
	adminPost, _ := adminClient.Post(ts.URL+"/api/brain/config", "application/json", bytes.NewReader(updBody))
	adminPost.Body.Close()
	if adminPost.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on admin brain config update, got %d", adminPost.StatusCode)
	}

	// 3. Login rate limiter enforces 429 after 15 requests/min from same IP.
	loginBad, _ := json.Marshal(map[string]string{"email": "customer@zeno.app", "password": "wrong"})
	hit429 := false
	for i := 0; i < 20; i++ {
		lr, _ := http.Post(ts.URL+"/api/auth/login", "application/json", bytes.NewReader(loginBad))
		lr.Body.Close()
		if lr.StatusCode == http.StatusTooManyRequests {
			hit429 = true
			break
		}
	}
	if !hit429 {
		t.Fatalf("expected 429 rate limit on excessive login attempts")
	}
}
