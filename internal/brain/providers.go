package brain

import "strings"

// ProviderAccount is one saved LLM vendor credential. The active account is copied onto BrainConfig.
type ProviderAccount struct {
	ID      string `json:"id"`
	BaseURL string `json:"base_url,omitempty"`
	APIKey  string `json:"api_key,omitempty"`
	ModelID string `json:"model_id,omitempty"`
	Enabled bool   `json:"enabled"`
}

// ProviderSpec is a built-in vendor the control plane knows how to talk to through pi.
type ProviderSpec struct {
	ID             string   `json:"id"`
	Label          string   `json:"label"`
	API            string   `json:"api"`
	DefaultBaseURL string   `json:"default_base_url"`
	Models         []string `json:"models"`
}

// Catalog lists vendors a tenant can enable. Custom OpenAI-compatible endpoints stay available.
func Catalog() []ProviderSpec {
	return []ProviderSpec{
		{ID: "openai", Label: "OpenAI", API: "openai-completions", DefaultBaseURL: "https://api.openai.com/v1", Models: []string{"gpt-4o", "gpt-4.1"}},
		{ID: "anthropic", Label: "Anthropic", API: "anthropic-messages", DefaultBaseURL: "https://api.anthropic.com", Models: []string{"claude-sonnet-4-5", "claude-opus-4-5"}},
		{ID: "deepseek", Label: "DeepSeek", API: "anthropic-messages", DefaultBaseURL: "https://api.deepseek.com/anthropic", Models: []string{"deepseek-flash", "deepseek-v4-pro"}},
		{ID: "qwen", Label: "通义千问", API: "openai-completions", DefaultBaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", Models: []string{"qwen-plus", "qwen-max"}},
		{ID: "gemini", Label: "Google Gemini", API: "openai-completions", DefaultBaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", Models: []string{"gemini-2.5-pro", "gemini-2.5-flash"}},
		{ID: "moonshot", Label: "Moonshot", API: "openai-completions", DefaultBaseURL: "https://api.moonshot.cn/v1", Models: []string{"kimi-k2-turbo-preview", "moonshot-v1-128k"}},
		{ID: "groq", Label: "Groq", API: "openai-completions", DefaultBaseURL: "https://api.groq.com/openai/v1", Models: []string{"llama-3.3-70b-versatile"}},
		{ID: "openrouter", Label: "OpenRouter", API: "openai-completions", DefaultBaseURL: "https://openrouter.ai/api/v1", Models: []string{"openai/gpt-4o", "anthropic/claude-sonnet-4.5"}},
		{ID: "custom-openai", Label: "自定义 OpenAI 兼容", API: "openai-completions", DefaultBaseURL: "", Models: nil},
	}
}

// ProviderIDs returns catalog ids for the public capability endpoint.
func ProviderIDs() []string {
	all := Catalog()
	ids := make([]string, len(all))
	for i, spec := range all {
		ids[i] = spec.ID
	}
	return ids
}

func lookupProvider(id string) (ProviderSpec, bool) {
	for _, spec := range Catalog() {
		if spec.ID == id {
			return spec, true
		}
	}
	return ProviderSpec{}, false
}

func maskSecret(s string) string {
	if s == "" || strings.Contains(s, "****") || strings.HasPrefix(s, "$") {
		return s
	}
	if len(s) > 8 {
		return s[:4] + "****" + s[len(s)-4:]
	}
	return "****"
}

func maskConfig(cp BrainConfig) BrainConfig {
	cp.APIKey = maskSecret(cp.APIKey)
	if len(cp.Providers) > 0 {
		copied := append([]ProviderAccount(nil), cp.Providers...)
		for i := range copied {
			copied[i].APIKey = maskSecret(copied[i].APIKey)
		}
		cp.Providers = copied
	}
	return cp
}

func mergeProviderAccounts(prev, next []ProviderAccount) []ProviderAccount {
	prevBy := make(map[string]ProviderAccount, len(prev))
	for _, p := range prev {
		prevBy[p.ID] = p
	}
	out := make([]ProviderAccount, 0, len(next))
	seen := map[string]bool{}
	for _, p := range next {
		p.ID = strings.TrimSpace(p.ID)
		if p.ID == "" || seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		if old, ok := prevBy[p.ID]; ok {
			if p.APIKey == "" || strings.Contains(p.APIKey, "****") {
				p.APIKey = old.APIKey
			}
			if p.BaseURL == "" {
				p.BaseURL = old.BaseURL
			}
			if p.ModelID == "" {
				p.ModelID = old.ModelID
			}
		} else if strings.Contains(p.APIKey, "****") {
			p.APIKey = ""
		}
		if spec, ok := lookupProvider(p.ID); ok {
			if p.BaseURL == "" {
				p.BaseURL = spec.DefaultBaseURL
			}
			if p.ModelID == "" && len(spec.Models) > 0 {
				p.ModelID = spec.Models[0]
			}
		}
		out = append(out, p)
	}
	return out
}

// normalizeBrain merges a config update onto the previous one and syncs the active provider.
// Masked or empty secrets keep the previous secret. A missing provider list keeps the previous list.
func normalizeBrain(prev, next BrainConfig) BrainConfig {
	if next.Providers == nil {
		next.Providers = append([]ProviderAccount(nil), prev.Providers...)
	} else {
		next.Providers = mergeProviderAccounts(prev.Providers, next.Providers)
	}
	if next.APIKey == "" || strings.Contains(next.APIKey, "****") {
		next.APIKey = prev.APIKey
	}
	if next.Provider == "" {
		next.Provider = prev.Provider
	}
	if next.Provider == "" {
		next.Provider = "custom-openai"
	}
	if next.BaseURL == "" {
		next.BaseURL = prev.BaseURL
	}
	if next.ModelID == "" {
		next.ModelID = prev.ModelID
	}
	if next.API == "" {
		next.API = prev.API
	}
	if next.ContextWindow <= 0 {
		if prev.ContextWindow > 0 {
			next.ContextWindow = prev.ContextWindow
		} else {
			next.ContextWindow = 1000000
		}
	}
	if next.ThinkingLevel == "" {
		if prev.ThinkingLevel != "" {
			next.ThinkingLevel = prev.ThinkingLevel
		} else {
			next.ThinkingLevel = "low"
		}
	}
	if next.IdleReclaimSec < 0 {
		next.IdleReclaimSec = 0
	}

	if len(next.Providers) == 0 {
		next.Providers = []ProviderAccount{{
			ID:      next.Provider,
			BaseURL: next.BaseURL,
			APIKey:  next.APIKey,
			ModelID: next.ModelID,
			Enabled: true,
		}}
	}

	activeIdx := 0
	for i := range next.Providers {
		if next.Providers[i].ID == next.Provider {
			activeIdx = i
			break
		}
	}
	next.Provider = next.Providers[activeIdx].ID
	for i := range next.Providers {
		next.Providers[i].Enabled = i == activeIdx
	}
	active := next.Providers[activeIdx]
	if spec, ok := lookupProvider(active.ID); ok {
		next.API = spec.API
		if active.BaseURL == "" {
			active.BaseURL = spec.DefaultBaseURL
		}
	}
	if next.API == "" {
		next.API = "openai-completions"
	}
	if active.APIKey == "" {
		active.APIKey = next.APIKey
	}
	if active.ModelID == "" {
		active.ModelID = next.ModelID
	}
	if active.BaseURL == "" {
		active.BaseURL = next.BaseURL
	}
	next.Provider = active.ID
	next.BaseURL = active.BaseURL
	next.APIKey = active.APIKey
	next.ModelID = active.ModelID
	next.Providers[activeIdx] = active
	return next
}

// overlay fills blanks in a tenant override from the deployment-wide default.
// An empty tenant API key inherits the default at runtime and is not copied into the tenant file.
func overlay(base, local BrainConfig) BrainConfig {
	out := local
	if out.Provider == "" {
		out.Provider = base.Provider
	}
	if out.API == "" {
		out.API = base.API
	}
	if out.BaseURL == "" {
		out.BaseURL = base.BaseURL
	}
	if out.ModelID == "" {
		out.ModelID = base.ModelID
	}
	if out.ContextWindow <= 0 {
		out.ContextWindow = base.ContextWindow
	}
	if out.ThinkingLevel == "" {
		out.ThinkingLevel = base.ThinkingLevel
	}
	if out.IdleReclaimSec == 0 {
		out.IdleReclaimSec = base.IdleReclaimSec
	}
	if len(out.Providers) == 0 {
		out.Providers = base.Providers
	}
	return out
}
