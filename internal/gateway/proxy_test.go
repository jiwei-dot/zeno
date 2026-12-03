package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/agentcred"
)

func TestValidateUpstreamRejectsLocalTargets(t *testing.T) {
	for _, raw := range []string{
		"http://api.deepseek.com/anthropic",
		"https://127.0.0.1/v1",
		"https://10.1.2.3/v1",
		"https://localhost/v1",
	} {
		if err := ValidateUpstream(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	if err := ValidateUpstream("https://api.deepseek.com/anthropic"); err != nil {
		t.Fatalf("deepseek: %v", err)
	}
}

func TestProxyRejectsPrivateUpstreamAndHidesKey(t *testing.T) {
	creds := agentcred.New()
	token, err := creds.Issue("user-1", "tenant-1")
	if err != nil {
		t.Fatal(err)
	}
	proxy := NewProxy(creds, func(agentcred.Identity) (Upstream, error) {
		return Upstream{ProviderID: "anthropic", BaseURL: "https://127.0.0.1/anthropic", APIKey: "sk-real-key", Anthropic: true}, nil
	})
	body := `{"model":"claude","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("x-api-key", "caller-must-not-win")
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("private upstream accepted: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "sk-real-key") {
		t.Fatalf("failure body leaked the provider key: %s", rec.Body.String())
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	proxy := NewProxy(agentcred.New(), nil)
	req := httptest.NewRequest(http.MethodGet, "https://evil.example/steal", nil)
	if err := proxy.Client.CheckRedirect(req, nil); err == nil {
		t.Fatal("redirect was allowed")
	}
}

func TestOpenAIToolCallRoundTrip(t *testing.T) {
	chat := []byte(`{"id":"c1","model":"qwen-plus","choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"call_1","type":"function","function":{"name":"bash_exec","arguments":"{\"cmd\":\"ls\"}"}}]}}]}`)
	msg, err := chatToMessages(chat)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(msg, &decoded); err != nil {
		t.Fatal(err)
	}
	content := decoded["content"].([]any)
	tool := content[len(content)-1].(map[string]any)
	if tool["type"] != "tool_use" || tool["name"] != "bash_exec" {
		t.Fatalf("tool call dropped: %#v", tool)
	}
	input := tool["input"].(map[string]any)
	if input["cmd"] != "ls" {
		t.Fatalf("arguments dropped: %#v", input)
	}
}

func TestMessagesToChatPreservesToolRounds(t *testing.T) {
	body := []byte(`{
		"model":"qwen-plus",
		"max_tokens":1024,
		"system":[{"type":"text","text":"you are zeno"},{"type":"text","text":"be brief"}],
		"tools":[{"name":"bash_exec","description":"run","input_schema":{"type":"object","properties":{"cmd":{"type":"string"}}}}],
		"tool_choice":{"type":"any"},
		"messages":[
			{"role":"user","content":"list files"},
			{"role":"assistant","content":[{"type":"text","text":"checking"},{"type":"tool_use","id":"toolu_1","name":"bash_exec","input":{"cmd":"ls"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"a.txt"}]},{"type":"text","text":"now summarize"}]}
		]
	}`)
	raw, err := messagesToChat(body, "")
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	msgs := out["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("want 5 messages, got %d: %s", len(msgs), raw)
	}
	sys := msgs[0].(map[string]any)
	if sys["role"] != "system" || sys["content"] != "you are zeno\n\nbe brief" {
		t.Fatalf("system array dropped: %#v", sys)
	}
	asst := msgs[2].(map[string]any)
	if asst["content"] != "checking" {
		t.Fatalf("assistant text lost: %#v", asst)
	}
	calls := asst["tool_calls"].([]any)
	call := calls[0].(map[string]any)
	fn := call["function"].(map[string]any)
	if fn["name"] != "bash_exec" {
		t.Fatalf("tool name lost: %#v", call)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(fn["arguments"].(string)), &args); err != nil || args["cmd"] != "ls" {
		t.Fatalf("tool args lost: %#v", call)
	}
	tool := msgs[3].(map[string]any)
	if tool["role"] != "tool" || tool["tool_call_id"] != "toolu_1" || !strings.Contains(tool["content"].(string), "a.txt") {
		t.Fatalf("tool_result not mapped: %#v", tool)
	}
	if msgs[4].(map[string]any)["content"] != "now summarize" {
		t.Fatalf("follow-up text lost: %#v", msgs[4])
	}
	tools := out["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["type"] != "function" {
		t.Fatalf("tools not mapped: %#v", tools)
	}
	if out["tool_choice"] != "required" {
		t.Fatalf("tool_choice not mapped: %#v", out["tool_choice"])
	}
}

func TestMessagesToChatImageBlock(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"look"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aGVsbG8="}}]}]}`)
	raw, err := messagesToChat(body, "m")
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	msg := out["messages"].([]any)[0].(map[string]any)
	parts := msg["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("image lost: %s", raw)
	}
	img := parts[1].(map[string]any)
	if !strings.HasPrefix(img["image_url"].(map[string]any)["url"].(string), "data:image/png;base64,") {
		t.Fatalf("bad data url: %#v", img)
	}
}

func TestOpenAIStreamTranslatesTextAndTools(t *testing.T) {
	var buf bytes.Buffer
	st := &openAIToAnthropicStream{w: &buf}
	st.start("qwen-plus")
	for _, chunk := range []string{
		`{"choices":[{"delta":{"role":"assistant","content":"Hel"}}]}`,
		`{"choices":[{"delta":{"content":"lo"}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"bash_exec","arguments":"{\"cmd\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ls\"}"}}]},"finish_reason":"tool_calls"}]}`,
	} {
		st.consume([]byte(chunk))
	}
	st.finish("")
	events := parseSSE(t, buf.String())
	if len(events) < 8 || events[0]["_event"] != "message_start" || events[len(events)-1]["_event"] != "message_stop" {
		t.Fatalf("event frame lost: %v", events)
	}
	var text string
	var tool map[string]any
	var args string
	var stop any
	for _, ev := range events {
		switch ev["_event"] {
		case "content_block_delta":
			d := ev["delta"].(map[string]any)
			if d["type"] == "text_delta" {
				text += d["text"].(string)
			} else if d["type"] == "input_json_delta" {
				args += d["partial_json"].(string)
			}
		case "content_block_start":
			if b, ok := ev["content_block"].(map[string]any); ok && b["type"] == "tool_use" {
				tool = b
			}
		case "message_delta":
			stop = ev["delta"].(map[string]any)["stop_reason"]
		}
	}
	if text != "Hello" {
		t.Fatalf("streamed text = %q", text)
	}
	if tool == nil || tool["name"] != "bash_exec" || tool["id"] != "call_1" {
		t.Fatalf("tool block lost: %#v", tool)
	}
	if args != `{"cmd":"ls"}` {
		t.Fatalf("tool args = %q", args)
	}
	if stop != "tool_use" {
		t.Fatalf("stop_reason = %v", stop)
	}
}

func parseSSE(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, block := range strings.Split(strings.TrimSpace(raw), "\n\n") {
		var ev map[string]any
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "event: ") {
				ev = map[string]any{"_event": strings.TrimSpace(strings.TrimPrefix(line, "event: "))}
			} else if strings.HasPrefix(line, "data: ") {
				var payload map[string]any
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload); err != nil {
					t.Fatalf("bad data line %q: %v", line, err)
				}
				for k, v := range payload {
					ev[k] = v
				}
			}
		}
		if ev != nil {
			out = append(out, ev)
		}
	}
	return out
}
