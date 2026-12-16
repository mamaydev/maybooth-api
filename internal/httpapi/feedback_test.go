package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const feedbackSentinel = "S5_SYNTHETIC_FEEDBACK_SENTINEL_9d7c"

func postFeedback(handler http.Handler, body, contentType, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/feedback", strings.NewReader(body))
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if remoteAddr != "" {
		request.RemoteAddr = remoteAddr
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func decodeError(t *testing.T, response *httptest.ResponseRecorder) errorEnvelope {
	t.Helper()
	var payload errorEnvelope
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("body galat bukan JSON valid: %v (body %q)", err, response.Body.String())
	}
	return payload
}

func TestFeedbackSuccess(t *testing.T) {
	store := &fakeFeedback{id: "feedback-id-1"}
	handler := NewHandler(Config{Logger: discardLogger(), Feedback: store})

	body := `{"category":" saran ","message":"  Tulisan sulit dibaca  ","contact":"  @pengguna  ","media_reference":"  desain klasik-kertas  "}`
	response := postFeedback(handler, body, "application/json; charset=utf-8", "198.51.100.10:4000", nil)

	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := response.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
	if response.Header().Get("X-Request-ID") == "" {
		t.Fatal("X-Request-ID kosong")
	}
	var payload feedbackResponse
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.ID != "feedback-id-1" || payload.Status != "received" {
		t.Fatalf("payload = %#v", payload)
	}
	if store.calls() != 1 {
		t.Fatalf("store calls = %d, want 1", store.calls())
	}
	input := store.inputs[0]
	if input.Category != "saran" || input.Message != "Tulisan sulit dibaca" {
		t.Fatalf("input = %#v", input)
	}
	if input.Contact == nil || *input.Contact != "@pengguna" {
		t.Fatalf("contact = %v", input.Contact)
	}
	if input.MediaReference == nil || *input.MediaReference != "desain klasik-kertas" {
		t.Fatalf("media_reference = %v", input.MediaReference)
	}
}

func TestFeedbackOptionalEmptyBecomesNull(t *testing.T) {
	store := &fakeFeedback{}
	handler := NewHandler(Config{Logger: discardLogger(), Feedback: store})
	body := `{"category":"bug","message":"Pesan","contact":"   ","media_reference":null}`
	response := postFeedback(handler, body, "application/json", "198.51.100.11:4000", nil)
	if response.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", response.Code)
	}
	input := store.inputs[0]
	if input.Contact != nil || input.MediaReference != nil {
		t.Fatalf("contact/media_reference harus nil: %#v", input)
	}
}

func TestFeedbackRequestErrors(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		contentType string
		wantStatus  int
		wantCode    string
	}{
		{name: "tipe konten salah", body: `{}`, contentType: "text/plain", wantStatus: 415, wantCode: "unsupported_media_type"},
		{name: "tanpa tipe konten", body: `{}`, contentType: "", wantStatus: 415, wantCode: "unsupported_media_type"},
		{name: "multipart", body: `{}`, contentType: "multipart/form-data; boundary=abc", wantStatus: 415, wantCode: "unsupported_media_type"},
		{name: "body terlalu besar", body: `{"category":"saran","message":"` + strings.Repeat("a", 8192) + `"}`, contentType: "application/json", wantStatus: 413, wantCode: "payload_too_large"},
		{name: "json rusak", body: `{"category":`, contentType: "application/json", wantStatus: 400, wantCode: "invalid_request"},
		{name: "null", body: `null`, contentType: "application/json", wantStatus: 400, wantCode: "invalid_request"},
		{name: "array", body: `[]`, contentType: "application/json", wantStatus: 400, wantCode: "invalid_request"},
		{name: "field tak dikenal", body: `{"category":"saran","message":"Pesan","extra":"nilai"}`, contentType: "application/json", wantStatus: 400, wantCode: "invalid_request"},
		{name: "tipe salah", body: `{"category":"saran","message":123}`, contentType: "application/json", wantStatus: 400, wantCode: "invalid_request"},
		{name: "data tambahan", body: `{"category":"saran","message":"Pesan"}{"x":1}`, contentType: "application/json", wantStatus: 400, wantCode: "invalid_request"},
		{name: "body kosong", body: ``, contentType: "application/json", wantStatus: 400, wantCode: "invalid_request"},
	}
	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := &fakeFeedback{}
			handler := NewHandler(Config{Logger: discardLogger(), Feedback: store})
			response := postFeedback(handler, test.body, test.contentType, fmt.Sprintf("198.51.100.%d:4000", index+1), nil)
			if response.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", response.Code, test.wantStatus, response.Body.String())
			}
			if got := response.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q", got)
			}
			payload := decodeError(t, response)
			if payload.Error.Code != test.wantCode {
				t.Fatalf("code = %q, want %q", payload.Error.Code, test.wantCode)
			}
			if payload.Error.Details == nil {
				t.Fatal("details nil")
			}
			if store.calls() != 0 {
				t.Fatalf("store tidak boleh dipanggil")
			}
		})
	}
}

