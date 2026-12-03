package invariants

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// These checks lock the decisions that later edits must not undo:
//
//  1. The assistant runs only in its container and only touches the cloud computer.
//  2. The provider key stays on the host. The container gets a separate credential.
//  3. Skills live in skills/. The old pi assistant is not a fallback.
//  4. The public /mcp endpoint does not accept a caller-supplied user id.
//  5. API responses do not return the stored provider key.

func TestAssistantContainerCannotUseTheHost(t *testing.T) {
	runner := read(t, "internal/agent/runner.go")
	for _, need := range []string{`"--cap-drop", "ALL"`, `"--security-opt", "no-new-privileges"`} {
		if !strings.Contains(runner, need) {
			t.Errorf("agent container must keep %s", need)
		}
	}
	for _, banned := range []string{`"--volume"`, `"-v",`, `"--mount"`} {
		if strings.Contains(runner, banned) {
			t.Errorf("agent container must not mount the host (%s)", banned)
		}
	}
	if !strings.Contains(runner, `"ANTHROPIC_API_KEY=" + token`) {
		t.Error("container ANTHROPIC_API_KEY must be the container credential, not the provider key")
	}

	turn := read(t, "docker/agent/turn.mjs")
	for _, tool := range []string{"Bash", "Read", "Edit", "Write", "Glob", "Grep", "WebFetch", "WebSearch"} {
		if !strings.Contains(turn, `"`+tool+`"`) {
			t.Errorf("turn.mjs must disallow the host tool %s", tool)
		}
	}
	if !strings.Contains(turn, `onFailure: "block"`) || !strings.Contains(turn, `permissionDecision: "deny"`) {
		t.Error("turn.mjs must deny tools outside the cloud computer and the Skill tool")
	}
	if !strings.Contains(turn, `allowed.add("Skill")`) {
		t.Error("turn.mjs must allow Claude's Skill tool")
	}

	docker := read(t, "docker/agent/Dockerfile")
	if strings.Contains(docker, "VOLUME") {
		t.Error("agent image must not declare a volume")
	}
	if !strings.Contains(docker, "USER ubuntu") {
		t.Error("agent image must run as ubuntu, not root")
	}
}

func TestProviderKeyStaysOnTheHost(t *testing.T) {
	manager := read(t, "internal/brain/manager.go")
	if !strings.Contains(manager, `m.OpenProviderKey("global"`) {
		t.Error("upstream must open the one shared admin key")
	}
	httpSrc := read(t, "internal/server/http.go")
	if !strings.Contains(httpSrc, "cfg.APIKey = \"\"") {
		t.Error("config responses must clear the provider key before writing JSON")
	}
}

func TestOldAssistantIsGone(t *testing.T) {
	root := repoRoot(t)
	for _, banned := range []string{"pi-brain", filepath.Join("legacy", "pi")} {
		if _, err := os.Stat(filepath.Join(root, banned)); err == nil {
			t.Errorf("old assistant path %s must not exist", banned)
		}
	}
	walkFirstParty(t, root, func(path, body string) {
		if strings.Contains(body, "pi-brain") || strings.Contains(body, "ensureProc") || strings.Contains(body, "legacy/pi") {
			t.Errorf("%s still refers to the removed assistant", path)
		}
	})
	if _, err := os.Stat(filepath.Join(root, "skills")); err != nil {
		t.Fatal("skills/ must stay the place for SKILL.md files")
	}
}

func TestPublicMCPRequiresCredential(t *testing.T) {
	mcp := read(t, "internal/mcp/server.go")
	if strings.Contains(mcp, "user=alice") || strings.Contains(mcp, "X-Sandbox-User") {
		t.Error("MCP must not accept a caller-supplied user id")
	}
	if !strings.Contains(mcp, `http.Error(w, "credential required", http.StatusUnauthorized)`) {
		t.Error("MCP must reject requests that have no credential")
	}
	public := read(t, "internal/server/http.go")
	if !strings.Contains(public, `http.Error(w, "credential required", http.StatusUnauthorized)`) {
		t.Error("public /mcp must reject unauthenticated calls")
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
}

func read(t *testing.T, rel string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(repoRoot(t), rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(body)
}

func walkFirstParty(t *testing.T, root string, check func(path, body string)) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "data", "bin":
				return filepath.SkipDir
			}
			return nil
		}
		switch filepath.Ext(path) {
		case ".go", ".mjs", ".ts":
		default:
			return nil
		}
		if strings.HasSuffix(path, "invariants_test.go") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		check(rel, string(body))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
