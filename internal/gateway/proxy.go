package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jiwei/agent-sandbox/internal/agentcred"
	"github.com/jiwei/agent-sandbox/internal/redact"
)

// Upstream is one tenant's current provider, decrypted only for a single forward.
type Upstream struct {
	ProviderID string
	BaseURL    string
	APIKey     string
	ModelID    string
	Anthropic  bool
}

// Resolver loads the upstream for a credential. It must not fall back to another tenant's key.
type Resolver func(id agentcred.Identity) (Upstream, error)

// Proxy forwards Claude Agent Messages requests without accepting a caller-chosen URL or key.
type Proxy struct {
	Creds        *agentcred.Store
	Resolve      Resolver
	Client       *http.Client
	StreamClient *http.Client
}

func NewProxy(creds *agentcred.Store, resolve Resolver) *Proxy {
	redirect := func(*http.Request, []*http.Request) error {
		return fmt.Errorf("redirects are not followed")
	}
	return &Proxy{
		Creds:   creds,
		Resolve: resolve,
		Client: &http.Client{
			Timeout:       120 * time.Second,
			CheckRedirect: redirect,
		},
		// Streaming responses must not be cut by an overall request timeout.
		StreamClient: &http.Client{
			Timeout:       0,
			CheckRedirect: redirect,
		},
	}
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := bearer(r)
	id, ok := p.Creds.Lookup(token)
	if !ok {
		http.Error(w, "credential required", http.StatusUnauthorized)
		return
	}
	up, err := p.Resolve(id)
	if err != nil {
		http.Error(w, "provider is not configured", http.StatusPaymentRequired)
		return
	}
	if err := ValidateUpstream(up.BaseURL); err != nil {
		http.Error(w, "provider url rejected", http.StatusBadGateway)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	defer func() { up.APIKey = "" }()

	stream := wantsStream(body)
	if up.Anthropic {
		if stream {
			p.forwardAnthropicStream(w, r, up, body)
			return
		}
		out, status, err := p.forwardAnthropic(r.Context(), up, body)
		p.writeJSONResult(w, out, status, err)
		return
	}
	if stream {
		p.forwardOpenAIStream(w, r, up, body)
		return
	}
	out, status, err := p.forwardOpenAI(r.Context(), up, body)
	p.writeJSONResult(w, out, status, err)
}

func (p *Proxy) writeJSONResult(w http.ResponseWriter, out []byte, status int, err error) {
	if err != nil {
		http.Error(w, "upstream failed", statusOr(status, http.StatusBadGateway))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(out)
}

func statusOr(got, def int) int {
	if got != 0 {
		return got
	}
	return def
}

func wantsStream(body []byte) bool {
	var probe struct {
		Stream bool `json:"stream"`
	}
	if json.Unmarshal(body, &probe) != nil {
		return false
	}
	return probe.Stream
}

func (p *Proxy) anthropicRequest(ctx context.Context, up Upstream, body []byte) (*http.Request, error) {
	target, err := join(up.BaseURL, "/v1/messages")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("x-api-key", up.APIKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	return req, nil
}

func (p *Proxy) forwardAnthropic(ctx context.Context, up Upstream, body []byte) ([]byte, int, error) {
	req, err := p.anthropicRequest(ctx, up, body)
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	return p.do(req)
}

// forwardAnthropicStream passes SSE bytes through unchanged so the Anthropic client
// sees the vendor's native stream, including tool_use deltas.
func (p *Proxy) forwardAnthropicStream(w http.ResponseWriter, r *http.Request, up Upstream, body []byte) {
	req, err := p.anthropicRequest(r.Context(), up, body)
	if err != nil {
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	resp, err := p.StreamClient.Do(req)
	if err != nil {
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = raw
		http.Error(w, "upstream failed", resp.StatusCode)
		return
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flush(w)
	_, _ = io.Copy(&flushWriter{w: w}, resp.Body)
}

func (p *Proxy) forwardOpenAI(ctx context.Context, up Upstream, body []byte) ([]byte, int, error) {
	translated, err := messagesToChat(body, up.ModelID)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	target, err := join(up.BaseURL, "/chat/completions")
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(translated))
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+up.APIKey)
	raw, status, err := p.do(req)
	if err != nil {
		return nil, status, err
	}
	back, err := chatToMessages(raw)
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	return back, status, nil
}

// forwardOpenAIStream translates an OpenAI chat.completions SSE stream into the
// Anthropic Messages SSE event sequence the Claude client expects.
func (p *Proxy) forwardOpenAIStream(w http.ResponseWriter, r *http.Request, up Upstream, body []byte) {
	translated, err := messagesToChat(body, up.ModelID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var probe struct {
		StreamOptions map[string]any `json:"stream_options"`
	}
	_ = json.Unmarshal(translated, &probe)
	if probe.StreamOptions == nil {
		// Ask OpenAI-compatible vendors for token usage in the final chunk.
		var out map[string]any
		if json.Unmarshal(translated, &out) == nil {
			out["stream_options"] = map[string]any{"include_usage": true}
			if b, err := json.Marshal(out); err == nil {
				translated = b
			}
		}
	}
	target, err := join(up.BaseURL, "/chat/completions")
	if err != nil {
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, bytes.NewReader(translated))
	if err != nil {
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+up.APIKey)
	req.Header.Set("accept", "text/event-stream")
	resp, err := p.StreamClient.Do(req)
	if err != nil {
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		http.Error(w, "upstream failed", resp.StatusCode)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flush(w)

	tr := &openAIToAnthropicStream{w: w}
	tr.start(up.ModelID)
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, ":") || !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			tr.finish("")
			return
		}
		tr.consume([]byte(payload))
	}
	if err := sc.Err(); err != nil {
		tr.finish("error")
		return
	}
	tr.finish("")
}

func (p *Proxy) do(req *http.Request) ([]byte, int, error) {
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	return raw, resp.StatusCode, nil
}

func join(base, path string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	u.Path = strings.TrimRight(u.Path, "/") + path
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func bearer(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	if v := strings.TrimSpace(r.Header.Get("x-api-key")); v != "" {
		return v
	}
	return ""
}

// ValidateUpstream rejects any URL that could send a tenant key onto the local network.
func ValidateUpstream(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid url")
	}
	if u.Scheme != "https" {
		return fmt.Errorf("https required")
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return fmt.Errorf("loopback rejected")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsPrivate() || ip.IsUnspecified() {
			return fmt.Errorf("private address rejected")
		}
	}
	if redact.Text(raw) != raw && strings.Contains(strings.ToLower(raw), "api_key") {
		return fmt.Errorf("url contains a credential")
	}
	return nil
}

// messagesToChat converts one Anthropic Messages request into an OpenAI
// chat.completions request, preserving multi-turn tool_use / tool_result blocks.
func messagesToChat(body []byte, fallbackModel string) ([]byte, error) {
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	model, _ := in["model"].(string)
	if model == "" {
		model = fallbackModel
	}

	msgs := make([]any, 0, 8)
	if sys := systemText(in["system"]); sys != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": sys})
	}

	rawMsgs, _ := in["messages"].([]any)
	for _, item := range rawMsgs {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		role, _ := m["role"].(string)
		switch role {
		case "assistant":
			msg := map[string]any{"role": "assistant"}
			text, calls := assistantToChat(m["content"])
			if text != "" {
				msg["content"] = text
			} else if len(calls) > 0 {
				msg["content"] = nil
			} else {
				msg["content"] = ""
			}
			if len(calls) > 0 {
				msg["tool_calls"] = calls
			}
			msgs = append(msgs, msg)
		default: // user / tool (Anthropic only has user, but be tolerant)
			msgs = append(msgs, userToChat(role, m["content"])...)
		}
	}

	out := map[string]any{"model": model, "messages": msgs}
	if v, ok := in["max_tokens"].(float64); ok && v > 0 {
		out["max_tokens"] = int(v)
	}
	for _, key := range []string{"temperature", "top_p"} {
		if v, ok := in[key].(float64); ok {
			out[key] = v
		}
	}
	if stops, ok := in["stop_sequences"].([]any); ok && len(stops) > 0 {
		out["stop"] = stops
	}
	if tools := toolsToChat(in["tools"]); len(tools) > 0 {
		out["tools"] = tools
		if choice := toolChoiceToChat(in["tool_choice"]); choice != nil {
			out["tool_choice"] = choice
		}
	}
	// OpenAI-compatible providers stream by default only when asked.
	if stream, ok := in["stream"].(bool); ok && stream {
		out["stream"] = true
	}
	return json.Marshal(out)
}

func systemText(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case []any:
		var parts []string
		for _, raw := range t {
			blk, _ := raw.(map[string]any)
			if blk == nil {
				continue
			}
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		}
		return strings.TrimSpace(strings.Join(parts, "\n\n"))
	default:
		return ""
	}
}