func TestFeedbackValidation(t *testing.T) {
	mutation := func(field string, value any) string {
		body, err := json.Marshal(map[string]any{"category": "saran", "message": "Pesan", field: value})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}

	tests := []struct {
		name       string
		body       string
		wantFields map[string]string
	}{
		{
			name:       "kosong semua",
			body:       `{"category":"","message":"   "}`,
			wantFields: map[string]string{"category": "required", "message": "required"},
		},
		{
			name:       "kategori tidak dikenal",
			body:       `{"category":"lain","message":"Pesan"}`,
			wantFields: map[string]string{"category": "invalid_enum"},
		},
		{
			name:       "pesan 1001 code point",
			body:       `{"category":"saran","message":"` + strings.Repeat("x", 1001) + `"}`,
			wantFields: map[string]string{"message": "too_long"},
		},
		{
			name:       "pesan NUL",
			body:       `{"category":"saran","message":"Pesan\u0000tersembunyi"}`,
			wantFields: map[string]string{"message": "invalid"},
		},
		{
			name:       "kontak 201 code point",
			body:       mutation("contact", strings.Repeat("c", 201)),
			wantFields: map[string]string{"contact": "too_long"},
		},
		{
			name:       "kontak NUL",
			body:       mutation("contact", "a\u0000b"),
			wantFields: map[string]string{"contact": "invalid"},
		},
		{
			name:       "referensi media 201 code point",
			body:       mutation("media_reference", strings.Repeat("m", 201)),
			wantFields: map[string]string{"media_reference": "too_long"},
		},
	}
	for index, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := &fakeFeedback{}
			handler := NewHandler(Config{Logger: discardLogger(), Feedback: store, Now: func() time.Time { return time.Unix(1000, 0) }})
			response := postFeedback(handler, test.body, "application/json", fmt.Sprintf("203.0.113.%d:4000", index+1), nil)
			if response.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422 (body %s)", response.Code, response.Body.String())
			}
			payload := decodeError(t, response)
			if payload.Error.Code != "validation_failed" {
				t.Fatalf("code = %q", payload.Error.Code)
			}
			fieldsPayload, ok := payload.Error.Details["fields"].(map[string]any)
			if !ok {
				t.Fatalf("details.fields tidak ada: %#v", payload.Error.Details)
			}
			if len(fieldsPayload) != len(test.wantFields) {
				t.Fatalf("fields = %#v, want %#v", fieldsPayload, test.wantFields)
			}
			for key, want := range test.wantFields {
				if got := fieldsPayload[key]; got != want {
					t.Fatalf("fields[%s] = %v, want %s", key, got, want)
				}
			}
			if store.calls() != 0 {
				t.Fatal("store tidak boleh dipanggil saat validasi gagal")
			}
		})
	}

	t.Run("batas valid dan code point", func(t *testing.T) {
		store := &fakeFeedback{}
		handler := NewHandler(Config{Logger: discardLogger(), Feedback: store})
		body := mutation("message", strings.Repeat("😀", 1000))
		var doc map[string]any
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatal(err)
		}
		doc["contact"] = strings.Repeat("é", 200)
		doc["media_reference"] = strings.Repeat("ü", 200)
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) > maxFeedbackBodyBytes {
			t.Fatalf("body uji %d byte melebihi batas", len(raw))
		}
		response := postFeedback(handler, string(raw), "application/json", "203.0.113.50:4000", nil)
		if response.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (body %s)", response.Code, response.Body.String())
		}
	})

	t.Run("nilai tidak digemakan pada galat validasi", func(t *testing.T) {
		handler := NewHandler(Config{Logger: discardLogger(), Feedback: &fakeFeedback{}})
		body := mutation("contact", feedbackSentinel+strings.Repeat("x", 201))
		response := postFeedback(handler, body, "application/json", "203.0.113.60:4000", nil)
		if response.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d", response.Code)
		}
		if strings.Contains(response.Body.String(), feedbackSentinel) {
			t.Fatal("respons galat menggemakan nilai kiriman")
		}
	})
}

