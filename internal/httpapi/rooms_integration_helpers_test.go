package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *testClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

type safeBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func testJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x*7 + width) % 256),
				G: uint8((y*5 + height) % 256),
				B: uint8((x + y + width + height) % 256),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode JPEG: %v", err)
	}
	return buf.Bytes()
}

func testPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	fill := color.RGBA{R: 120, G: 170, B: 210, A: 255}
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	return buf.Bytes()
}

type roomEnv struct {
	t        *testing.T
	pool     *pgxpool.Pool
	store    *PostgresStore
	handler  *Handler
	server   *httptest.Server
	mediaDir string
	clock    *testClock
	logs     *safeBuffer
	cfg      Config
}

func newRoomEnv(t *testing.T, mutate func(*Config)) *roomEnv {
	t.Helper()
	pool := openIntegrationPool(t)
	if _, err := pool.Exec(context.Background(), `TRUNCATE rooms CASCADE`); err != nil {
		t.Fatalf("truncate rooms: %v", err)
	}
	mediaDir := t.TempDir()
	clock := &testClock{now: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
	logs := &safeBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	store := NewPostgresStore(pool)
	cfg := Config{
		Logger:            logger,
		Catalog:           store,
		Feedback:          store,
		Rooms:             store,
		RoomMediaDir:      mediaDir,
		RoomPolicyVersion: "2026-12-16",
		Now:               clock.Now,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	handler := NewHandler(cfg)
	server := httptest.NewServer(handler)
	env := &roomEnv{
		t:        t,
		pool:     pool,
		store:    store,
		handler:  handler,
		server:   server,
		mediaDir: mediaDir,
		clock:    clock,
		logs:     logs,
		cfg:      cfg,
	}
	t.Cleanup(func() {
		server.Close()
		_, _ = pool.Exec(context.Background(), `TRUNCATE rooms CASCADE`)
	})
	return env
}

func (e *roomEnv) doRaw(method, path, token string, body []byte, contentType string, extra map[string]string) (int, http.Header, []byte) {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, e.server.URL+path, reader)
	if err != nil {
		e.t.Fatalf("new request %s %s: %v", method, path, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for key, value := range extra {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("membaca respons %s %s: %v", method, path, err)
	}
	return resp.StatusCode, resp.Header, data
}

func (e *roomEnv) doJSON(method, path, token string, payload any, extra map[string]string) (int, http.Header, []byte) {
	e.t.Helper()
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			e.t.Fatalf("marshal request: %v", err)
		}
	}
	return e.doRaw(method, path, token, body, "application/json", extra)
}

func decodeErrorBody(t *testing.T, body []byte) errorDetail {
	t.Helper()
	var payload errorEnvelope
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("body galat bukan JSON: %v (body %s)", err, string(body))
	}
	return payload.Error
}

func fieldErrorCode(t *testing.T, detail errorDetail, field string) string {
	t.Helper()
	fields, ok := detail.Details["fields"].(map[string]any)
	if !ok {
		t.Fatalf("details.fields tidak ada: %#v", detail.Details)
	}
	value, _ := fields[field].(string)
	return value
}

func consentBody(policyVersion string) map[string]any {
	return map[string]any{"accepted": true, "policy_version": policyVersion}
}

func (e *roomEnv) createRoom(capacity int, name, policy string) (int, createRoomResponse, []byte) {
	e.t.Helper()
	payload := map[string]any{
		"capacity":     capacity,
		"display_name": name,
		"consent":      consentBody(policy),
	}
	status, _, raw := e.doJSON(http.MethodPost, "/api/v1/rooms", "", payload, nil)
	var parsed createRoomResponse
	if status >= 200 && status < 300 {
		if err := json.Unmarshal(raw, &parsed); err != nil {
			e.t.Fatalf("decode create room: %v (body %s)", err, string(raw))
		}
	}
	return status, parsed, raw
}

func (e *roomEnv) mustCreateRoom(capacity int, name string) createRoomResponse {
	e.t.Helper()
	status, parsed, raw := e.createRoom(capacity, name, "2026-12-16")
	if status != http.StatusCreated {
		e.t.Fatalf("create room status = %d, want 201 (body %s)", status, string(raw))
	}
	return parsed
}

