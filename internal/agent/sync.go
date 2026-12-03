package agent

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	projectDir       = "/opt/zeno/project"
	projectSkillsDir = "/opt/zeno/project/.claude/skills"
	userSkillsDir    = "/home/ubuntu/.claude/skills"
	claudeProjectDir = "/home/ubuntu/.claude/projects/-opt-zeno-project"
	transcriptName   = "transcript.jsonl"
)

func (r *Runner) prepareTurn(ctx context.Context, container string, turn Turn) ([]string, error) {
	script := filepath.Join(r.workDir, "docker", "agent", "turn.mjs")
	if err := copyFileInto(ctx, container, script, "/opt/zeno"); err != nil {
		return nil, err
	}
	for _, dir := range []string{projectDir, projectSkillsDir, userSkillsDir, claudeProjectDir} {
		if err := ubuntuExec(ctx, container, "mkdir", "-p", dir); err != nil {
			return nil, err
		}
	}
	if err := ubuntuExec(ctx, container, "rm", "-rf", projectSkillsDir, userSkillsDir); err != nil {
		return nil, err
	}
	if err := ubuntuExec(ctx, container, "mkdir", "-p", projectSkillsDir, userSkillsDir); err != nil {
		return nil, err
	}
	if err := installSkillDir(ctx, container, skillDirAt(turn.SkillDirs, 0), projectSkillsDir); err != nil {
		return nil, err
	}
	if err := installSkillDir(ctx, container, skillDirAt(turn.SkillDirs, 1), userSkillsDir); err != nil {
		return nil, err
	}
	if turn.Resume && turn.SessionID != "" {
		src := filepath.Join(turn.SessionDir, transcriptName)
		if _, err := os.Stat(src); err == nil {
			if err := pushTranscript(ctx, container, src, turn.SessionID); err != nil {
				return nil, err
			}
		}
	}
	return SkillNames(turn.SkillDirs...), nil
}

func skillDirAt(dirs []string, i int) string {
	if i >= len(dirs) {
		return ""
	}
	return dirs[i]
}

func installSkillDir(ctx context.Context, container, src, dest string) error {
	if src == "" {
		return nil
	}
	staged, err := StageSkills(src)
	if err != nil || staged == "" {
		return err
	}
	defer os.RemoveAll(staged)
	return copyTreeInto(ctx, container, staged, dest)
}

func pullTranscript(ctx context.Context, container, sessionID, hostDir string) error {
	if sessionID == "" || hostDir == "" {
		return nil
	}
	remote := filepath.Join(claudeProjectDir, sessionID+".jsonl")
	out, err := exec.CommandContext(ctx, "docker", "exec", "-u", "ubuntu", container, "cat", remote).Output()
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		found := findTranscript(ctx, container, sessionID)
		if found == "" {
			return err
		}
		out, err = exec.CommandContext(ctx, "docker", "exec", "-u", "ubuntu", container, "cat", found).Output()
		if err != nil {
			return err
		}
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil
	}
	if err := os.MkdirAll(hostDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(hostDir, transcriptName), out, 0o600)
}

func findTranscript(ctx context.Context, container, sessionID string) string {
	out, err := exec.CommandContext(ctx, "docker", "exec", "-u", "ubuntu", container, "find", "/home/ubuntu/.claude", "-name", sessionID+".jsonl").Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(out))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if !strings.HasPrefix(line, "/home/ubuntu/.claude/") || strings.Contains(line, "..") {
		return ""
	}
	return line
}

func pushTranscript(ctx context.Context, container, hostFile, sessionID string) error {
	tmp, err := os.MkdirTemp("", "zeno-session-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	body, err := os.ReadFile(hostFile)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, sessionID+".jsonl"), body, 0o600); err != nil {
		return err
	}
	return copyTreeInto(ctx, container, tmp, claudeProjectDir)
}