func TestFeedbackRateLimit(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	store := &fakeFeedback{}
	handler := NewHandler(Config{
		Logger:             discardLogger(),
		Feedback:           store,
		FeedbackRateLimit:  5,
		FeedbackRateWindow: 10 * time.Minute,
		Now:                func() time.Time { return now },
	})

	valid := `{"category":"saran","message":"Pesan sah"}`
	for i := 0; i < 5; i++ {
		response := postFeedback(handler, valid, "application/json", "192.0.2.10:4000", nil)
		if response.Code != http.StatusCreated {
			t.Fatalf("permintaan %d: status = %d, want 201", i+1, response.Code)
		}
	}

	malformed := postFeedback(handler, `{`, "application/json", "192.0.2.10:4000", nil)
	if malformed.Code != http.StatusBadRequest {
		t.Fatalf("JSON rusak setelah kuota: status = %d, want 400 (urutan parse sebelum rate limit)", malformed.Code)
	}

	limited := postFeedback(handler, valid, "application/json", "192.0.2.10:4000", nil)
	if limited.Code != http.StatusTooManyRequests {
		t.Fatalf("permintaan ke-6: status = %d, want 429", limited.Code)
	}
	if got := limited.Header().Get("Retry-After"); got != "600" {
		t.Fatalf("Retry-After = %q, want 600", got)
	}
	payload := decodeError(t, limited)
	if payload.Error.Code != "rate_limited" {
		t.Fatalf("code = %q", payload.Error.Code)
	}

	now = now.Add(5 * time.Minute)
	stillLimited := postFeedback(handler, valid, "application/json", "192.0.2.10:4000", nil)
	if stillLimited.Code != http.StatusTooManyRequests {
		t.Fatalf("setelah 5 menit: status = %d, want 429", stillLimited.Code)
	}
	if got := stillLimited.Header().Get("Retry-After"); got != "300" {
		t.Fatalf("Retry-After = %q, want 300", got)
	}

	now = now.Add(5*time.Minute + time.Second)
	allowed := postFeedback(handler, valid, "application/json", "192.0.2.10:4000", nil)
	if allowed.Code != http.StatusCreated {
		t.Fatalf("jendela baru: status = %d, want 201", allowed.Code)
	}
	if got := allowed.Header().Get("Retry-After"); got != "" {
		t.Fatalf("Retry-After pada sukses = %q", got)
	}
}

func TestFeedbackValidationFailureCountsTowardLimit(t *testing.T) {
	store := &fakeFeedback{}
	handler := NewHandler(Config{Logger: discardLogger(), Feedback: store, FeedbackRateLimit: 2, FeedbackRateWindow: time.Minute})
	invalid := `{"category":"salah","message":"Pesan"}`
	for i := 0; i < 2; i++ {
		if response := postFeedback(handler, invalid, "application/json", "192.0.2.20:4000", nil); response.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422", response.Code)
		}
	}
	response := postFeedback(handler, `{"category":"saran","message":"Pesan"}`, "application/json", "192.0.2.20:4000", nil)
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", response.Code)
	}
}

func TestFeedbackStoreUnavailable(t *testing.T) {
	tests := []struct {
		name  string
		store FeedbackStore
	}{
		{name: "tanpa store", store: nil},
		{name: "insert gagal", store: &fakeFeedback{err: errors.New("db down")}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler := NewHandler(Config{Logger: discardLogger(), Feedback: test.store})
			response := postFeedback(handler, `{"category":"saran","message":"Pesan"}`, "application/json", "192.0.2.30:4000", nil)
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", response.Code)
			}
			payload := decodeError(t, response)
			if payload.Error.Code != "feedback_unavailable" {
				t.Fatalf("code = %q", payload.Error.Code)
			}
		})
	}
}

