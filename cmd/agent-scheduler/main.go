package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/zzz/agent-scheduler/internal/runner"
	"github.com/zzz/agent-scheduler/internal/scheduler"
	"github.com/zzz/agent-scheduler/internal/server"
	"github.com/zzz/agent-scheduler/internal/store"
)

func main() {
	defaultAddr := envOrDefault("AGENT_SCHEDULER_ADDR", "127.0.0.1:8787")
	defaultDataDir := envOrDefault("AGENT_SCHEDULER_DATA_DIR", defaultUserDataDir())
	defaultPiBin := envOrDefault("AGENT_SCHEDULER_PI_BIN", "pi")

	addr := flag.String("addr", defaultAddr, "HTTP listen address (default 127.0.0.1:8787)")
	dataDir := flag.String("data-dir", defaultDataDir, "Directory for jobs.json and run logs")
	piBin := flag.String("pi-bin", defaultPiBin, "Path or command name for the Pi CLI binary")
	seed := flag.Bool("seed", true, "Seed a disabled example reflection job if no jobs exist yet")
	flag.Parse()

	logger := log.New(os.Stdout, "", log.LstdFlags)

	resolvedDataDir := runner.ExpandPath(*dataDir)
	st, err := store.Open(resolvedDataDir)
	if err != nil {
		logger.Fatalf("open store at %s: %v", resolvedDataDir, err)
	}
	if *seed {
		if err := st.SeedDefaultJobs(); err != nil {
			logger.Printf("warning: failed to seed starter job: %v", err)
		}
	}

	r := runner.New(*piBin, st)
	sched := scheduler.New(st, r, logger)
	sched.Start()

	srv := server.New(st, r, sched)
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Printf("agent-scheduler listening on http://%s (data: %s, pi: %s)", *addr, resolvedDataDir, *piBin)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		sched.Stop()
		logger.Fatalf("http server error: %v", err)
	case sig := <-sigCh:
		logger.Printf("received %s, shutting down...", sig)
	}

	sched.Stop()

	if active := r.ActiveCount(); active > 0 {
		logger.Printf("canceling %d active run(s)...", active)
		r.CancelAll()
		waitCtx, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
		_ = r.WaitAll(waitCtx)
		cancelWait()
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		logger.Printf("http shutdown error: %v", err)
	}
	logger.Printf("shutdown complete")
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func defaultUserDataDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		return filepath.Join(xdg, "agent-scheduler")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "share", "agent-scheduler")
	}
	return "./data"
}