func assistantToChat(content any) (string, []any) {
	if s, ok := content.(string); ok {
		return strings.TrimSpace(s), nil
	}
	arr, _ := content.([]any)
	var parts []string
	var calls []any
	for _, raw := range arr {
		blk, _ := raw.(map[string]any)
		if blk == nil {
			continue
		}
		switch blk["type"] {
		case "text":
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		case "tool_use":
			id, _ := blk["id"].(string)
			name, _ := blk["name"].(string)
			if name == "" {
				continue
			}
			args, err := json.Marshal(blk["input"])
			if err != nil || string(args) == "null" {
				args = []byte("{}")
			}
			calls = append(calls, map[string]any{
				"id":   id,
				"type": "function",
				"function": map[string]any{
					"name":      name,
					"arguments": string(args),
				},
			})
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n")), calls
}

func userToChat(role string, content any) []any {
	if s, ok := content.(string); ok {
		return []any{map[string]any{"role": role, "content": s}}
	}
	arr, _ := content.([]any)
	var texts []string
	var images []any
	var toolMsgs []any
	for _, raw := range arr {
		blk, _ := raw.(map[string]any)
		if blk == nil {
			continue
		}
		switch blk["type"] {
		case "text":
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				texts = append(texts, s)
			}
		case "image":
			if u := imageToDataURL(blk["source"]); u != "" {
				images = append(images, map[string]any{
					"type":      "image_url",
					"image_url": map[string]any{"url": u},
				})
			}
		case "tool_result":
			id, _ := blk["tool_use_id"].(string)
			out := blockText(blk["content"])
			if out == "" {
				out = "(no output)"
			}
			toolMsgs = append(toolMsgs, map[string]any{
				"role":         "tool",
				"tool_call_id": id,
				"content":      out,
			})
		}
	}
	if len(texts) > 0 || len(images) > 0 {
		// OpenAI requires role:"tool" messages immediately after the assistant
		// tool_calls, so the follow-up text goes after them.
		if len(images) == 0 {
			toolMsgs = append(toolMsgs, map[string]any{"role": role, "content": strings.Join(texts, "\n")})
		} else {
			var parts []any
			if text := strings.TrimSpace(strings.Join(texts, "\n")); text != "" {
				parts = append(parts, map[string]any{"type": "text", "text": text})
			}
			parts = append(parts, images...)
			toolMsgs = append(toolMsgs, map[string]any{"role": role, "content": parts})
		}
	}
	return toolMsgs
}

func imageToDataURL(source any) string {
	src, _ := source.(map[string]any)
	if src == nil {
		return ""
	}
	if u, _ := src["url"].(string); strings.HasPrefix(u, "https://") {
		return u
	}
	if strings.ToLower(fmt.Sprint(src["type"])) != "base64" {
		return ""
	}
	media, _ := src["media_type"].(string)
	data, _ := src["data"].(string)
	if media == "" || data == "" {
		return ""
	}
	if _, err := base64.StdEncoding.DecodeString(data); err != nil {
		return ""
	}
	return "data:" + media + ";base64," + data
}

func blockText(content any) string {
	if s, ok := content.(string); ok {
		return trimRunes(s, 8000)
	}
	arr, _ := content.([]any)
	var parts []string
	for _, raw := range arr {
		blk, _ := raw.(map[string]any)
		if blk == nil {
			continue
		}
		switch blk["type"] {
		case "text":
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		case "image":
			parts = append(parts, "[screenshot]")
		}
	}
	return trimRunes(strings.TrimSpace(strings.Join(parts, "\n")), 8000)
}

func trimRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

func toolsToChat(v any) []any {
	rawTools, _ := v.([]any)
	tools := make([]any, 0, len(rawTools))
	for _, item := range rawTools {
		t, _ := item.(map[string]any)
		if t == nil {
			continue
		}
		name, _ := t["name"].(string)
		if name == "" {
			continue
		}
		schema, _ := t["input_schema"].(map[string]any)
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        name,
				"description": t["description"],
				"parameters":  schema,
			},
		})
	}
	return tools
}

