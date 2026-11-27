// Application entry point. It only wires the layers together: config, store, service, handler and server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"dev-toolkit-go/referral-workbench/internal/config"
	"dev-toolkit-go/referral-workbench/internal/handler"
	"dev-toolkit-go/referral-workbench/internal/service"
	"dev-toolkit-go/referral-workbench/internal/store"
)

// shutdownTimeout bounds in-flight requests during shutdown.
const shutdownTimeout = 10 * time.Second

func main() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid configuration:", err)
		os.Exit(1)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	}))

	slog.SetDefault(logger)

	if err := run(cfg, logger); err != nil {
		logger.Error("server stopped with error", "error", err)
		os.Exit(1)
	}
}

func run(cfg config.Config, log *slog.Logger) error {
	// Stop on Ctrl+C or SIGTERM (what Kubernetes sends when it stops a Pod).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Info("starting", "addr", cfg.Addr, "log_level", cfg.LogLevel.String())

	// golang-migrate takes a database lock, When multiple server instances start at the same time,
	// only the first one applies the database updates while the rest safely skip them.
	log.Info("applying database migrations")
	if err := store.Migrate(cfg.DatabaseURL); err != nil {
		return err
	}
	log.Info("database migrations up to date")

	// Redis is a cache for data that can be rebuilt, so this does not connect: the app starts and serves without it.
	cache, err := store.OpenCache(cfg.RedisURL)
	if err != nil {
		return err
	}
	defer func() { _ = cache.Close() }()
	log.Info("worklist cache configured", "ttl", cfg.WorklistCacheTTL.String())

	store, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer store.Close()

	if cfg.EnableAdmin {
		log.Warn("admin endpoints are enabled: POST /admin/seed and /admin/reset need no credential and delete data; use only for local and test environments")
	}

	svc := service.New(store, cache, cfg.WorklistCacheTTL, log)
	server := &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler.New(cfg, svc, log).Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("server starting", "addr", server.Addr, "platform", cfg.PlatformBaseURL, "admin_enabled", cfg.EnableAdmin)
		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Info("shutdown signal received")
	}

	// Give the server time to finish active requests during shutdown.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	log.Info("server stopped")
	return nil
}
