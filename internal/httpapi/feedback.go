package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxFeedbackBodyBytes = 8192
	maxMessageRunes      = 1000
	maxOptionalRunes     = 200
)

// FeedbackInput adalah masukan tervalidasi yang siap disimpan.
type FeedbackInput struct {
	Category       string
	Message        string
	Contact        *string
	MediaReference *string
}

type feedbackRequest struct {
	Category       string  `json:"category"`
	Message        string  `json:"message"`
	Contact        *string `json:"contact"`
	MediaReference *string `json:"media_reference"`
}

type feedbackResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

func (a *api) handleFeedback(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type",
			"Gunakan format JSON.", nil)
		return
	}

	limited := http.MaxBytesReader(w, r.Body, maxFeedbackBodyBytes)
	body, err := io.ReadAll(limited)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, r, http.StatusRequestEntityTooLarge, "payload_too_large",
				"Permintaan terlalu besar.", nil)
			return
		}
		writeError(w, r, http.StatusBadRequest, "invalid_request",
			"Permintaan tidak valid.", nil)
		return
	}

	trimmedBody := bytes.TrimSpace(body)
	if len(trimmedBody) == 0 || trimmedBody[0] != '{' {
		writeError(w, r, http.StatusBadRequest, "invalid_request",
			"Permintaan tidak valid.", nil)
		return
	}

	var request feedbackRequest
	decoder := json.NewDecoder(bytes.NewReader(trimmedBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request",
			"Permintaan tidak valid.", nil)
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, r, http.StatusBadRequest, "invalid_request",
			"Permintaan tidak valid.", nil)
		return
	}

	allowed, retryAfter := a.limiter.allow(clientIP(r, a.cfg.TrustedProxies))
	if !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeError(w, r, http.StatusTooManyRequests, "rate_limited",
			"Terlalu banyak permintaan. Coba lagi nanti.", nil)
		return
	}

	input, fields := validateFeedback(request)
	if len(fields) > 0 {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed",
			"Periksa kembali isianmu.", map[string]any{"fields": fields})
		return
	}

	if a.cfg.Feedback == nil {
		writeError(w, r, http.StatusServiceUnavailable, "feedback_unavailable",
			"Masukan belum dapat disimpan. Silakan coba lagi.", nil)
		return
	}
	id, err := a.cfg.Feedback.InsertFeedback(r.Context(), input)
	if err != nil {
		writeError(w, r, http.StatusServiceUnavailable, "feedback_unavailable",
			"Masukan belum dapat disimpan. Silakan coba lagi.", nil)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, feedbackResponse{ID: id, Status: "received"})
}

func validateFeedback(request feedbackRequest) (FeedbackInput, map[string]string) {
	fields := map[string]string{}

	category := strings.TrimSpace(request.Category)
	switch {
	case category == "":
		fields["category"] = "required"
	case category != "saran" && category != "bug" && category != "lainnya":
		fields["category"] = "invalid_enum"
	}

	message := request.Message
	if strings.ContainsRune(message, '\x00') {
		fields["message"] = "invalid"
	} else {
		message = strings.TrimSpace(message)
		switch {
		case message == "":
			fields["message"] = "required"
		case utf8.RuneCountInString(message) > maxMessageRunes:
			fields["message"] = "too_long"
		}
	}

	contact, code := normalizeOptional(request.Contact)
	if code != "" {
		fields["contact"] = code
	}
	mediaReference, code := normalizeOptional(request.MediaReference)
	if code != "" {
		fields["media_reference"] = code
	}

	return FeedbackInput{
		Category:       category,
		Message:        message,
		Contact:        contact,
		MediaReference: mediaReference,
	}, fields
}

func normalizeOptional(value *string) (*string, string) {
	if value == nil {
		return nil, ""
	}
	if strings.ContainsRune(*value, '\x00') {
		return nil, "invalid"
	}
	normalized := strings.TrimSpace(*value)
	if normalized == "" {
		return nil, ""
	}
	if utf8.RuneCountInString(normalized) > maxOptionalRunes {
		return nil, "too_long"
	}
	return &normalized, ""
}
