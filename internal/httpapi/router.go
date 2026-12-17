package httpapi

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"
)

// CatalogLister menyediakan item katalog yang sudah terbit.
type CatalogLister interface {
	ListPublished(ctx context.Context) ([]CatalogItem, error)
}

// FeedbackStore menyimpan masukan dan mengembalikan ID baris.
type FeedbackStore interface {
	InsertFeedback(ctx context.Context, input FeedbackInput) (string, error)
}

// Config mengatur handler HTTP. Field nol memakai nilai bawaan yang aman.
type Config struct {
	Logger             *slog.Logger
	Catalog            CatalogLister
	Feedback           FeedbackStore
	FeedbackRateLimit  int
	FeedbackRateWindow time.Duration
	TrustedProxies     []*net.IPNet
	Now                func() time.Time

	Rooms                     RoomStore
	RoomMediaDir              string
	RoomPolicyVersion         string
	RoomWaitingTTL            time.Duration
	RoomCaptureWindow         time.Duration
	RoomMediaTTL              time.Duration
	RoomCleanupInterval       time.Duration
	RoomCreateRateLimit       int
	RoomCreateRateWindow      time.Duration
	RoomJoinRateLimit         int
	RoomJoinRateWindow        time.Duration
	RoomJoinFailureLimit      int
	RoomJoinFailureWindow     time.Duration
	RoomFrameRateLimit        int
	RoomFrameRateWindow       time.Duration
	RoomEventTicketRateLimit  int
	RoomEventTicketRateWindow time.Duration
	PublicOrigin              string
}

const (
	defaultRoomPolicyVersion         = "2026-12-16"
	defaultRoomWaitingTTL            = 30 * time.Minute
	defaultRoomCaptureWindow         = 30 * time.Second
	defaultRoomMediaTTL              = 15 * time.Minute
	defaultRoomCleanupInterval       = 30 * time.Second
	defaultRoomCreateRateLimit       = 5
	defaultRoomCreateRateWindow      = 10 * time.Minute
	defaultRoomJoinRateLimit         = 20
	defaultRoomJoinRateWindow        = time.Minute
	defaultRoomJoinFailureLimit      = 10
	defaultRoomJoinFailureWindow     = time.Minute
	defaultRoomFrameRateLimit        = 10
	defaultRoomFrameRateWindow       = time.Minute
	defaultRoomEventTicketRateLimit  = 30
	defaultRoomEventTicketRateWindow = time.Minute
)

type api struct {
	cfg Config

	limiter                *rateLimiter
	roomCreateLimiter      *rateLimiter
	roomJoinLimiter        *rateLimiter
	roomJoinFailureLimiter *rateLimiter
	roomFrameLimiter       *rateLimiter
	roomTicketLimiter      *rateLimiter
	hub                    *wsHub
	media                  *mediaStore
	tickets                *ticketStore
}

// Handler membungkus router HTTP dan menyediakan job latar room.
type Handler struct {
	handler http.Handler
	api     *api
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.handler.ServeHTTP(w, r)
}

// CloseRoomEvents menutup seluruh koneksi WebSocket room saat proses berhenti.
func (h *Handler) CloseRoomEvents() {
	if h == nil || h.api == nil || h.api.hub == nil {
		return
	}
	h.api.hub.closeAll()
}

type requestInfo struct {
	RequestID string
	ErrorCode string
	Fields    []string
}

type requestInfoKey struct{}

