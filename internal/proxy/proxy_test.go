package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/lease"
	"github.com/jiwei/agent-sandbox/internal/model"
)

func TestValidateUpstreamSSRF(t *testing.T) {
	for _, bad := range []string{
		"http://api.openai.com/v1",
		"https://127.0.0.1/v1",
		"https://localhost/v1",
		"https://169.254.169.254/latest",
		"https://10.0.0.1/v1",
	} {
		if err := ValidateUpstream(bad); err == nil {
			t.Errorf("expected ValidateUpstream(%q) to reject", bad)
		}
	}
	if err := ValidateUpstream("https://api.deepseek.com/anthropic"); err != nil {
		t.Fatalf("unexpected rejection: %v", err)
	}
}

func TestProxyInjectsKeyAndTranslates(t *testing.T) {
	var gotAuth string
	var gotModel string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","model":"gpt-4o","choices":[{"message":{"content":"hello from upstream"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`))
	}))
	defer upstream.Close()

	leases := lease.NewStore()
	tok, err := leases.Issue(lease.Identity{UserID: "u1", ThreadID: "t1", ProfileID: "p1"})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	p := NewProxyWithResolver(leases, func(lease.Identity) (Upstream, error) {
		return Upstream{
			ProfileID: "p1",
			BaseURL:   upstream.URL + "/v1",
			APIKey:    "sk-real-upstream-secret",
			ModelID:   "gpt-4o",
			Format:    model.APIFormatOpenAI,
		}, nil
	})
	p.AllowInsecureHTTP = true

	// 1. Missing token rejected
	rec0 := httptest.NewRecorder()
	p.ServeHTTP(rec0, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{}`)))
	if rec0.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec0.Code)
	}

	// 2. Anthropic -> OpenAI translation
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", tok)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if gotAuth != "Bearer sk-real-upstream-secret" || gotModel != "gpt-4o" {
		t.Fatalf("unexpected upstream call: auth=%q model=%q", gotAuth, gotModel)
	}
	if !strings.Contains(rec.Body.String(), "hello from upstream") {
		t.Fatalf("unexpected response body: %s", rec.Body.String())
	}

	// 3. OpenAI passthrough (used by Codex in api_key mode)
	gotAuth, gotModel = "", ""
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"messages":[{"role":"user","content":"hi"}]}`))
	req2.Header.Set("Authorization", "Bearer "+tok)
	rec2 := httptest.NewRecorder()
	p.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || gotAuth != "Bearer sk-real-upstream-secret" || gotModel != "gpt-4o" {
		t.Fatalf("openai passthrough failed: code=%d auth=%q model=%q", rec2.Code, gotAuth, gotModel)
	}
}
