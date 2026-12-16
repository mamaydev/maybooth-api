package httpapi

import (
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
}

type api struct {
	cfg     Config
	limiter *rateLimiter
}

type requestInfo struct {
	RequestID string
	ErrorCode string
	Fields    []string
}

type requestInfoKey struct{}

// NewHandler mengembalikan router API Maybooth untuk konfigurasi yang diberikan.
func NewHandler(cfg Config) http.Handler {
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

	a := &api{
		cfg:     cfg,
		limiter: newRateLimiter(cfg.FeedbackRateLimit, cfg.FeedbackRateWindow, cfg.Now),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealthz)
	mux.HandleFunc("GET /api/v1/catalog", a.handleCatalog)
	mux.HandleFunc("POST /api/v1/feedback", a.handleFeedback)

	return withRequestLogging(cfg.Logger, mux)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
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
	case "/healthz", "/api/v1/catalog", "/api/v1/feedback":
		return path
	default:
		return "other"
	}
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
