package brain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/events"
)

func TestProviderSwitchPreservesKeys(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	mgr, err := NewManager(cfg, events.NewBus(), t.TempDir())
	if err != nil {
		t.Fatalf("manager: %v", err)
	}
	if err := mgr.UpdateConfig(BrainConfig{
		Provider: "deepseek",
		APIKey:   "sk-deep-secret",
		ModelID:  "deepseek-chat",
		Providers: []ProviderAccount{
			{ID: "deepseek", BaseURL: "https://api.deepseek.com/v1", APIKey: "sk-deep-secret", ModelID: "deepseek-chat", Enabled: true},
			{ID: "openai", BaseURL: "https://api.openai.com/v1", APIKey: "sk-openai-secret", ModelID: "gpt-4o"},
		},
	}); err != nil {
		t.Fatalf("save providers: %v", err)
	}

	masked := GetConfigProviders(mgr)
	if err := mgr.UpdateConfig(BrainConfig{
		Provider: "openai",
		Providers: []ProviderAccount{
			{ID: "deepseek", APIKey: masked["deepseek"]},
			{ID: "openai", APIKey: "****", ModelID: "gpt-4o"},
		},
	}); err != nil {
		t.Fatalf("switch provider: %v", err)
	}
	got := mgr.GetConfig(false)
	openaiKey, err := mgr.OpenProviderKey("global", "openai", got.APIKey)
	if err != nil {
		t.Fatalf("open openai key: %v", err)
	}
	if got.Provider != "openai" || got.API != "openai-completions" || openaiKey != "sk-openai-secret" || got.ModelID != "gpt-4o" {
		t.Fatalf("active provider not switched cleanly: provider=%s api=%s model=%s", got.Provider, got.API, got.ModelID)
	}
	for _, p := range got.Providers {
		if p.ID != "deepseek" {
			continue
		}
		plain, err := mgr.OpenProviderKey("global", "deepseek", p.APIKey)
		if err != nil || plain != "sk-deep-secret" {
			t.Fatalf("deepseek key was dropped: %v %q", err, plain)
		}
	}
}

func GetConfigProviders(mgr *Manager) map[string]string {
	cfg := mgr.GetConfig(true)
	out := map[string]string{}
	for _, p := range cfg.Providers {
		out[p.ID] = p.APIKey
	}
	return out
}

func TestTenantOverrideDoesNotCopyDeploymentSecret(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	mgr, err := NewManager(cfg, events.NewBus(), t.TempDir())
	if err != nil {
		t.Fatalf("manager: %v", err)
	}
	if err := mgr.UpdateConfig(BrainConfig{
		Provider: "deepseek",
		BaseURL:  "https://api.deepseek.com/v1",
		APIKey:   "sk-global-secret",
		ModelID:  "deepseek-chat",
	}); err != nil {
		t.Fatalf("global config: %v", err)
	}
	mgr.SetTenantResolver(func(string) string { return "t_acme" })
	if err := mgr.UpdateTenantConfig("t_acme", BrainConfig{
		Provider: "qwen",
		ModelID:  "qwen-plus",
		APIKey:   "sk-g****cret",
	}); err != nil {
		t.Fatalf("tenant config: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(cfg.DataDir, "brain", "tenants", "t_acme", "brain-config.json"))
	if err != nil {
		t.Fatalf("read tenant config: %v", err)
	}
	if strings.Contains(string(raw), "sk-global-secret") {
		t.Fatalf("tenant file copied the deployment secret: %s", raw)
	}
	eff := mgr.EffectiveConfig("user-1", false)
	if eff.APIKey != "" {
		t.Fatalf("tenant without its own key borrowed the deployment secret")
	}
	if eff.Provider != "qwen" || eff.ModelID != "qwen-plus" {
		t.Fatalf("tenant model was not kept, got %+v", eff)
	}
	if !strings.Contains(eff.BaseURL, "dashscope") {
		t.Fatalf("expected qwen default base url, got %s", eff.BaseURL)
	}
}
