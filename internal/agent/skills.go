package agent

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sort"
)

// SkillNames returns Claude skill directory names that are safe to copy in.
// A skill whose instructions run a shell command before Claude sees them is skipped.
func SkillNames(dirs ...string) []string {
	seen := map[string]struct{}{}
	var names []string
	for _, dir := range dirs {
		for _, name := range skillNamesIn(dir) {
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func skillNamesIn(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name(), "SKILL.md"))
		if err != nil || !skillBodyAllowed(body) {
			continue
		}
		names = append(names, e.Name())
	}
	return names
}

// StageSkills copies only the allowed skills into a new directory.
// The caller removes it. An empty string means the source had no allowed skills.
func StageSkills(src string) (string, error) {
	if _, err := os.Stat(src); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	names := skillNamesIn(src)
	tmp, err := os.MkdirTemp("", "zeno-skills-")
	if err != nil {
		return "", err
	}
	for _, name := range names {
		if err := copySkillDir(filepath.Join(src, name), filepath.Join(tmp, name)); err != nil {
			os.RemoveAll(tmp)
			return "", err
		}
	}
	return tmp, nil
}

func copySkillDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}

func skillBodyAllowed(body []byte) bool {
	if bytes.Contains(body, []byte("!`")) {
		return false
	}
	return bytes.Contains(body, []byte("name:")) && bytes.Contains(body, []byte("description:"))
}