// NewHandler mengembalikan router API Maybooth untuk konfigurasi yang diberikan.
func NewHandler(cfg Config) *Handler {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.FeedbackRateLimit <= 0 {
		cfg.FeedbackRateLimit = defaultFeedbackRateLimit
	}
	if cfg.FeedbackRateWindow <= 0 {
		cfg.FeedbackRateWindow = defaultFeedbackRateWindow
	}
	if cfg.RoomPolicyVersion == "" {
		cfg.RoomPolicyVersion = defaultRoomPolicyVersion
	}
	if cfg.RoomWaitingTTL <= 0 {
		cfg.RoomWaitingTTL = defaultRoomWaitingTTL
	}
	if cfg.RoomCaptureWindow <= 0 {
		cfg.RoomCaptureWindow = defaultRoomCaptureWindow
	}
	if cfg.RoomMediaTTL <= 0 {
		cfg.RoomMediaTTL = defaultRoomMediaTTL
	}
	if cfg.RoomCleanupInterval <= 0 {
		cfg.RoomCleanupInterval = defaultRoomCleanupInterval
	}
	if cfg.RoomCreateRateLimit <= 0 {
		cfg.RoomCreateRateLimit = defaultRoomCreateRateLimit
	}
	if cfg.RoomCreateRateWindow <= 0 {
		cfg.RoomCreateRateWindow = defaultRoomCreateRateWindow
	}
	if cfg.RoomJoinRateLimit <= 0 {
		cfg.RoomJoinRateLimit = defaultRoomJoinRateLimit
	}
	if cfg.RoomJoinRateWindow <= 0 {
		cfg.RoomJoinRateWindow = defaultRoomJoinRateWindow
	}
	if cfg.RoomJoinFailureLimit <= 0 {
		cfg.RoomJoinFailureLimit = defaultRoomJoinFailureLimit
	}
	if cfg.RoomJoinFailureWindow <= 0 {
		cfg.RoomJoinFailureWindow = defaultRoomJoinFailureWindow
	}
	if cfg.RoomFrameRateLimit <= 0 {
		cfg.RoomFrameRateLimit = defaultRoomFrameRateLimit
	}
	if cfg.RoomFrameRateWindow <= 0 {
		cfg.RoomFrameRateWindow = defaultRoomFrameRateWindow
	}
	if cfg.RoomEventTicketRateLimit <= 0 {
		cfg.RoomEventTicketRateLimit = defaultRoomEventTicketRateLimit
	}
	if cfg.RoomEventTicketRateWindow <= 0 {
		cfg.RoomEventTicketRateWindow = defaultRoomEventTicketRateWindow
	}

	a := &api{
		cfg:                    cfg,
		limiter:                newRateLimiter(cfg.FeedbackRateLimit, cfg.FeedbackRateWindow, cfg.Now),
		roomCreateLimiter:      newRateLimiter(cfg.RoomCreateRateLimit, cfg.RoomCreateRateWindow, cfg.Now),
		roomJoinLimiter:        newRateLimiter(cfg.RoomJoinRateLimit, cfg.RoomJoinRateWindow, cfg.Now),
		roomJoinFailureLimiter: newRateLimiter(cfg.RoomJoinFailureLimit, cfg.RoomJoinFailureWindow, cfg.Now),
		roomFrameLimiter:       newRateLimiter(cfg.RoomFrameRateLimit, cfg.RoomFrameRateWindow, cfg.Now),
		roomTicketLimiter:      newRateLimiter(cfg.RoomEventTicketRateLimit, cfg.RoomEventTicketRateWindow, cfg.Now),
		hub:                    newWSHub(),
		media:                  newMediaStore(cfg.RoomMediaDir),
		tickets:                newTicketStore(cfg.Now),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealthz)
	mux.HandleFunc("GET /api/v1/catalog", a.handleCatalog)
	mux.HandleFunc("POST /api/v1/feedback", a.handleFeedback)

	mux.HandleFunc("POST /api/v1/rooms", a.handleCreateRoom)
	mux.HandleFunc("POST /api/v1/rooms/{id}/join", a.handleJoinRoom)
	mux.HandleFunc("GET /api/v1/rooms/{id}", a.handleGetRoom)
	mux.HandleFunc("DELETE /api/v1/rooms/{id}", a.handleDeleteRoom)
	mux.HandleFunc("POST /api/v1/rooms/{id}/consent", a.handleConsent)
	mux.HandleFunc("PATCH /api/v1/rooms/{id}/settings", a.handleSettings)
	mux.HandleFunc("POST /api/v1/rooms/{id}/ready", a.handleReady)
	mux.HandleFunc("POST /api/v1/rooms/{id}/start", a.handleStart)
	mux.HandleFunc("POST /api/v1/rooms/{id}/frames", a.handleUploadFrame)
	mux.HandleFunc("GET /api/v1/rooms/{id}/frames/{frameId}/content", a.handleFrameContent)
	mux.HandleFunc("POST /api/v1/rooms/{id}/events-ticket", a.handleEventsTicket)
	mux.HandleFunc("GET /api/v1/rooms/{id}/events", a.handleRoomEvents)

	return &Handler{handler: withRequestLogging(cfg.Logger, mux), api: a}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	conn, buf, err := hijacker.Hijack()
	if err == nil && r.status == 0 {
		r.status = http.StatusSwitchingProtocols
	}
	return conn, buf, err
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(body []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(body)
}

func routeLabel(path string) string {
	switch path {
	case "/healthz", "/api/v1/catalog", "/api/v1/feedback", "/api/v1/rooms":
		return path
	}
	if strings.HasPrefix(path, "/api/v1/rooms/") {
		parts := strings.Split(strings.TrimPrefix(path, "/api/v1/rooms/"), "/")
		switch len(parts) {
		case 1:
			if parts[0] != "" {
				return "/api/v1/rooms/{id}"
			}
		case 2:
			switch parts[1] {
			case "join", "consent", "settings", "ready", "start", "frames", "events-ticket", "events":
				return "/api/v1/rooms/{id}/" + parts[1]
			}
		case 4:
			if parts[1] == "frames" && parts[3] == "content" {
				return "/api/v1/rooms/{id}/frames/{frameId}/content"
			}
		}
	}
	return "other"
}

func newRequestID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return time.Now().UTC().Format("20060102150405.000000000")
}

func withRequestLogging(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := newRequestID()
		info := &requestInfo{RequestID: requestID}
		w.Header().Set("X-Request-ID", requestID)

		rec := &statusRecorder{ResponseWriter: w}
		start := time.Now()
		ctx := context.WithValue(r.Context(), requestInfoKey{}, info)
		next.ServeHTTP(rec, r.WithContext(ctx))

		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		attrs := []any{
			"request_id", requestID,
			"method", r.Method,
			"route", routeLabel(r.URL.Path),
			"status", status,
			"duration_ms", time.Since(start).Milliseconds(),
		}
		if info.ErrorCode != "" {
			attrs = append(attrs, "error_code", info.ErrorCode)
		}
		if len(info.Fields) > 0 {
			attrs = append(attrs, "fields", strings.Join(info.Fields, ","))
		}
		logger.Info("http_request", attrs...)
	})
}

type errorEnvelope struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

func setJSONHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func recordErrorInfo(r *http.Request, code string, details map[string]any) {
	info, ok := r.Context().Value(requestInfoKey{}).(*requestInfo)
	if !ok || info == nil {
		return
	}
	info.ErrorCode = code
	if fields, ok := details["fields"].(map[string]string); ok && len(fields) > 0 {
		names := make([]string, 0, len(fields))
		for name := range fields {
			names = append(names, name)
		}
		sort.Strings(names)
		info.Fields = names
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	setJSONHeaders(w)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	recordErrorInfo(r, code, details)
	body, err := json.Marshal(errorEnvelope{Error: errorDetail{
		Code:    code,
		Message: message,
		Details: details,
	}})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	setJSONHeaders(w)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
