package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Config holds control-plane runtime settings for Zeno v2.
type Config struct {
	ListenAddr       string
	DataDir          string
	WorkDir          string
	PublicURL        string
	DesktopImage     string
	MemoryMB         int
	CPUs             string
	MaxWarmSandboxes int
	IdleFreeze       time.Duration
	IdleStop         time.Duration
	MasterKeyFile    string
	AdminEmails      []string
	ProxyPort        int
	MCPPort          int
	ClaudeBin        string
	CodexBin         string
	AntigravityBin   string
	AntigravityDir   string
	GrokBin          string
	MaxUsers         int
}

// Default builds Config from environment variables and auto-detected local binaries.
func Default() Config {
	dataDir := envStr("ZENO_DATA_DIR", "./data")
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}

	home, _ := os.UserHomeDir()
	masterKey := envStr("ZENO_MASTER_KEY_FILE", "")
	if masterKey == "" {
		if home != "" {
			masterKey = filepath.Join(home, ".config", "zeno", "master.key")
		} else {
			masterKey = filepath.Join(os.TempDir(), "zeno-master.key")
		}
	}

	var admins []string
	for _, raw := range strings.Split(os.Getenv("ZENO_ADMIN_EMAILS"), ",") {
		if e := strings.ToLower(strings.TrimSpace(raw)); e != "" {
			admins = append(admins, e)
		}
	}

	return Config{
		ListenAddr:       envStr("ZENO_ADDR", "127.0.0.1:8090"),
		DataDir:          dataDir,
		PublicURL:        strings.TrimRight(strings.TrimSpace(envStr("ZENO_PUBLIC_URL", "")), "/"),
		DesktopImage:     envStr("ZENO_DESKTOP_IMAGE", "agent-sandbox-desktop:latest"),
		MemoryMB:         envInt("ZENO_MEMORY_MB", 1536),
		CPUs:             envStr("ZENO_CPUS", "2"),
		MaxWarmSandboxes: envInt("ZENO_MAX_WARM", 3),
		IdleFreeze:       time.Duration(envInt("ZENO_IDLE_FREEZE_SEC", 600)) * time.Second,
		IdleStop:         time.Duration(envInt("ZENO_IDLE_STOP_SEC", 3600)) * time.Second,
		MasterKeyFile:    masterKey,
		AdminEmails:      admins,
		ProxyPort:        envInt("ZENO_PROXY_PORT", 8091),
		MCPPort:          envInt("ZENO_MCP_PORT", 8092),
		ClaudeBin:        envStr("ZENO_CLAUDE_BIN", findBinary("claude", filepath.Join(home, ".local", "bin", "claude"), filepath.Join(home, ".local", "node", "bin", "claude"), filepath.Join(home, ".claude", "local", "claude"))),
		CodexBin:         envStr("ZENO_CODEX_BIN", findBinary("codex", filepath.Join(home, ".local", "node", "bin", "codex"))),
		AntigravityBin:   envStr("ZENO_ANTIGRAVITY_BIN", findAntigravityBin(home)),
		AntigravityDir:   envStr("ZENO_ANTIGRAVITY_DIR", findAntigravityDir(home)),
		GrokBin:          envStr("ZENO_GROK_BIN", findBinary("grok", filepath.Join(home, ".local", "bin", "grok"), filepath.Join(home, ".grok", "bin", "grok"))),
		MaxUsers:         envInt("ZENO_MAX_USERS", 10),
	}
}

func findBinary(name string, fallbacks ...string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	for _, f := range fallbacks {
		if f == "" {
			continue
		}
		if st, err := os.Stat(f); err == nil && !st.IsDir() {
			return f
		}
	}
	return ""
}

func findAntigravityBin(home string) string {
	if p := findBinary("antigravity"); p != "" {
		return p
	}
	if home == "" {
		return ""
	}
	pattern := filepath.Join(home, ".t3", "tools", "antigravity-acp", "linux-*", "versions", "*", "antigravity")
	matches, _ := filepath.Glob(pattern)
	if len(matches) == 0 {
		return ""
	}
	sort.Strings(matches)
	return matches[len(matches)-1]
}

func findAntigravityDir(home string) string {
	if home == "" {
		return ""
	}
	pattern := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", "*")
	matches, _ := filepath.Glob(pattern)
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && st.IsDir() {
			return m
		}
	}
	return filepath.Join(home, ".gemini")
}

func envStr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
