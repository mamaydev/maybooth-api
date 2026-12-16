package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestHealthzContract(t *testing.T) {
	t.Parallel()

	request := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	response := httptest.NewRecorder()

	NewHandler(Config{Logger: discardLogger()}).ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := response.Header().Get("X-Request-ID"); got == "" {
		t.Fatal("X-Request-ID kosong")
	}

	var payload map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response is not valid JSON: %v (body %q)", err, response.Body.String())
	}
	if len(payload) != 1 || payload["status"] != "ok" {
		t.Fatalf("payload = %#v, want map[status:ok]", payload)
	}
}

func TestHealthzRejectsNonGet(t *testing.T) {
	t.Parallel()

	request := httptest.NewRequest(http.MethodPost, "/healthz", nil)
	response := httptest.NewRecorder()

	NewHandler(Config{Logger: discardLogger()}).ServeHTTP(response, request)

	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
}

func TestUnknownRouteIsNotFound(t *testing.T) {
	t.Parallel()

	request := httptest.NewRequest(http.MethodGet, "/api/v1/tidak-ada", nil)
	response := httptest.NewRecorder()

	NewHandler(Config{Logger: discardLogger()}).ServeHTTP(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNotFound)
	}
}

func TestListenAddrDefaultsToLoopback(t *testing.T) {
	t.Setenv("HOST", "")
	t.Setenv("PORT", "")

	if got := ListenAddr(); got != "127.0.0.1:8080" {
		t.Fatalf("ListenAddr() = %q, want 127.0.0.1:8080", got)
	}
}

func TestListenAddrUsesEnvironment(t *testing.T) {
	t.Setenv("HOST", "127.0.0.1")
	t.Setenv("PORT", "19090")

	if got := ListenAddr(); got != "127.0.0.1:19090" {
		t.Fatalf("ListenAddr() = %q, want 127.0.0.1:19090", got)
	}
}
