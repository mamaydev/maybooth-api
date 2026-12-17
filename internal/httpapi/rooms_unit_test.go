package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"
)

func TestRoomEndpointsUnavailableWithoutStore(t *testing.T) {
	handler := NewHandler(Config{Logger: discardLogger()})
	roomID := "11111111-1111-4111-8111-111111111111"
	frameID := "22222222-2222-4222-8222-222222222222"
	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/rooms"},
		{http.MethodPost, "/api/v1/rooms/" + roomID + "/join"},
		{http.MethodGet, "/api/v1/rooms/" + roomID},
		{http.MethodDelete, "/api/v1/rooms/" + roomID},
		{http.MethodPost, "/api/v1/rooms/" + roomID + "/consent"},
		{http.MethodPatch, "/api/v1/rooms/" + roomID + "/settings"},
		{http.MethodPost, "/api/v1/rooms/" + roomID + "/ready"},
		{http.MethodPost, "/api/v1/rooms/" + roomID + "/start"},
		{http.MethodPost, "/api/v1/rooms/" + roomID + "/frames"},
		{http.MethodGet, "/api/v1/rooms/" + roomID + "/frames/" + frameID + "/content"},
		{http.MethodPost, "/api/v1/rooms/" + roomID + "/events-ticket"},
		{http.MethodGet, "/api/v1/rooms/" + roomID + "/events?ticket=abc"},
	}
	for _, tc := range cases {
		request := httptest.NewRequest(tc.method, tc.path, nil)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s: status = %d, want 503", tc.method, tc.path, response.Code)
		}
		if got := response.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s %s: Cache-Control = %q", tc.method, tc.path, got)
		}
		if response.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s %s: X-Request-ID kosong", tc.method, tc.path)
		}
		var payload errorEnvelope
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatalf("%s %s: body bukan JSON: %v", tc.method, tc.path, err)
		}
		if payload.Error.Code != "room_unavailable" {
			t.Fatalf("%s %s: code = %q, want room_unavailable", tc.method, tc.path, payload.Error.Code)
		}
	}

	health := httptest.NewRecorder()
	handler.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code != http.StatusOK {
		t.Fatalf("/healthz tanpa store: status = %d, want 200", health.Code)
	}
}

func TestNewUUIDFormat(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		id, err := newUUID()
		if err != nil {
			t.Fatalf("newUUID error: %v", err)
		}
		if !isUUID(id) {
			t.Fatalf("newUUID menghasilkan %q yang tidak sesuai pola UUID", id)
		}
		if id[14] != '4' {
			t.Fatalf("UUID %q bukan versi 4", id)
		}
		if seen[id] {
			t.Fatalf("UUID duplikat %q", id)
		}
		seen[id] = true
	}
}

func TestInviteCodeContract(t *testing.T) {
	for i := 0; i < 50; i++ {
		code, err := newInviteCode()
		if err != nil {
			t.Fatalf("newInviteCode error: %v", err)
		}
		if len(code) != inviteCodeLength {
			t.Fatalf("panjang kode = %d, want %d", len(code), inviteCodeLength)
		}
		for _, r := range code {
			if !strings.ContainsRune(inviteCodeAlphabet, r) {
				t.Fatalf("kode %q memakai karakter di luar alfabet: %q", code, r)
			}
		}
	}
}

