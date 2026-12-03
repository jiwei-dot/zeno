package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jiwei/agent-sandbox/internal/agent"
	"github.com/jiwei/agent-sandbox/internal/agentcred"
	"github.com/jiwei/agent-sandbox/internal/auth"
	"github.com/jiwei/agent-sandbox/internal/brain"
	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/driver"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/gateway"
	"github.com/jiwei/agent-sandbox/internal/mcp"
	"github.com/jiwei/agent-sandbox/internal/scheduler"
	"github.com/jiwei/agent-sandbox/internal/server"
)

func main() {
	cfg := config.Default()

	flag.StringVar(&cfg.ListenAddr, "addr", cfg.ListenAddr, "HTTP listen address")
	flag.StringVar(&cfg.Driver, "driver", cfg.Driver, "sandbox driver: mock, docker, or qemu")
	flag.IntVar(&cfg.MaxSlots, "slots", cfg.MaxSlots, "max concurrent active VM slots")
	flag.StringVar(&cfg.DataDir, "data", cfg.DataDir, "data directory for disks and snapshots")
	flag.StringVar(&cfg.BaseImage, "base-image", cfg.BaseImage, "path to base qcow2 image (qemu driver)")
	var workDir string
	flag.StringVar(&workDir, "work-dir", "", "project root containing skills/ (auto-detected if empty)")
	var dockerImage string
	flag.StringVar(&dockerImage, "docker-image", driver.DefaultDockerImage, "docker image for desktop sandboxes (docker driver)")
	flag.Parse()

	if workDir == "" {
		workDir = resolveWorkDir()
	}

	var drv driver.SandboxDriver
	switch cfg.Driver {
	case "qemu":
		drv = driver.NewQEMUDriver(cfg)
	case "docker":
		drv = driver.NewDockerDriver(cfg, dockerImage)
	case "mock":
		drv = driver.NewMockDriver(cfg)
	default:
		log.Fatalf("unknown driver %q (expected mock, docker, or qemu)", cfg.Driver)
	}

	bus := events.NewBus()
	sched, err := scheduler.New(cfg, drv, bus)
	if err != nil {
		log.Fatalf("init scheduler: %v", err)
	}

	brainMgr, err := brain.NewManager(cfg, bus, workDir)
	if err != nil {
		log.Fatalf("init pi brain manager: %v", err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	sched.StartReaper(ctx)

	authStore, err := auth.NewStore(cfg.DataDir)
	if err != nil {
		log.Fatalf("init auth store: %v", err)
	}
	authStore.SetAdminEmails(cfg.AdminEmails)
	authStore.SetDefaultTenantSlots(cfg.TenantDefaultSlots)
	sched.SetQuota(authStore.QuotaFor)
	brainMgr.SetTenantResolver(authStore.TenantIDFor)
	mailer := auth.NewMailerFromEnv()

	mcpSrv := mcp.NewServer(sched, drv, bus)
	startAgentBridge(mcpSrv, brainMgr, workDir)
	handler := server.NewHTTPServer(sched, drv, bus, mcpSrv, brainMgr, authStore, mailer)

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		log.Printf("Zeno shutting down gracefully (saving active VMs and sessions)...")
		httpCtx, c1 := context.WithTimeout(context.Background(), 5*time.Second)
		_ = httpSrv.Shutdown(httpCtx)
		c1()

		brainMgr.Shutdown()

		vmCtx, c2 := context.WithTimeout(context.Background(), 40*time.Second)
		sched.Shutdown(vmCtx)
		c2()
	}()

	public := cfg.PublicURL
	if public == "" {
		public = "unset (put Caddy/Nginx in front, then set ZENO_PUBLIC_URL)"
	}
	log.Printf("Zeno server listening on %s (driver=%s, max_slots=%d, data=%s, public=%s)",
		cfg.ListenAddr, drv.Name(), cfg.MaxSlots, cfg.DataDir, public)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http serve: %v", err)
	}
	<-shutdownDone
	log.Printf("Zeno server stopped cleanly.")
}

func startAgentBridge(mcpSrv *mcp.Server, brainMgr *brain.Manager, workDir string) {
	gw, err := agent.EnsureBridge()
	if err != nil {
		log.Printf("agent bridge unavailable: %v", err)
		brainMgr.SetAgent(func(context.Context, string, agent.Turn) (agent.Reply, error) {
			return agent.Reply{}, fmt.Errorf("agent bridge unavailable")
		})
		return
	}
	creds := mcpSrv.Creds()
	proxy := gateway.NewProxy(creds, func(id agentcred.Identity) (gateway.Upstream, error) {
		providerID, baseURL, apiKey, modelID, api, err := brainMgr.Upstream(id.TenantID)
		if err != nil {
			return gateway.Upstream{}, err
		}
		return gateway.Upstream{
			ProviderID: providerID,
			BaseURL:    baseURL,
			APIKey:     apiKey,
			ModelID:    modelID,
			Anthropic:  api == "anthropic-messages" || (api == "" && (providerID == "anthropic" || providerID == "deepseek")) || strings.Contains(strings.ToLower(baseURL), "/anthropic"),
		}, nil
	})
	proxyAddr := net.JoinHostPort(gw, "8091")
	mcpAddr := net.JoinHostPort(gw, "8092")
	proxyURL := "http://" + proxyAddr
	mcpURL := "http://" + mcpAddr
	go serve(proxyAddr, proxy)
	go serve(mcpAddr, mcpSrv)
	runner := agent.NewRunner(proxyURL, mcpURL, mcpSrv.Issue, mcpSrv.Revoke, brainMgr.TenantID, brainMgr.ModelFor, workDir)
	brainMgr.SetAgent(runner.Chat)
	log.Printf("agent bridge %s proxy %s mcp %s", gw, proxyURL, mcpURL)
}

func serve(addr string, h http.Handler) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("listen %s: %v", addr, err)
		return
	}
	if err := http.Serve(ln, h); err != nil {
		log.Printf("serve %s: %v", addr, err)
	}
}

func resolveWorkDir() string {
	if cwd, err := os.Getwd(); err == nil {
		if _, err := os.Stat(filepath.Join(cwd, "skills")); err == nil {
			return cwd
		}
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, candidate := range []string{dir, filepath.Dir(dir)} {
			if _, err := os.Stat(filepath.Join(candidate, "skills")); err == nil {
				return candidate
			}
		}
	}
	cwd, _ := os.Getwd()
	return cwd
}