func toolChoiceToChat(v any) any {
	m, _ := v.(map[string]any)
	if m == nil {
		return nil
	}
	switch m["type"] {
	case "auto":
		return "auto"
	case "any":
		return "required"
	case "none":
		return "none"
	case "tool":
		if name, _ := m["name"].(string); name != "" {
			return map[string]any{"type": "function", "function": map[string]any{"name": name}}
		}
	}
	return nil
}

func chatToMessages(raw []byte) ([]byte, error) {
	var in map[string]any
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	choices, _ := in["choices"].([]any)
	var content []any
	stopReason := "end_turn"
	if len(choices) > 0 {
		ch, _ := choices[0].(map[string]any)
		msg, _ := ch["message"].(map[string]any)
		if text, _ := msg["content"].(string); text != "" {
			content = append(content, map[string]any{"type": "text", "text": text})
		}
		if calls, ok := msg["tool_calls"].([]any); ok {
			for _, item := range calls {
				c, _ := item.(map[string]any)
				fn, _ := c["function"].(map[string]any)
				var args any
				if s, _ := fn["arguments"].(string); s != "" {
					if err := json.Unmarshal([]byte(s), &args); err != nil {
						args = map[string]any{"raw": s}
					}
				}
				if args == nil {
					args = map[string]any{}
				}
				content = append(content, map[string]any{
					"type":  "tool_use",
					"id":    c["id"],
					"name":  fn["name"],
					"input": args,
				})
			}
			if len(content) > 0 {
				stopReason = "tool_use"
			}
		}
		switch fmt.Sprint(ch["finish_reason"]) {
		case "length":
			stopReason = "max_tokens"
		case "tool_calls", "function_call":
			stopReason = "tool_use"
		}
	}
	if content == nil {
		content = []any{map[string]any{"type": "text", "text": ""}}
	}
	usage := map[string]any{}
	if u, ok := in["usage"].(map[string]any); ok {
		usage["input_tokens"] = intOf(u["prompt_tokens"])
		usage["output_tokens"] = intOf(u["completion_tokens"])
	}
	return json.Marshal(map[string]any{
		"id":            in["id"],
		"type":          "message",
		"role":          "assistant",
		"model":         in["model"],
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage":         usage,
	})
}

