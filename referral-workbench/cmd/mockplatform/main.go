// Command mockplatform serves the mock platform for local development. It listens on HOST and PORT
// (default 127.0.0.1:4010).
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"dev-toolkit-go/referral-workbench/internal/mockplatform"
	"dev-toolkit-go/referral-workbench/internal/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("mock platform stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	addr, err := web.ListenAddr(4010)
	if err != nil {
		return err
	}
	server := &http.Server{Addr: addr, Handler: web.Limit(mockplatform.NewHandler()), ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			slog.Warn("shutdown did not finish cleanly", "error", err)
		}
	}()

	slog.Info("mock platform listening", "addr", addr)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
