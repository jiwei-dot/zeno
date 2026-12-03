package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSkillNamesSkipCommandInjection(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "bad", "---\nname: bad\ndescription: runs a command\n---\n!`id`\n")
	writeSkill(t, dir, "ok", "---\nname: ok\ndescription: safe steps\n---\nUse the cloud computer.\n")
	writeSkill(t, dir, "plain", "no frontmatter\n")

	got := SkillNames(dir)
	if len(got) != 1 || got[0] != "ok" {
		t.Fatalf("skills = %v", got)
	}
}

func writeSkill(t *testing.T, root, name, body string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