func TestValidateDisplayName(t *testing.T) {
	valid := []struct {
		raw  string
		want string
	}{
		{"  Alya  ", "Alya"},
		{"Budi Santoso", "Budi Santoso"},
		{"Rene\u0301", norm.NFC.String("Rene\u0301")},
		{strings.Repeat("a", 24), strings.Repeat("a", 24)},
		{"Alya 2", "Alya 2"},
	}
	for _, tc := range valid {
		got, code := validateDisplayName(tc.raw)
		if code != "" {
			t.Fatalf("validateDisplayName(%q) code = %q, want valid", tc.raw, code)
		}
		if got != tc.want {
			t.Fatalf("validateDisplayName(%q) = %q, want %q", tc.raw, got, tc.want)
		}
		if got != norm.NFC.String(strings.TrimSpace(tc.raw)) {
			t.Fatalf("nama %q tidak dinormalisasi NFC/trim", got)
		}
	}

	invalid := []struct {
		raw  string
		want string
	}{
		{"", "required"},
		{"   ", "required"},
		{"A", "too_short"},
		{"\u00e9", "too_short"},
		{strings.Repeat("a", 25), "too_long"},
		{"Alya\x00", "invalid"},
		{"Alya\nPutri", "invalid"},
		{"Alya\tPutri", "invalid"},
		{"bangsat", "blocked"},
		{"Anjing", "blocked"},
		{"dasar goblok", "blocked"},
		{"fuck you", "blocked"},
		{"asshole", "blocked"},
	}
	for _, tc := range invalid {
		got, code := validateDisplayName(tc.raw)
		if code != tc.want || got != "" {
			t.Fatalf("validateDisplayName(%q) = (%q, %q), want (\"\", %q)", tc.raw, got, code, tc.want)
		}
	}
}

func TestOriginPatterns(t *testing.T) {
	if got := originPatterns(""); got != nil {
		t.Fatalf("originPatterns(\"\") = %#v, want nil", got)
	}
	patterns := originPatterns("https://booth.example.com")
	if len(patterns) != 2 || patterns[0] != "booth.example.com" || patterns[1] != "https://booth.example.com" {
		t.Fatalf("originPatterns = %#v", patterns)
	}
}

func TestNormalizeFrameImage(t *testing.T) {
	jpegData := testJPEG(t, 640, 480)
	normalized, width, height, err := normalizeFrameImage(jpegData, "image/jpeg")
	if err != nil {
		t.Fatalf("normalize JPEG: %v", err)
	}
	if width != 640 || height != 480 || len(normalized) == 0 {
		t.Fatalf("hasil normalisasi = %dx%d (%d byte)", width, height, len(normalized))
	}

	pngData := testPNG(t, 2400, 1600)
	normalized, width, height, err = normalizeFrameImage(pngData, "image/png")
	if err != nil {
		t.Fatalf("normalize PNG: %v", err)
	}
	if width != 1600 || height != 1067 {
		t.Fatalf("dimensi setelah resize = %dx%d, want 1600x1067", width, height)
	}

	if _, _, _, err := normalizeFrameImage(jpegData, "image/png"); err != errInvalidFrame {
		t.Fatalf("MIME tidak cocok: err = %v, want errInvalidFrame", err)
	}
	if _, _, _, err := normalizeFrameImage(testJPEG(t, 120, 120), "image/jpeg"); err != errInvalidFrame {
		t.Fatalf("dimensi terlalu kecil: err = %v, want errInvalidFrame", err)
	}
	if _, _, _, err := normalizeFrameImage([]byte("bukan gambar"), "image/jpeg"); err != errInvalidFrame {
		t.Fatalf("data bukan gambar: err = %v, want errInvalidFrame", err)
	}
}

func TestRateLimiterPeekConsume(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	limiter := newRateLimiter(2, time.Minute, clock.Now)
	if ok, _ := limiter.peek("ip"); !ok {
		t.Fatal("peek awal harus diizinkan")
	}
	limiter.consume("ip")
	limiter.consume("ip")
	if ok, retry := limiter.peek("ip"); ok || retry != 60 {
		t.Fatalf("peek setelah kuota habis = (%v, %d), want (false, 60)", ok, retry)
	}
	if ok, retry := limiter.allow("ip"); ok || retry != 60 {
		t.Fatalf("allow setelah kuota habis = (%v, %d), want (false, 60)", ok, retry)
	}
	clock.Advance(time.Minute)
	if ok, _ := limiter.allow("ip"); !ok {
		t.Fatal("allow setelah jendela lewat harus diizinkan")
	}
}
