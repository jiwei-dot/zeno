package mcp_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/driver"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/mcp"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/scheduler"
)

func TestMCPTransparentWakeAndTools(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.Driver = "mock"
	cfg.MaxSlots = 1
	cfg.IdleSuspend = 0

	bus := events.NewBus()
	drv := driver.NewMockDriver(cfg)
	sched, err := scheduler.New(cfg, drv, bus)
	if err != nil {
		t.Fatalf("new scheduler: %v", err)
	}
	srv := mcp.NewServer(sched, drv, bus)

	// 1. tools/list
	resp := callMCP(t, srv, "alice", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
	})
	result := resp["result"].(map[string]any)
	tools := result["tools"].([]any)
	if len(tools) < 6 {
		t.Fatalf("expected >= 6 MCP tools, got %d", len(tools))
	}

	// 2. Write file in alice's sandbox (auto-wakes alice into slot 0).
	callMCP(t, srv, "alice", map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "file_write",
			"arguments": map[string]any{
				"path":    "notes.txt",
				"content": "hello from alice",
			},
		},
	})

	// 3. Call bash_exec for bob (evicts alice to snapshot, boots bob into slot 0).
	callMCP(t, srv, "bob", map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "bash_exec",
			"arguments": map[string]any{
				"cmd": "echo bob_work > bob.txt",
			},
		},
	})

	aliceSB, _ := sched.GetSandbox("alice")
	if aliceSB.State != model.StateSuspended {
		t.Fatalf("expected alice suspended when bob took slot, got %s", aliceSB.State)
	}

	// 4. Read file for alice again: must transparently restore alice and preserve notes.txt.
	readResp := callMCP(t, srv, "alice", map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "file_read",
			"arguments": map[string]any{"path": "notes.txt"},
		},
	})
	content := readResp["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if content != "hello from alice" {
		t.Fatalf("expected alice file preserved after suspend/restore, got %q", content)
	}

	// 5. Screenshot tool returns compressed JPEG image block to minimize LLM payload bloat.
	shotResp := callMCP(t, srv, "alice", map[string]any{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "browser_screenshot",
			"arguments": map[string]any{},
		},
	})
	shotItems := shotResp["result"].(map[string]any)["content"].([]any)
	if len(shotItems) < 2 {
		t.Fatalf("expected text + image in screenshot response, got %d items", len(shotItems))
	}
	imgItem := shotItems[1].(map[string]any)
	if imgItem["mimeType"] != "image/jpeg" {
		t.Fatalf("expected compressed image/jpeg screenshot, got %v", imgItem["mimeType"])
	}
}

func callMCP(t *testing.T, h *mcp.Server, user string, payload map[string]any) map[string]any {
	t.Helper()
	token, err := h.Issue(user, "tenant-test")
	if err != nil {
		t.Fatalf("issue credential: %v", err)
	}
	raw, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return out
}
