package secret

import (
	"path/filepath"
	"testing"
)

func TestSealBindsTenantAndProvider(t *testing.T) {
	box, err := Load(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	sealed, err := box.Seal("t1", "deepseek", "sk-tenant-secret")
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if !Sealed(sealed) || sealed == "sk-tenant-secret" {
		t.Fatalf("expected ciphertext, got %s", sealed)
	}
	got, err := box.Open("t1", "deepseek", sealed)
	if err != nil || got != "sk-tenant-secret" {
		t.Fatalf("open = %q %v", got, err)
	}
	if _, err := box.Open("t2", "deepseek", sealed); err == nil {
		t.Fatal("ciphertext opened under another tenant")
	}
	if _, err := box.Open("t1", "openai", sealed); err == nil {
		t.Fatal("ciphertext opened under another provider")
	}
}
