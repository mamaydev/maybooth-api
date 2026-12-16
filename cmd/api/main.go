// Command api menjalankan proses HTTP Maybooth.
//
// Proses menyajikan liveness internal, katalog publik, dan endpoint masukan.
// Database PostgreSQL dikonfigurasi lewat DATABASE_URL; tanpa variabel itu
// proses tetap hidup dan endpoint produk mengembalikan 503.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mamaydev/maybooth-api/internal/httpapi"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	var (
		catalogStore  httpapi.CatalogLister
		feedbackStore httpapi.FeedbackStore
	)
	if databaseURL := os.Getenv("DATABASE_URL"); databaseURL != "" {
		pool, err := pgxpool.New(context.Background(), databaseURL)
		if err != nil {
			logger.Error("database configuration invalid")
		} else {
			defer pool.Close()
			store := httpapi.NewPostgresStore(pool)
			catalogStore = store
			feedbackStore = store
		}
	}

	var trustedProxies []*net.IPNet
	if raw := os.Getenv("TRUSTED_PROXY_CIDRS"); raw != "" {
		parsed, err := httpapi.ParseTrustedProxyCIDRs(raw)
		if err != nil {
			logger.Error("TRUSTED_PROXY_CIDRS invalid")
			os.Exit(1)
		}
		trustedProxies = parsed
	}

	cfg := httpapi.Config{
		Logger:         logger,
		Catalog:        catalogStore,
		Feedback:       feedbackStore,
		TrustedProxies: trustedProxies,
	}
	if raw := os.Getenv("FEEDBACK_RATE_LIMIT"); raw != "" {
		if limit, err := strconv.Atoi(raw); err == nil && limit > 0 {
			cfg.FeedbackRateLimit = limit
		} else {
			logger.Warn("FEEDBACK_RATE_LIMIT invalid, memakai nilai bawaan")
		}
	}
	if raw := os.Getenv("FEEDBACK_RATE_WINDOW"); raw != "" {
		if window, err := time.ParseDuration(raw); err == nil && window > 0 {
			cfg.FeedbackRateWindow = window
		} else {
			logger.Warn("FEEDBACK_RATE_WINDOW invalid, memakai nilai bawaan")
		}
	}

	server := &http.Server{
		Addr:              httpapi.ListenAddr(),
		Handler:           httpapi.NewHandler(cfg),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	serverErr := make(chan error, 1)
	go func() {
		logger.Info("api listening", "addr", server.Addr)
		serverErr <- server.ListenAndServe()
	}()

	select {
	case err := <-serverErr:
		if !errors.Is(err, http.ErrServerClosed) {
			logger.Error("api stopped unexpectedly", "error", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("api shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			logger.Error("api shutdown failed", "error", err)
			os.Exit(1)
		}
		if err := <-serverErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("api stopped with error", "error", err)
			os.Exit(1)
		}
	}
}
