package agent

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	networkName = "zeno-agents"
	imageName   = "zeno-agent:latest"
)

// Runner starts one Claude Agent container per user. The container has no host mounts and no provider key.
type Runner struct {
	mu       sync.Mutex
	proxyURL string
	mcpURL   string
	tokens   map[string]string
	issue    func(userID, tenantID string) (string, error)
	revoke   func(token string)
	tenantOf func(userID string) string
	modelOf  func(userID string) string
	workDir  string
}

func NewRunner(proxyURL, mcpURL string, issue func(string, string) (string, error), revoke func(string), tenantOf func(string) string, modelOf func(string) string, workDir string) *Runner {
	return &Runner{
		proxyURL: proxyURL,
		mcpURL:   mcpURL,
		tokens:   map[string]string{},
		issue:    issue,
		revoke:   revoke,
		tenantOf: tenantOf,
		modelOf:  modelOf,
		workDir:  workDir,
	}
}

// Chat sends one turn. It refuses to start if the image is missing its hook marker.
func (r *Runner) Chat(ctx context.Context, userID string, turn Turn) (Reply, error) {
	tenantID := ""
	if r.tenantOf != nil {
		tenantID = r.tenantOf(userID)
	}
	if err := r.ensure(ctx, userID, tenantID); err != nil {
		return Reply{}, err
	}
	name := containerName(userID)
	names, err := r.prepareTurn(ctx, name, turn)
	if err != nil {
		return Reply{}, err
	}
	args := []string{
		"exec", "-i", "-u", "ubuntu",
		"-e", "ZENO_SKILLS=" + strings.Join(names, ","),
		"-e", "ZENO_MODEL=" + r.model(userID),
	}
	if turn.Resume {
		args = append(args, "-e", "ZENO_RESUME="+turn.SessionID)
	} else if turn.SessionID != "" {
		args = append(args, "-e", "ZENO_SESSION_ID="+turn.SessionID)
	}
	args = append(args, name, "node", "/opt/zeno/turn.mjs")
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = strings.NewReader(turn.Message)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Reply{}, err
	}
	if err := cmd.Start(); err != nil {
		return Reply{}, fmt.Errorf("start agent turn: %w", err)
	}

	// Kill the in-container turn as well: cancelling the docker exec client
	// alone can leave the node process running and holding the session.
	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			killContainerTurn(name)
		case <-stopWatch:
		}
	}()

	parser := newTurnParser()
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 32<<20)
	var out bytes.Buffer
	for sc.Scan() {
		line := sc.Bytes()
		out.Write(line)
		out.WriteByte('\n')
		if err := parser.consumeLine(line, turn.Emit); err != nil {
			break
		}
	}
	scanErr := sc.Err()
	runErr := cmd.Wait()
	close(stopWatch)

	reply := parser.reply()
	if reply.SessionID == "" {
		reply.SessionID = turn.SessionID
	}
	if reply.SessionID != "" {
		pullCtx := ctx
		if ctx.Err() != nil {
			var cancel context.CancelFunc
			pullCtx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
		}
		_ = pullTranscript(pullCtx, name, reply.SessionID, turn.SessionDir)
	}
	if parser.err != nil {
		return reply, fmt.Errorf("agent turn failed: %s", turnFailure(stderr.String(), out.String()))
	}
	if ctx.Err() != nil {
		return reply, ctx.Err()
	}
	if runErr != nil {
		return reply, fmt.Errorf("agent turn failed: %s", turnFailure(stderr.String(), out.String()))
	}
	if scanErr != nil {
		return reply, fmt.Errorf("read agent turn: %w", scanErr)
	}
	return reply, nil
}

// killContainerTurn stops the one node process that serves a chat turn. It is
// best-effort and deliberately not tied to the cancelled request context.
func killContainerTurn(container string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "docker", "exec", container, "pkill", "-f", "/opt/zeno/turn.mjs").Run()
}