func copyFileInto(ctx context.Context, container, hostFile, destDir string) error {
	if _, err := os.Stat(hostFile); err != nil {
		return fmt.Errorf("turn script: %w", err)
	}
	return tarInto(ctx, container, filepath.Dir(hostFile), destDir, filepath.Base(hostFile))
}

func copyTreeInto(ctx context.Context, container, hostDir, destDir string) error {
	info, err := os.Stat(hostDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return nil
	}
	return tarInto(ctx, container, hostDir, destDir, ".")
}

func tarInto(ctx context.Context, container, hostDir, destDir, member string) error {
	tarCmd := exec.CommandContext(ctx, "tar", "-C", hostDir, "-cf", "-", member)
	stdout, err := tarCmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := tarCmd.Start(); err != nil {
		return err
	}
	dockerCmd := exec.CommandContext(ctx, "docker", "exec", "-i", "-u", "ubuntu", container, "tar", "-xf", "-", "-C", destDir)
	dockerCmd.Stdin = stdout
	var stderr bytes.Buffer
	dockerCmd.Stderr = &stderr
	runErr := dockerCmd.Run()
	waitErr := tarCmd.Wait()
	if runErr != nil {
		return fmt.Errorf("copy into container: %v %s", runErr, strings.TrimSpace(stderr.String()))
	}
	return waitErr
}

func ubuntuExec(ctx context.Context, container string, args ...string) error {
	cmdArgs := append([]string{"exec", "-u", "ubuntu", container}, args...)
	out, err := exec.CommandContext(ctx, "docker", cmdArgs...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %v %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func parseTurnOutput(out []byte) (string, string, []Step, error) {
	p := newTurnParser()
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 32<<20)
	for sc.Scan() {
		if err := p.consumeLine(sc.Bytes(), nil); err != nil {
			return "", p.sessionID, p.steps, err
		}
	}
	if err := sc.Err(); err != nil {
		return "", p.sessionID, p.steps, err
	}
	reply := p.reply()
	if p.err != nil {
		return "", reply.SessionID, reply.Steps, p.err
	}
	return reply.Text, reply.SessionID, reply.Steps, nil
}

func collectSteps(ev map[string]any, steps *[]Step, index map[string]int) {
	msg, _ := ev["message"].(map[string]any)
	if msg == nil {
		return
	}
	content, _ := msg["content"].([]any)
	switch ev["type"] {
	case "assistant":
		for _, raw := range content {
			blk, _ := raw.(map[string]any)
			if blk == nil || blk["type"] != "tool_use" {
				continue
			}
			id, _ := blk["id"].(string)
			name, _ := blk["name"].(string)
			*steps = append(*steps, Step{ID: id, Name: name, Args: blk["input"]})
			if id != "" {
				index[id] = len(*steps) - 1
			}
		}
	case "user":
		for _, raw := range content {
			blk, _ := raw.(map[string]any)
			if blk == nil || blk["type"] != "tool_result" {
				continue
			}
			id, _ := blk["tool_use_id"].(string)
			i, ok := index[id]
			if !ok {
				continue
			}
			(*steps)[i].Output = toolResultText(blk["content"])
			(*steps)[i].IsError, _ = blk["is_error"].(bool)
		}
	}
}

func toolResultText(content any) string {
	if s, ok := content.(string); ok {
		return trimStep(s)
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
			if len(parts) == 0 {
				parts = append(parts, "[screenshot]")
			}
		}
	}
	return trimStep(strings.Join(parts, "\n"))
}

func trimStep(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 2000 {
		s = s[:2000]
	}
	return s
}

func assistantText(ev map[string]any) string {
	msg, _ := ev["message"].(map[string]any)
	if msg == nil {
		return ""
	}
	switch content := msg["content"].(type) {
	case string:
		return content
	case []any:
		var parts []string
		for _, raw := range content {
			blk, _ := raw.(map[string]any)
			if blk == nil || blk["type"] != "text" {
				continue
			}
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}
