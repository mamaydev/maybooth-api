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
		roomStore     httpapi.RoomStore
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
			roomStore = store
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
		Logger:            logger,
		Catalog:           catalogStore,
		Feedback:          feedbackStore,
		TrustedProxies:    trustedProxies,
		Rooms:             roomStore,
		RoomMediaDir:      os.Getenv("ROOM_MEDIA_DIR"),
		RoomPolicyVersion: os.Getenv("ROOM_POLICY_VERSION"),
		PublicOrigin:      os.Getenv("PUBLIC_ORIGIN"),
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

	applyPositiveIntEnv("ROOM_CREATE_RATE_LIMIT", &cfg.RoomCreateRateLimit, logger)
	applyDurationEnv("ROOM_CREATE_RATE_WINDOW", &cfg.RoomCreateRateWindow, logger)
	applyPositiveIntEnv("ROOM_JOIN_RATE_LIMIT", &cfg.RoomJoinRateLimit, logger)
	applyDurationEnv("ROOM_JOIN_RATE_WINDOW", &cfg.RoomJoinRateWindow, logger)
	applyPositiveIntEnv("ROOM_JOIN_FAILURE_LIMIT", &cfg.RoomJoinFailureLimit, logger)
	applyDurationEnv("ROOM_JOIN_FAILURE_WINDOW", &cfg.RoomJoinFailureWindow, logger)
	applyPositiveIntEnv("ROOM_FRAME_RATE_LIMIT", &cfg.RoomFrameRateLimit, logger)
	applyDurationEnv("ROOM_FRAME_RATE_WINDOW", &cfg.RoomFrameRateWindow, logger)
	applyPositiveIntEnv("ROOM_EVENT_TICKET_RATE_LIMIT", &cfg.RoomEventTicketRateLimit, logger)
	applyDurationEnv("ROOM_EVENT_TICKET_RATE_WINDOW", &cfg.RoomEventTicketRateWindow, logger)
	applyDurationEnv("ROOM_WAITING_TTL", &cfg.RoomWaitingTTL, logger)
	applyDurationEnv("ROOM_CAPTURE_WINDOW", &cfg.RoomCaptureWindow, logger)
	applyDurationEnv("ROOM_MEDIA_TTL", &cfg.RoomMediaTTL, logger)
	applyDurationEnv("ROOM_CLEANUP_INTERVAL", &cfg.RoomCleanupInterval, logger)

	handler := httpapi.NewHandler(cfg)
	server := &http.Server{
		Addr:              httpapi.ListenAddr(),
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go handler.RunRoomCleanup(ctx)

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
		handler.CloseRoomEvents()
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

func applyPositiveIntEnv(name string, target *int, logger *slog.Logger) {
	raw := os.Getenv(name)
	if raw == "" {
		return
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		logger.Warn(name + " invalid, memakai nilai bawaan")
		return
	}
	*target = value
}

func applyDurationEnv(name string, target *time.Duration, logger *slog.Logger) {
	raw := os.Getenv(name)
	if raw == "" {
		return
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		logger.Warn(name + " invalid, memakai nilai bawaan")
		return
	}
	*target = value
}