func (r *Runner) ensure(ctx context.Context, userID, tenantID string) error {
	if err := exec.CommandContext(ctx, "docker", "image", "inspect", imageName).Run(); err != nil {
		return fmt.Errorf("agent image %s is not built", imageName)
	}
	name := containerName(userID)
	r.mu.Lock()
	_, owned := r.tokens[userID]
	r.mu.Unlock()
	if !owned || !containerRunning(ctx, name) || !hookReady(ctx, name) {
		r.dropContainer(name, userID)
		if err := r.start(ctx, userID, tenantID, name); err != nil {
			return err
		}
	}
	if !hookReady(ctx, name) {
		return fmt.Errorf("agent container is missing the deny hook")
	}
	return nil
}

func (r *Runner) start(ctx context.Context, userID, tenantID, name string) error {
	token, err := r.issue(userID, tenantID)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.tokens[userID] = token
	r.mu.Unlock()
	args := []string{
		"run", "-d", "--name", name, "--network", networkName,
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"-e", "ZENO_PROXY_URL=" + r.proxyURL,
		"-e", "ZENO_MCP_URL=" + r.mcpURL,
		"-e", "ZENO_CREDENTIAL=" + token,
		"-e", "ZENO_MODEL=" + r.model(userID),
		"-e", "ANTHROPIC_BASE_URL=" + r.proxyURL,
		"-e", "ANTHROPIC_API_KEY=" + token,
		imageName,
	}
	if out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil {
		r.revoke(token)
		r.mu.Lock()
		delete(r.tokens, userID)
		r.mu.Unlock()
		return fmt.Errorf("start agent container: %v", redactOutput(string(out)))
	}
	return nil
}

func (r *Runner) dropContainer(name, userID string) {
	r.mu.Lock()
	token := r.tokens[userID]
	delete(r.tokens, userID)
	r.mu.Unlock()
	if token != "" && r.revoke != nil {
		r.revoke(token)
	}
	_ = exec.Command("docker", "rm", "-f", name).Run()
}

func containerRunning(ctx context.Context, name string) bool {
	out, err := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.State.Running}}", name).Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func hookReady(ctx context.Context, name string) bool {
	marker, err := exec.CommandContext(ctx, "docker", "exec", name, "cat", "/opt/zeno/ready").Output()
	return err == nil && strings.Contains(string(marker), "hooks=deny") && strings.Contains(string(marker), "builtins=off")
}

// Stop revokes the credential and stops the container.
func (r *Runner) Stop(userID string) {
	r.mu.Lock()
	token := r.tokens[userID]
	delete(r.tokens, userID)
	r.mu.Unlock()
	if r.revoke != nil {
		r.revoke(token)
	}
	_ = exec.Command("docker", "stop", containerName(userID)).Run()
}

func (r *Runner) model(userID string) string {
	if r.modelOf == nil {
		return "deepseek-flash"
	}
	if m := r.modelOf(userID); m != "" {
		return m
	}
	return "deepseek-flash"
}

func containerName(userID string) string {
	return "zeno-agent-" + sanitize(userID)
}

func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "user"
	}
	return b.String()
}

func redactOutput(s string) string {
	if len(s) > 400 {
		s = s[:400]
	}
	return s
}

func turnFailure(stderr, stdout string) string {
	var picked string
	for _, line := range strings.Split(stderr+"\n"+stdout, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "API Error:") || strings.HasPrefix(line, "Error:") {
			picked = line
		}
	}
	if picked == "" {
		picked = strings.TrimSpace(stderr + " " + stdout)
	}
	return redactOutput(picked)
}

// EnsureBridge creates the internal Docker network and returns its gateway address.
func EnsureBridge() (string, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return "", err
	}
	if exec.Command("docker", "network", "inspect", networkName).Run() != nil {
		if out, err := exec.Command("docker", "network", "create", "--internal", networkName).CombinedOutput(); err != nil {
			return "", fmt.Errorf("create %s: %v (%s)", networkName, err, strings.TrimSpace(string(out)))
		}
	}
	out, err := exec.Command("docker", "network", "inspect", "-f", "{{range .IPAM.Config}}{{.Gateway}}{{end}}", networkName).Output()
	if err != nil {
		return "", err
	}
	gw := strings.TrimSpace(string(out))
	if gw == "" {
		return "", fmt.Errorf("network %s has no gateway", networkName)
	}
	return gw, nil
}

// ReadyFile is the marker the image must contain.
func ReadyFile() string { return "hooks=deny\nbuiltins=off\n" }