func intOf(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	default:
		return 0
	}
}

// openAIToAnthropicStream converts incremental OpenAI chunks into Anthropic
// Messages stream events. Text is forwarded live; tool calls are buffered until
// the finish chunk so parallel tool calls keep the required block order.
type openAIToAnthropicStream struct {
	w        io.Writer
	started  bool
	closed   bool
	next     int
	cur      int
	curKind  string
	textOpen bool
	stop     string
	inTok    int
	outTok   int

	toolOrder []int
	toolSeen  map[int]bool
	toolID    map[int]string
	toolName  map[int]string
	toolArgs  map[int]*strings.Builder
}

func (s *openAIToAnthropicStream) start(model string) {
	if s.started {
		return
	}
	s.started = true
	s.cur = -1
	s.toolSeen = map[int]bool{}
	s.toolID = map[int]string{}
	s.toolName = map[int]string{}
	s.toolArgs = map[int]*strings.Builder{}
	s.event("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            fmt.Sprintf("msg_%d", time.Now().UnixNano()),
			"type":          "message",
			"role":          "assistant",
			"model":         model,
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	})
}

func (s *openAIToAnthropicStream) consume(payload []byte) {
	var chunk map[string]any
	if err := json.Unmarshal(payload, &chunk); err != nil {
		return
	}
	if u, ok := chunk["usage"].(map[string]any); ok {
		if n := intOf(u["prompt_tokens"]); n > 0 {
			s.inTok = n
		}
		if n := intOf(u["completion_tokens"]); n > 0 {
			s.outTok = n
		}
	}
	choices, _ := chunk["choices"].([]any)
	if len(choices) == 0 {
		return
	}
	ch, _ := choices[0].(map[string]any)
	if ch == nil {
		return
	}
	if fr, _ := ch["finish_reason"].(string); fr != "" {
		switch fr {
		case "length":
			s.stop = "max_tokens"
		case "tool_calls", "function_call":
			s.stop = "tool_use"
		default:
			s.stop = "end_turn"
		}
	}
	delta, _ := ch["delta"].(map[string]any)
	if delta == nil {
		return
	}
	if reason, _ := delta["reasoning_content"].(string); reason != "" {
		if s.curKind != "thinking" {
			s.closeBlock()
			s.cur = s.next
			s.next++
			s.curKind = "thinking"
			s.event("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         s.cur,
				"content_block": map[string]any{"type": "thinking", "thinking": ""},
			})
		}
		s.event("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": s.cur,
			"delta": map[string]any{"type": "thinking_delta", "thinking": reason},
		})
	}
	if text, _ := delta["content"].(string); text != "" {
		if !s.textOpen {
			s.closeBlock()
			s.cur = s.next
			s.next++
			s.curKind = "text"
			s.textOpen = true
			s.event("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         s.cur,
				"content_block": map[string]any{"type": "text", "text": ""},
			})
		}
		s.event("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": s.cur,
			"delta": map[string]any{"type": "text_delta", "text": text},
		})
	}
	if calls, ok := delta["tool_calls"].([]any); ok {
		for _, raw := range calls {
			c, _ := raw.(map[string]any)
			if c == nil {
				continue
			}
			idx := intOf(c["index"])
			if !s.toolSeen[idx] {
				s.toolSeen[idx] = true
				s.toolOrder = append(s.toolOrder, idx)
			}
			fn, _ := c["function"].(map[string]any)
			if id, _ := c["id"].(string); id != "" {
				s.toolID[idx] = id
			}
			if name, _ := fn["name"].(string); name != "" {
				s.toolName[idx] = name
			}
			if args, _ := fn["arguments"].(string); args != "" {
				b := s.toolArgs[idx]
				if b == nil {
					b = &strings.Builder{}
					s.toolArgs[idx] = b
				}
				b.WriteString(args)
			}
		}
	}
}

