package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nathanctay/warden/internal/api"
	"github.com/nathanctay/warden/internal/engine"
	"github.com/nathanctay/warden/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

func run() error {
	workflows := flag.String("workflows", "workflows", "directory of workflow YAML definitions")
	dbPath := flag.String("db", "warden.db", "SQLite database path")
	migrations := flag.String("migrations", "migrations", "SQL migrations directory")
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	flag.Parse()

	st, err := store.Open(*dbPath, *migrations)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	defs, err := engine.LoadDir(*workflows)
	if err != nil {
		return fmt.Errorf("load workflows: %w", err)
	}

	eng, err := engine.New(st, defs, engine.DemoGuards(), nil)
	if err != nil {
		return fmt.Errorf("new engine: %w", err)
	}

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           api.NewServer(eng, st).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("warden listening on %s (workflows=%s db=%s)", *addr, *workflows, *dbPath)
		err := httpSrv.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown: %w", err)
		}
		return <-errCh
	case err := <-errCh:
		return err
	}
}