func TestFeedbackLogSanitized(t *testing.T) {
	var logs strings.Builder
	store := &fakeFeedback{id: "id-log"}
	handler := NewHandler(Config{Logger: newTextLogger(&logs), Feedback: store})

	validBody, err := json.Marshal(map[string]any{
		"category":        "saran",
		"message":         "Pesan " + feedbackSentinel,
		"contact":         "kontak-" + feedbackSentinel,
		"media_reference": "media-" + feedbackSentinel,
	})
	if err != nil {
		t.Fatal(err)
	}
	valid := postFeedback(handler, string(validBody), "application/json", "192.0.2.40:4000", nil)
	if valid.Code != http.StatusCreated {
		t.Fatalf("status valid = %d", valid.Code)
	}
	requestID := valid.Header().Get("X-Request-ID")

	errorBody, err := json.Marshal(map[string]any{
		"category": "saran",
		"message":  "Pesan",
		"contact":  feedbackSentinel + strings.Repeat("x", 201),
	})
	if err != nil {
		t.Fatal(err)
	}
	invalid := postFeedback(handler, string(errorBody), "application/json", "192.0.2.41:4000", nil)
	if invalid.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status invalid = %d", invalid.Code)
	}

	malformedBody := `{"category":"saran","message":"` + feedbackSentinel + `","unknown":"` + feedbackSentinel + `"}`
	malformed := postFeedback(handler, malformedBody, "application/json", "192.0.2.42:4000", nil)
	if malformed.Code != http.StatusBadRequest {
		t.Fatalf("status malformed = %d", malformed.Code)
	}

	if strings.Contains(valid.Body.String(), feedbackSentinel) || strings.Contains(invalid.Body.String(), feedbackSentinel) ||
		strings.Contains(malformed.Body.String(), feedbackSentinel) {
		t.Fatal("respons menggemakan sentinel")
	}
	logOutput := logs.String()
	if strings.Contains(logOutput, feedbackSentinel) || strings.Contains(logOutput, "Pesan ") {
		t.Fatalf("log memuat data sensitif: %s", logOutput)
	}
	if !strings.Contains(logOutput, "error_code=validation_failed") {
		t.Fatalf("log tidak memuat error_code: %s", logOutput)
	}
	if !strings.Contains(logOutput, "fields=contact") {
		t.Fatalf("log tidak memuat nama field aman: %s", logOutput)
	}
	if !strings.Contains(logOutput, "request_id="+requestID) {
		t.Fatalf("log tidak memuat request_id %s: %s", requestID, logOutput)
	}
	if !strings.Contains(logOutput, "route=/api/v1/feedback") {
		t.Fatalf("log tidak memuat pola rute: %s", logOutput)
	}
}

func TestTrustedProxiesAndClientIP(t *testing.T) {
	trusted, err := ParseTrustedProxyCIDRs("10.0.0.0/8, 127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		remoteAddr string
		xff        string
		want       string
	}{
		{name: "remote tidak tepercaya mengabaikan XFF", remoteAddr: "203.0.113.5:1234", xff: "198.51.100.1", want: "203.0.113.5"},
		{name: "proxy tepercaya memakai XFF", remoteAddr: "10.0.0.2:1234", xff: "198.51.100.7", want: "198.51.100.7"},
		{name: "lewati proxy tepercaya di kanan", remoteAddr: "10.0.0.2:1234", xff: "198.51.100.8, 10.0.0.3", want: "198.51.100.8"},
		{name: "XFF rusak jatuh ke remote", remoteAddr: "10.0.0.2:1234", xff: "bukan-ip", want: "10.0.0.2"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/feedback", strings.NewReader(`{}`))
			request.RemoteAddr = test.remoteAddr
			if test.xff != "" {
				request.Header.Set("X-Forwarded-For", test.xff)
			}
			if got := clientIP(request, trusted); got != test.want {
				t.Fatalf("clientIP = %q, want %q", got, test.want)
			}
		})
	}

	if _, err := ParseTrustedProxyCIDRs("not-a-cidr"); err == nil {
		t.Fatal("CIDR tidak valid seharusnya gagal")
	}
}

func TestFeedbackRejectsGet(t *testing.T) {
	handler := NewHandler(Config{Logger: discardLogger(), Feedback: &fakeFeedback{}})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/feedback", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", response.Code)
	}
}

func TestValidateFeedbackNormalizationUnit(t *testing.T) {
	contact := "  a  "
	media := "   "
	input, fields := validateFeedback(feedbackRequest{
		Category:       " lainnya ",
		Message:        "\n Pesan \t",
		Contact:        &contact,
		MediaReference: &media,
	})
	if len(fields) != 0 {
		t.Fatalf("fields = %#v", fields)
	}
	if input.Category != "lainnya" || input.Message != "Pesan" || input.Contact == nil || *input.Contact != "a" || input.MediaReference != nil {
		t.Fatalf("input = %#v", input)
	}
}
