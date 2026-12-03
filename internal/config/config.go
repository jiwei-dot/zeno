package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config defines runtime settings for the control plane and VM slots.
type Config struct {
	ListenAddr         string
	DataDir            string
	BaseImage          string
	Driver             string // "qemu", "docker", or "mock"
	MaxSlots           int
	MemoryMB           int
	VCPUs              int
	EnableKVM          bool
	EnableBalloon      bool
	BaseAgentPort      int
	BaseVNCPort        int
	IdleSuspend        time.Duration
	FastPause          bool
	PublicURL          string
	TenantDefaultSlots int
	DefaultUsers       []string
	AdminEmails        []string
}

// Default returns configuration populated from environment variables with safe local defaults.
func Default() Config {
	dataDir := envStrAny("ZENO_DATA_DIR", "SANDBOX_DATA_DIR", "./data")
	absData, err := filepath.Abs(dataDir)
	if err == nil {
		dataDir = absData
	}

	var adminEmails []string
	for _, raw := range strings.Split(os.Getenv("ZENO_ADMIN_EMAILS"), ",") {
		if e := strings.ToLower(strings.TrimSpace(raw)); e != "" {
			adminEmails = append(adminEmails, e)
		}
	}

	return Config{
		ListenAddr:         envStrAny("ZENO_ADDR", "SANDBOX_ADDR", ":8090"),
		DataDir:            dataDir,
		BaseImage:          envStrAny("ZENO_BASE_IMAGE", "SANDBOX_BASE_IMAGE", filepath.Join(dataDir, "images", "base.qcow2")),
		Driver:             envStrAny("ZENO_DRIVER", "SANDBOX_DRIVER", "mock"),
		MaxSlots:           envIntAny("ZENO_MAX_SLOTS", "SANDBOX_MAX_SLOTS", 2),
		MemoryMB:           envIntAny("ZENO_MEMORY_MB", "SANDBOX_MEMORY_MB", 1536),
		VCPUs:              envIntAny("ZENO_VCPUS", "SANDBOX_VCPUS", 2),
		EnableKVM:          envBoolAny("ZENO_KVM", "SANDBOX_KVM", true),
		EnableBalloon:      envBoolAny("ZENO_BALLOON", "SANDBOX_BALLOON", true),
		BaseAgentPort:      envIntAny("ZENO_BASE_AGENT_PORT", "SANDBOX_BASE_AGENT_PORT", 18100),
		BaseVNCPort:        envIntAny("ZENO_BASE_VNC_PORT", "SANDBOX_BASE_VNC_PORT", 5910),
		IdleSuspend:        time.Duration(envIntAny("ZENO_IDLE_SUSPEND_SEC", "SANDBOX_IDLE_SUSPEND_SEC", 600)) * time.Second,
		FastPause:          envBoolAny("ZENO_FAST_PAUSE", "SANDBOX_FAST_PAUSE", true),
		PublicURL:          strings.TrimRight(strings.TrimSpace(envStrAny("ZENO_PUBLIC_URL", "SANDBOX_PUBLIC_URL", "")), "/"),
		TenantDefaultSlots: envIntAny("ZENO_TENANT_DEFAULT_SLOTS", "SANDBOX_TENANT_DEFAULT_SLOTS", 2),
		DefaultUsers:       nil,
		AdminEmails:        adminEmails,
	}
}

func envStrAny(k1, k2, def string) string {
	if v := os.Getenv(k1); v != "" {
		return v
	}
	if v := os.Getenv(k2); v != "" {
		return v
	}
	return def
}

func envIntAny(k1, k2 string, def int) int {
	for _, k := range []string{k1, k2} {
		if v := os.Getenv(k); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				return n
			}
		}
	}
	return def
}

func envBoolAny(k1, k2 string, def bool) bool {
	for _, k := range []string{k1, k2} {
		if v := os.Getenv(k); v != "" {
			if b, err := strconv.ParseBool(v); err == nil {
				return b
			}
		}
	}
	return def
}