func (s *openAIToAnthropicStream) closeBlock() {
	if s.cur < 0 {
		return
	}
	s.event("content_block_stop", map[string]any{
		"type":  "content_block_stop",
		"index": s.cur,
	})
	s.cur = -1
	s.curKind = ""
	s.textOpen = false
}

func (s *openAIToAnthropicStream) finish(errReason string) {
	if s.closed {
		return
	}
	s.closed = true
	s.closeBlock()
	for _, idx := range s.toolOrder {
		name := s.toolName[idx]
		if name == "" {
			continue
		}
		id := s.toolID[idx]
		if id == "" {
			id = fmt.Sprintf("toolu_%d_%d", time.Now().UnixNano(), idx)
		}
		block := s.next
		s.next++
		s.event("content_block_start", map[string]any{
			"type":  "content_block_start",
			"index": block,
			"content_block": map[string]any{
				"type":  "tool_use",
				"id":    id,
				"name":  name,
				"input": map[string]any{},
			},
		})
		args := ""
		if b := s.toolArgs[idx]; b != nil {
			args = b.String()
		}
		if args == "" {
			args = "{}"
		}
		s.event("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": block,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": args},
		})
		s.event("content_block_stop", map[string]any{
			"type":  "content_block_stop",
			"index": block,
		})
	}
	stop := s.stop
	if stop == "" {
		if errReason == "error" {
			stop = "error"
		} else {
			stop = "end_turn"
		}
	}
	s.event("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]any{"input_tokens": s.inTok, "output_tokens": s.outTok},
	})
	s.event("message_stop", map[string]any{"type": "message_stop"})
}

func (s *openAIToAnthropicStream) event(name string, payload map[string]any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, b)
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}

type flushWriter struct {
	w io.Writer
}

func (f *flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}

func flush(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}
