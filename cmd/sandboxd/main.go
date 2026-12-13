package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jiwei/agent-sandbox/internal/auth"
	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/engine"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/lease"
	"github.com/jiwei/agent-sandbox/internal/mcp"
	"github.com/jiwei/agent-sandbox/internal/proxy"
	"github.com/jiwei/agent-sandbox/internal/sandbox"
	"github.com/jiwei/agent-sandbox/internal/server"
	"github.com/jiwei/agent-sandbox/internal/store"
)

func main() {
	ensureLoopbackNoProxy()
	cfg := config.Default()

	flag.StringVar(&cfg.ListenAddr, "addr", cfg.ListenAddr, "HTTP listen address (put behind Caddy/Nginx for public HTTPS)")
	flag.StringVar(&cfg.DataDir, "data", cfg.DataDir, "data directory for SQLite DB and user persistent volumes")
	flag.StringVar(&cfg.DesktopImage, "desktop-image", cfg.DesktopImage, "Docker image for user cloud computers")
	flag.StringVar(&cfg.WorkDir, "work-dir", "", "project root directory (auto-detected if empty)")
	flag.IntVar(&cfg.MaxWarmSandboxes, "max-warm", cfg.MaxWarmSandboxes, "max sandboxes kept in RAM (running + paused) before LRU stop")
	idleFreezeSec := int(cfg.IdleFreeze.Seconds())
	idleStopSec := int(cfg.IdleStop.Seconds())
	flag.IntVar(&idleFreezeSec, "idle-freeze", idleFreezeSec, "idle seconds before pausing a running desktop (0 disables)")
	flag.IntVar(&idleStopSec, "idle-stop", idleStopSec, "idle seconds before stopping a paused desktop to free RAM (0 disables)")
	flag.Parse()

	cfg.IdleFreeze = time.Duration(idleFreezeSec) * time.Second
	cfg.IdleStop = time.Duration(idleStopSec) * time.Second
	if cfg.WorkDir == "" {
		cfg.WorkDir = resolveWorkDir()
	}

	st, err := store.Open(filepath.Join(cfg.DataDir, "zeno.db"), cfg.MasterKeyFile)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	defer st.Close()

	if recovered, err := st.RecoverInterruptedTurns(); err != nil {
		log.Printf("recover interrupted turns: %v", err)
	} else if recovered > 0 {
		log.Printf("recovered %d interrupted turn(s) from previous shutdown", recovered)
	}

	if err := st.SeedDefaultProfiles(); err != nil {
		log.Fatalf("seed engine profiles: %v", err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	bus := events.NewBus()
	leases := lease.NewStore()
	authSvc := auth.NewService(st, auth.NewMailerFromEnv(), cfg.AdminEmails, cfg.MaxUsers)
	sbMgr := sandbox.NewManager(cfg, st, sandbox.NewDockerRuntime(cfg), bus)
	sbMgr.StartReaper(ctx)

	mcpSrv := mcp.NewServer(st, leases, sbMgr, bus)
	proxySrv := proxy.NewProxy(leases, st)

	proxyAddr := fmt.Sprintf("127.0.0.1:%d", cfg.ProxyPort)
	mcpAddr := fmt.Sprintf("127.0.0.1:%d", cfg.MCPPort)
	proxyURL := "http://" + proxyAddr
	mcpURL := "http://" + mcpAddr + "/mcp"

	internalServers := []*http.Server{
		startInternalHTTP(proxyAddr, proxySrv),
		startInternalHTTP(mcpAddr, mcpSrv),
	}

	coord := engine.NewCoordinator(
		cfg, st, leases, bus,
		proxyURL, mcpURL,
		engine.NewCodexAdapter(cfg),
		engine.NewAntigravityAdapter(cfg),
		engine.NewClaudeAdapter(cfg),
		engine.NewGrokAdapter(cfg),
	)

	webFS := resolveWebFS(cfg.WorkDir)
	handler := server.NewHTTPHandler(cfg, st, authSvc, sbMgr, coord, bus, webFS)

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
		log.Printf("Zeno v2 shutting down gracefully...")

		shutCtx, c1 := context.WithTimeout(context.Background(), 5*time.Second)
		_ = httpSrv.Shutdown(shutCtx)
		for _, srv := range internalServers {
			if srv != nil {
				_ = srv.Shutdown(shutCtx)
			}
		}
		c1()

		coord.Shutdown()

		freezeCtx, c2 := context.WithTimeout(context.Background(), 20*time.Second)
		sbMgr.Shutdown(freezeCtx)
		c2()
	}()

	log.Printf("Zeno v2 listening on %s (data=%s, desktop=%s, max_warm=%d, codex=%v, antigravity=%v, claude=%v, grok=%v)",
		cfg.ListenAddr, cfg.DataDir, cfg.DesktopImage, cfg.MaxWarmSandboxes,
		coord.AdapterAvailable("codex"), coord.AdapterAvailable("antigravity"), coord.AdapterAvailable("claude"), coord.AdapterAvailable("grok"),
	)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http serve: %v", err)
	}
	<-shutdownDone
	log.Printf("Zeno v2 stopped cleanly.")
}

func startInternalHTTP(addr string, h http.Handler) *http.Server {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("internal listen %s failed: %v", addr, err)
		return nil
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("internal serve %s: %v", addr, err)
		}
	}()
	return srv
}

func resolveWebFS(workDir string) fs.FS {
	if embedded := server.EmbeddedDist(); embedded != nil {
		return embedded
	}
	diskDist := filepath.Join(workDir, "internal", "server", "dist")
	if st, err := os.Stat(filepath.Join(diskDist, "index.html")); err == nil && !st.IsDir() {
		return os.DirFS(diskDist)
	}
	return nil
}

func resolveWorkDir() string {
	if cwd, err := os.Getwd(); err == nil {
		if _, err := os.Stat(filepath.Join(cwd, "go.mod")); err == nil {
			return cwd
		}
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, candidate := range []string{dir, filepath.Dir(dir)} {
			if _, err := os.Stat(filepath.Join(candidate, "go.mod")); err == nil {
				return candidate
			}
		}
	}
	cwd, _ := os.Getwd()
	return cwd
}

func ensureLoopbackNoProxy() {
	const required = "127.0.0.1,localhost,::1"
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		cur := strings.TrimSpace(os.Getenv(key))
		if cur == "" {
			_ = os.Setenv(key, required)
			continue
		}
		if !strings.Contains(","+cur+",", ",127.0.0.1,") {
			_ = os.Setenv(key, required+","+cur)
		}
	}
}