func (e *roomEnv) joinRoom(roomID, code, name, policy string) (int, joinRoomResponse, []byte) {
	e.t.Helper()
	payload := map[string]any{
		"code":         code,
		"display_name": name,
		"consent":      consentBody(policy),
	}
	status, _, raw := e.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/join", "", payload, nil)
	var parsed joinRoomResponse
	if status >= 200 && status < 300 {
		if err := json.Unmarshal(raw, &parsed); err != nil {
			e.t.Fatalf("decode join room: %v (body %s)", err, string(raw))
		}
	}
	return status, parsed, raw
}

func (e *roomEnv) mustJoinRoom(roomID, code, name string) joinRoomResponse {
	e.t.Helper()
	status, parsed, raw := e.joinRoom(roomID, code, name, "2026-12-16")
	if status != http.StatusCreated {
		e.t.Fatalf("join room status = %d, want 201 (body %s)", status, string(raw))
	}
	return parsed
}

func (e *roomEnv) getSnapshot(roomID, token string) snapshotResponse {
	e.t.Helper()
	status, _, raw := e.doJSON(http.MethodGet, "/api/v1/rooms/"+roomID, token, nil, nil)
	if status != http.StatusOK {
		e.t.Fatalf("GET snapshot status = %d (body %s)", status, string(raw))
	}
	var snap snapshotResponse
	if err := json.Unmarshal(raw, &snap); err != nil {
		e.t.Fatalf("decode snapshot: %v (body %s)", err, string(raw))
	}
	return snap
}

func (e *roomEnv) setReady(roomID, token string, ready bool) snapshotResponse {
	e.t.Helper()
	status, _, raw := e.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/ready", token, map[string]any{"ready": ready}, nil)
	if status != http.StatusOK {
		e.t.Fatalf("ready status = %d (body %s)", status, string(raw))
	}
	var snap snapshotResponse
	if err := json.Unmarshal(raw, &snap); err != nil {
		e.t.Fatalf("decode ready: %v", err)
	}
	return snap
}

func (e *roomEnv) startRoom(roomID, token string) snapshotResponse {
	e.t.Helper()
	status, _, raw := e.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/start", token, map[string]any{}, nil)
	if status != http.StatusOK {
		e.t.Fatalf("start status = %d (body %s)", status, string(raw))
	}
	var snap snapshotResponse
	if err := json.Unmarshal(raw, &snap); err != nil {
		e.t.Fatalf("decode start: %v", err)
	}
	return snap
}

func (e *roomEnv) uploadFrame(roomID, token, key, contentType string, body []byte) (int, frameUploadResponse, []byte) {
	e.t.Helper()
	extra := map[string]string{}
	if key != "" {
		extra["Idempotency-Key"] = key
	}
	status, _, raw := e.doRaw(http.MethodPost, "/api/v1/rooms/"+roomID+"/frames", token, body, contentType, extra)
	var parsed frameUploadResponse
	if status == http.StatusCreated || status == http.StatusOK {
		if err := json.Unmarshal(raw, &parsed); err != nil {
			e.t.Fatalf("decode frame upload: %v (body %s)", err, string(raw))
		}
	}
	return status, parsed, raw
}

func (e *roomEnv) issueTicket(roomID, token string) (int, eventsTicketResponse, []byte) {
	e.t.Helper()
	status, _, raw := e.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/events-ticket", token, map[string]any{}, nil)
	var parsed eventsTicketResponse
	if status == http.StatusCreated {
		if err := json.Unmarshal(raw, &parsed); err != nil {
			e.t.Fatalf("decode ticket: %v (body %s)", err, string(raw))
		}
	}
	return status, parsed, raw
}

func (e *roomEnv) mediaPath(roomID, frameID string) string {
	return filepath.Join(e.mediaDir, "rooms", roomID, frameID+".jpg")
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func decodeJPEGSize(t *testing.T, data []byte) (int, int) {
	t.Helper()
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || format != "jpeg" {
		t.Fatalf("data bukan JPEG valid: format=%q err=%v", format, err)
	}
	return config.Width, config.Height
}
