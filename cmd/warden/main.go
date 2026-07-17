package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nathanctay/warden/internal/api"
	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/scheduler"
	"github.com/nathanctay/warden/internal/store"
	"github.com/nathanctay/warden/internal/ui"
)

func main() {
	logger := log.New(os.Stderr, "", log.LstdFlags)
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(sigCtx, os.Args[1:], logger); err != nil {
		logger.Printf("warden: %v", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, logger *log.Logger) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	flags := flag.NewFlagSet("warden", flag.ContinueOnError)
	flags.SetOutput(logger.Writer())
	workflows := flags.String("workflows", "workflows", "directory of workflow YAML definitions")
	dbPath := flags.String("db", "warden.db", "SQLite database path")
	migrations := flags.String("migrations", "migrations", "SQL migrations directory")
	addr := flags.String("addr", "127.0.0.1:8080", "HTTP listen address")
	allowRemote := flags.Bool("allow-insecure-remote", false, "allow non-loopback listen addresses (trust-the-caller API)")
	if err := flags.Parse(args); err != nil {
		return err
	}

	if err := checkListenAddr(*addr, *allowRemote, logger); err != nil {
		return err
	}

	st, err := store.Open(*dbPath, *migrations)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		err := st.Close()
		logger.Printf("warden: store close result: %v", err)
	}()

	defs, err := engine.LoadDir(*workflows)
	if err != nil {
		return fmt.Errorf("load workflows: %w", err)
	}

	var eng *engine.Engine
	sched, err := scheduler.New(scheduler.Options{
		Handler: func(ctx context.Context, t scheduler.Timer) scheduler.Result {
			return breachOutcome(eng)(ctx, t)
		},
		Logger: logger,
	})
	if err != nil {
		return fmt.Errorf("new scheduler: %w", err)
	}

	eng, err = engine.New(st, defs, engine.DemoGuards(), nil, &slaReconciler{sched: sched, logger: logger}, logger)
	if err != nil {
		return fmt.Errorf("new engine: %w", err)
	}

	if err := rebuildSLATimers(ctx, st, eng, sched); err != nil {
		return fmt.Errorf("rebuild SLA timers: %w", err)
	}
	sched.Start()
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := sched.Stop(stopCtx)
		logger.Printf("warden: scheduler stop result: %v", err)
	}()

	httpSrv := &http.Server{
		Handler:           ui.Mount(api.NewServer(eng, st, logger).Handler()),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Printf("warden listening on %s (workflows=%s db=%s); case viewer at http://%s/", ln.Addr(), *workflows, *dbPath, ln.Addr())
		err := httpSrv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			_ = httpSrv.Close()
			<-errCh
			return fmt.Errorf("shutdown: %w", err)
		}
		return <-errCh
	case err := <-errCh:
		return err
	}
}

func checkListenAddr(addr string, allowRemote bool, logger *log.Logger) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("addr: %w", err)
	}
	if isLoopbackHost(host) {
		return nil
	}
	if allowRemote {
		if logger != nil {
			logger.Printf("warden: WARNING: listening on non-loopback address %s with trust-the-caller auth", addr)
		}
		return nil
	}
	return fmt.Errorf("refusing non-loopback listen address %q (use --allow-insecure-remote to override)", addr)
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(host)
	// Empty host (e.g. ":8080") binds all interfaces — not loopback.
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
