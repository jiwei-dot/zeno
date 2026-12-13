package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jiwei/agent-sandbox/internal/lease"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/redact"
	"github.com/jiwei/agent-sandbox/internal/store"
)

// Upstream holds the decrypted provider configuration for a single outbound request.
type Upstream struct {
	ProfileID string
	BaseURL   string
	APIKey    string
	ModelID   string
	Format    model.APIFormat
}

// Resolver maps a lease identity to its upstream provider settings.
type Resolver func(id lease.Identity) (Upstream, error)

// Proxy injects platform-managed provider credentials on the host so agent runtimes
// never hold real API keys.
type Proxy struct {
	Leases            *lease.Store
	Resolve           Resolver
	Client            *http.Client
	StreamClient      *http.Client
	AllowInsecureHTTP bool // test-only hook
}

func NewProxy(leases *lease.Store, st *store.Store) *Proxy {
	return NewProxyWithResolver(leases, func(id lease.Identity) (Upstream, error) {
		prof, key, err := st.ResolveProfileSecret(id.ProfileID)
		if err != nil {
			return Upstream{}, err
		}
		if prof.AuthMode != model.AuthModeAPIKey || key == "" {
			return Upstream{}, fmt.Errorf("profile %s has no api_key configured", prof.ID)
		}
		format := prof.APIFormat
		if format == "" {
			if strings.Contains(strings.ToLower(prof.BaseURL), "/anthropic") || prof.Engine == model.EngineClaude && strings.Contains(strings.ToLower(prof.BaseURL), "anthropic") {
				format = model.APIFormatAnthropic
			} else {
				format = model.APIFormatOpenAI
			}
		}
		return Upstream{
			ProfileID: prof.ID,
			BaseURL:   prof.BaseURL,
			APIKey:    key,
			ModelID:   prof.ModelID,
			Format:    format,
		}, nil
	})
}

func NewProxyWithResolver(leases *lease.Store, resolve Resolver) *Proxy {
	noRedirect := func(*http.Request, []*http.Request) error {
		return fmt.Errorf("redirects are not followed")
	}
	return &Proxy{
		Leases:  leases,
		Resolve: resolve,
		Client: &http.Client{
			Timeout:       120 * time.Second,
			CheckRedirect: noRedirect,
		},
		StreamClient: &http.Client{
			Timeout:       0,
			CheckRedirect: noRedirect,
		},
	}
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	id, ok := p.Leases.Lookup(extractCredential(r))
	if !ok {
		http.Error(w, "credential required", http.StatusUnauthorized)
		return
	}
	up, err := p.Resolve(id)
	if err != nil {
		http.Error(w, "provider is not configured", http.StatusPaymentRequired)
		return
	}
	defer func() { up.APIKey = "" }()

	if !p.AllowInsecureHTTP {
		if err := ValidateUpstream(up.BaseURL); err != nil {
			http.Error(w, "provider url rejected", http.StatusBadGateway)
			return
		}
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	path := r.URL.Path
	switch {
	case strings.HasSuffix(path, "/messages"):
		p.handleAnthropicMessages(w, r, up, body)
	case strings.HasSuffix(path, "/chat/completions"), strings.HasSuffix(path, "/responses"):
		p.handleOpenAIPassthrough(w, r, up, path, body)
	default:
		http.Error(w, "unsupported endpoint", http.StatusNotFound)
	}
}

func (p *Proxy) handleAnthropicMessages(w http.ResponseWriter, r *http.Request, up Upstream, body []byte) {
	stream := wantsStream(body)
	if up.Format == model.APIFormatAnthropic {
		target, err := joinPath(up.BaseURL, "/v1/messages")
		if err != nil {
			http.Error(w, "bad upstream url", http.StatusBadGateway)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, bytes.NewReader(body))
		if err != nil {
			http.Error(w, "upstream failed", http.StatusBadGateway)
			return
		}
		req.Header.Set("content-type", "application/json")
		req.Header.Set("x-api-key", up.APIKey)
		req.Header.Set("anthropic-version", "2023-06-01")
		if stream {
			p.streamPassthrough(w, req)
			return
		}
		out, status, err := p.do(req)
		writeJSONResult(w, out, status, err)
		return
	}

	// OpenAI-compatible backend called via Anthropic Messages SDK: translate both ways.
	translated, err := messagesToChat(body, up.ModelID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if stream {
		translated = ensureStreamUsage(translated)
	}
	target, err := joinPath(up.BaseURL, "/chat/completions")
	if err != nil {
		http.Error(w, "bad upstream url", http.StatusBadGateway)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, bytes.NewReader(translated))
	if err != nil {
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+up.APIKey)
	if stream {
		req.Header.Set("accept", "text/event-stream")
		p.forwardOpenAIAsAnthropicStream(w, req, up.ModelID)
		return
	}
	raw, status, err := p.do(req)
	if err != nil {
		writeJSONResult(w, nil, status, err)
		return
	}
	back, err := chatToMessages(raw)
	if err != nil {
		http.Error(w, "invalid upstream json", http.StatusBadGateway)
		return
	}
	writeJSONResult(w, back, status, nil)
}

func (p *Proxy) handleOpenAIPassthrough(w http.ResponseWriter, r *http.Request, up Upstream, reqPath string, body []byte) {
	suffix := "/chat/completions"
	if strings.HasSuffix(reqPath, "/responses") {
		suffix = "/responses"
	}
	target, err := joinPath(up.BaseURL, suffix)
	if err != nil {
		http.Error(w, "bad upstream url", http.StatusBadGateway)
		return
	}
	if up.ModelID != "" {
		body = overrideModelIfEmpty(body, up.ModelID)
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		http.Error(w, "upstream failed", http.StatusBadGateway)
		return
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+up.APIKey)
	if wantsStream(body) {
		p.streamPassthrough(w, req)
		return
	}
	out, status, err := p.do(req)
	writeJSONResult(w, out, status, err)
}

func (p *Proxy) streamPassthrough(w http.ResponseWriter, req *http.Request) {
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

func (p *Proxy) forwardOpenAIAsAnthropicStream(w http.ResponseWriter, req *http.Request, modelID string) {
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
	tr.start(modelID)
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
	if sc.Err() != nil {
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

// ValidateUpstream prevents provider URLs from routing keys to private/loopback addresses.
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
		return fmt.Errorf("url contains credential")
	}
	return nil
}

func joinPath(base, suffix string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	clean := strings.TrimRight(u.Path, "/")
	if strings.HasPrefix(suffix, "/v1/") && strings.HasSuffix(clean, "/v1") {
		suffix = strings.TrimPrefix(suffix, "/v1")
	}
	u.Path = clean + suffix
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func extractCredential(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	if v := strings.TrimSpace(r.Header.Get("x-api-key")); v != "" {
		return v
	}
	return ""
}

func wantsStream(body []byte) bool {
	var probe struct {
		Stream bool `json:"stream"`
	}
	return json.Unmarshal(body, &probe) == nil && probe.Stream
}

func ensureStreamUsage(body []byte) []byte {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return body
	}
	if m["stream_options"] == nil {
		m["stream_options"] = map[string]any{"include_usage": true}
		if b, err := json.Marshal(m); err == nil {
			return b
		}
	}
	return body
}

func overrideModelIfEmpty(body []byte, modelID string) []byte {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return body
	}
	if cur, _ := m["model"].(string); cur == "" {
		m["model"] = modelID
		if b, err := json.Marshal(m); err == nil {
			return b
		}
	}
	return body
}

func writeJSONResult(w http.ResponseWriter, out []byte, status int, err error) {
	if err != nil {
		if status == 0 {
			status = http.StatusBadGateway
		}
		http.Error(w, "upstream failed", status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(out)
}

type flushWriter struct {
	w io.Writer
}

func (f *flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	flush(f.w)
	return n, err
}

func flush(w any) {
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
}
