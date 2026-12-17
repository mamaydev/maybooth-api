package httpapi

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	roomSchemaVersion = 1

	roomStateWaiting         = "waiting"
	roomStateCapturing       = "capturing"
	roomStateResultAvailable = "result_available"
	roomStateClosed          = "closed"
	roomStateExpired         = "expired"

	roomRoleHost        = "host"
	roomRoleParticipant = "participant"

	maxRoomJSONBytes       = 16 * 1024
	maxFrameUploadBytes    = 5 * 1024 * 1024
	minFrameDimension      = 300
	maxFrameDimension      = 4096
	normalizedFrameMaxSide = 1600
	normalizedJPEGQuality  = 85

	inviteCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	inviteCodeLength   = 8

	wsTicketTTL = 30 * time.Second
)

var (
	errRoomNotFound          = errors.New("room_not_found")
	errFrameNotFound         = errors.New("frame_not_found")
	errInvalidCredential     = errors.New("invalid_credential")
	errForbidden             = errors.New("forbidden")
	errInvalidJoinCode       = errors.New("invalid_join_code")
	errConsentRequired       = errors.New("consent_required")
	errRoomFull              = errors.New("room_full")
	errRoomAlreadyStarted    = errors.New("room_already_started")
	errInvalidState          = errors.New("invalid_state")
	errNotEnoughParticipants = errors.New("not_enough_participants")
	errNotAllReady           = errors.New("not_all_ready")
	errCaptureClosed         = errors.New("capture_closed")
	errIdempotencyConflict   = errors.New("idempotency_conflict")
	errRoomExpired           = errors.New("room_expired")
	errRoomClosed            = errors.New("room_closed")
	errMediaExpired          = errors.New("media_expired")
	errRoomUnavailable       = errors.New("room_unavailable")
	errMediaUnavailable      = errors.New("media_unavailable")
	errInvalidFrame          = errors.New("invalid_frame")
)

var (
	uuidPattern        = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	idempotencyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
)

// RoomRecord adalah baris rooms.
type RoomRecord struct {
	ID               string
	State            string
	Capacity         int
	InviteCode       string
	PolicyVersion    string
	DesignID         string
	PaperID          string
	FilterID         string
	BackgroundID     *string
	CountdownSeconds int
	CreatedAt        time.Time
	ExpiresAt        time.Time
	StartAt          *time.Time
	CaptureAt        *time.Time
	CaptureDeadline  *time.Time
	ResultReadyAt    *time.Time
	MediaDeleteAt    *time.Time
	ClosedAt         *time.Time
	CloseReason      *string
	Seq              int64
}

// MemberRecord adalah baris room_members.
type MemberRecord struct {
	ID                   string
	RoomID               string
	DisplayName          string
	Role                 string
	TokenHash            string
	ConsentPolicyVersion string
	ConsentAcceptedAt    time.Time
	Ready                bool
	JoinedAt             time.Time
}

// FrameRecord adalah metadata baris room_frames.
type FrameRecord struct {
	ID          string
	RoomID      string
	MemberID    string
	ContentType string
	Width       int
	Height      int
	SizeBytes   int
	UploadedAt  time.Time
}

// RoomAggregate adalah room beserta anggota dan metadata frame.
type RoomAggregate struct {
	Room    RoomRecord
	Members []MemberRecord
	Frames  []FrameRecord
}

type roomSettings struct {
	DesignID         string  `json:"design_id"`
	PaperID          string  `json:"paper_id"`
	FilterID         string  `json:"filter_id"`
	BackgroundID     *string `json:"background_id"`
	CountdownSeconds int     `json:"countdown_seconds"`
}

type snapshotRoom struct {
	ID              string       `json:"id"`
	State           string       `json:"state"`
	Capacity        int          `json:"capacity"`
	InvitePath      string       `json:"invite_path,omitempty"`
	InviteCode      string       `json:"invite_code,omitempty"`
	PolicyVersion   string       `json:"policy_version"`
	Settings        roomSettings `json:"settings"`
	CreatedAt       string       `json:"created_at"`
	ExpiresAt       string       `json:"expires_at"`
	StartAt         *string      `json:"start_at"`
	CaptureAt       *string      `json:"capture_at"`
	CaptureDeadline *string      `json:"capture_deadline"`
	ResultReadyAt   *string      `json:"result_ready_at"`
	MediaDeleteAt   *string      `json:"media_delete_at"`
	ClosedAt        *string      `json:"closed_at"`
	CloseReason     *string      `json:"close_reason"`
	Seq             int64        `json:"seq"`
	ServerTimeMs    int64        `json:"server_time_ms"`
}

type snapshotMember struct {
	ID             string `json:"id"`
	DisplayName    string `json:"display_name"`
	Role           string `json:"role"`
	Ready          bool   `json:"ready"`
	Connected      bool   `json:"connected"`
	ConsentCurrent bool   `json:"consent_current"`
}

type snapshotFrame struct {
	ID            string `json:"id"`
	ParticipantID string `json:"participant_id"`
	ContentType   string `json:"content_type"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	SizeBytes     int    `json:"size_bytes"`
	UploadedAt    string `json:"uploaded_at"`
}

type snapshotResponse struct {
	SchemaVersion int              `json:"schema_version"`
	Room          snapshotRoom     `json:"room"`
	Members       []snapshotMember `json:"members"`
	Frames        []snapshotFrame  `json:"frames"`
}

type frameUploadResponse struct {
	Frame         snapshotFrame `json:"frame"`
	RoomState     string        `json:"room_state"`
	ResultReadyAt *string       `json:"result_ready_at"`
	MediaDeleteAt *string       `json:"media_delete_at"`
	Seq           int64         `json:"seq"`
	ServerTimeMs  int64         `json:"server_time_ms"`
}

func formatTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func formatTimestampPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	value := formatTimestamp(*t)
	return &value
}

func hashTokenString(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func newOpaqueToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf[:]), nil
}

func newInviteCode() (string, error) {
	data := make([]byte, inviteCodeLength)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	var builder strings.Builder
	builder.Grow(inviteCodeLength)
	for _, value := range data {
		builder.WriteByte(inviteCodeAlphabet[int(value)%len(inviteCodeAlphabet)])
	}
	return builder.String(), nil
}

func newUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func isUUID(value string) bool {
	return uuidPattern.MatchString(value)
}

func roomSettingsFromRecord(room RoomRecord) roomSettings {
	return roomSettings{
		DesignID:         room.DesignID,
		PaperID:          room.PaperID,
		FilterID:         room.FilterID,
		BackgroundID:     room.BackgroundID,
		CountdownSeconds: room.CountdownSeconds,
	}
}

func buildSnapshot(room RoomRecord, members []MemberRecord, frames []FrameRecord, viewer MemberRecord, connected map[string]bool, policyVersion string, now time.Time) snapshotResponse {
	snap := snapshotResponse{
		SchemaVersion: roomSchemaVersion,
		Room: snapshotRoom{
			ID:              room.ID,
			State:           room.State,
			Capacity:        room.Capacity,
			PolicyVersion:   policyVersion,
			Settings:        roomSettingsFromRecord(room),
			CreatedAt:       formatTimestamp(room.CreatedAt),
			ExpiresAt:       formatTimestamp(room.ExpiresAt),
			StartAt:         formatTimestampPtr(room.StartAt),
			CaptureAt:       formatTimestampPtr(room.CaptureAt),
			CaptureDeadline: formatTimestampPtr(room.CaptureDeadline),
			ResultReadyAt:   formatTimestampPtr(room.ResultReadyAt),
			MediaDeleteAt:   formatTimestampPtr(room.MediaDeleteAt),
			ClosedAt:        formatTimestampPtr(room.ClosedAt),
			CloseReason:     room.CloseReason,
			Seq:             room.Seq,
			ServerTimeMs:    now.UnixMilli(),
		},
		Members: make([]snapshotMember, 0, len(members)),
		Frames:  make([]snapshotFrame, 0, len(frames)),
	}
	if viewer.Role == roomRoleHost {
		snap.Room.InvitePath = "/room/" + room.ID + "#kode=" + room.InviteCode
		snap.Room.InviteCode = room.InviteCode
	}
	for _, member := range members {
		if member.RoomID != "" && member.RoomID != room.ID {
			continue
		}
		snap.Members = append(snap.Members, snapshotMember{
			ID:             member.ID,
			DisplayName:    member.DisplayName,
			Role:           member.Role,
			Ready:          member.Ready,
			Connected:      connected[member.ID],
			ConsentCurrent: member.ConsentPolicyVersion == policyVersion,
		})
	}
	for _, frame := range frames {
		snap.Frames = append(snap.Frames, snapshotFrame{
			ID:            frame.ID,
			ParticipantID: frame.MemberID,
			ContentType:   frame.ContentType,
			Width:         frame.Width,
			Height:        frame.Height,
			SizeBytes:     frame.SizeBytes,
			UploadedAt:    formatTimestamp(frame.UploadedAt),
		})
	}
	return snap
}

func frameResponseFor(frame FrameRecord, room RoomRecord, seq int64, now time.Time) frameUploadResponse {
	return frameUploadResponse{
		Frame: snapshotFrame{
			ID:            frame.ID,
			ParticipantID: frame.MemberID,
			ContentType:   frame.ContentType,
			Width:         frame.Width,
			Height:        frame.Height,
			SizeBytes:     frame.SizeBytes,
			UploadedAt:    formatTimestamp(frame.UploadedAt),
		},
		RoomState:     room.State,
		ResultReadyAt: formatTimestampPtr(room.ResultReadyAt),
		MediaDeleteAt: formatTimestampPtr(room.MediaDeleteAt),
		Seq:           seq,
		ServerTimeMs:  now.UnixMilli(),
	}
}

func writeRoomJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, payload)
}

func writeRoomError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errRoomNotFound):
		writeError(w, r, http.StatusNotFound, "room_not_found", "Room tidak ditemukan.", nil)
	case errors.Is(err, errFrameNotFound):
		writeError(w, r, http.StatusNotFound, "frame_not_found", "Frame tidak ditemukan.", nil)
	case errors.Is(err, errInvalidCredential):
		writeError(w, r, http.StatusUnauthorized, "invalid_credential", "Kredensial room tidak valid.", nil)
	case errors.Is(err, errForbidden):
		writeError(w, r, http.StatusForbidden, "forbidden", "Kamu tidak berhak melakukan tindakan ini.", nil)
	case errors.Is(err, errInvalidJoinCode):
		writeError(w, r, http.StatusForbidden, "invalid_join_code", "Kode undangan salah.", nil)
	case errors.Is(err, errConsentRequired):
		writeError(w, r, http.StatusForbidden, "consent_required", "Persetujuan ulang diperlukan sebelum melanjutkan.", nil)
	case errors.Is(err, errRoomFull):
		writeError(w, r, http.StatusConflict, "room_full", "Room sudah penuh.", nil)
	case errors.Is(err, errRoomAlreadyStarted):
		writeError(w, r, http.StatusConflict, "room_already_started", "Room sudah dimulai.", nil)
	case errors.Is(err, errInvalidState):
		writeError(w, r, http.StatusConflict, "invalid_state", "Tindakan ini tidak tersedia pada keadaan room saat ini.", nil)
	case errors.Is(err, errNotEnoughParticipants):
		writeError(w, r, http.StatusConflict, "not_enough_participants", "Room membutuhkan minimal dua peserta.", nil)
	case errors.Is(err, errNotAllReady):
		writeError(w, r, http.StatusConflict, "not_all_ready", "Semua peserta harus siap sebelum mulai.", nil)
	case errors.Is(err, errCaptureClosed):
		writeError(w, r, http.StatusConflict, "capture_closed", "Jendela pengambilan foto sudah ditutup.", nil)
	case errors.Is(err, errIdempotencyConflict):
		writeError(w, r, http.StatusConflict, "idempotency_conflict", "Kunci idempotensi sudah dipakai untuk isi berbeda.", nil)
	case errors.Is(err, errRoomExpired):
		writeError(w, r, http.StatusGone, "room_expired", "Room sudah kedaluwarsa.", nil)
	case errors.Is(err, errRoomClosed):
		writeError(w, r, http.StatusGone, "room_closed", "Room sudah ditutup.", nil)
	case errors.Is(err, errMediaExpired):
		writeError(w, r, http.StatusGone, "media_expired", "Media room sudah kedaluwarsa.", nil)
	case errors.Is(err, errInvalidFrame):
		writeError(w, r, http.StatusUnprocessableEntity, "invalid_frame", "Gambar tidak dapat dipakai.", nil)
	case errors.Is(err, errMediaUnavailable):
		writeError(w, r, http.StatusServiceUnavailable, "media_unavailable", "Penyimpanan media belum tersedia. Silakan coba lagi.", nil)
	case errors.Is(err, errRoomUnavailable):
		writeError(w, r, http.StatusServiceUnavailable, "room_unavailable", "Room belum tersedia. Silakan coba lagi.", nil)
	default:
		writeError(w, r, http.StatusServiceUnavailable, "room_unavailable", "Room belum tersedia. Silakan coba lagi.", nil)
	}
}

func writeValidationFailed(w http.ResponseWriter, r *http.Request, fields map[string]string) {
	writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "Periksa kembali isianmu.", map[string]any{"fields": fields})
}

// decodeRoomJSON membaca objek JSON ketat maks 16 KiB. Mengembalikan nil bila
// respons galat sudah ditulis.
func decodeRoomJSON(w http.ResponseWriter, r *http.Request) map[string]json.RawMessage {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "Gunakan format JSON.", nil)
		return nil
	}
	limited := http.MaxBytesReader(w, r.Body, maxRoomJSONBytes)
	body, err := io.ReadAll(limited)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "Permintaan terlalu besar.", nil)
			return nil
		}
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return nil
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil || object == nil {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return nil
	}
	return object
}

func checkAllowedKeys(object map[string]json.RawMessage, allowed ...string) bool {
	set := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		set[key] = true
	}
	for key := range object {
		if !set[key] {
			return false
		}
	}
	return true
}

func readJSONString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

func readJSONBool(raw json.RawMessage) (bool, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "true" {
		return true, true
	}
	if trimmed == "false" {
		return false, true
	}
	return false, false
}

func readJSONInt(raw json.RawMessage) (int, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed[0] == '"' {
		return 0, false
	}
	if strings.ContainsAny(trimmed, ".eE+") {
		return 0, false
	}
	value, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, false
	}
	return value, true
}

func parseConsent(w http.ResponseWriter, r *http.Request, object map[string]json.RawMessage, required bool, policyVersion string) (bool, map[string]string) {
	raw, present := object["consent"]
	if !present {
		if required {
			return false, map[string]string{"consent": "required"}
		}
		return false, map[string]string{"consent": "required"}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return false, nil
	}
	var consentObject map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &consentObject); err != nil || consentObject == nil || !checkAllowedKeys(consentObject, "accepted", "policy_version") {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return false, nil
	}
	acceptedRaw, hasAccepted := consentObject["accepted"]
	versionRaw, hasVersion := consentObject["policy_version"]
	if !hasAccepted || !hasVersion {
		return false, map[string]string{"consent": "invalid"}
	}
	accepted, ok := readJSONBool(acceptedRaw)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return false, nil
	}
	version, ok := readJSONString(versionRaw)
	if !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return false, nil
	}
	if !accepted {
		return false, map[string]string{"consent": "not_accepted"}
	}
	if version != policyVersion {
		return false, map[string]string{"consent": "policy_version_mismatch"}
	}
	return true, nil
}

var profanityTokens = map[string]bool{
	"anjing": true, "anjir": true, "babi": true, "bajingan": true, "bangsat": true,
	"brengsek": true, "kampret": true, "keparat": true, "kontol": true, "memek": true,
	"ngentot": true, "entot": true, "pepek": true, "peler": true, "jembut": true,
	"tolol": true, "goblok": true, "goblog": true, "bego": true, "idiot": true,
	"asshole": true, "bastard": true, "bitch": true, "cunt": true, "dick": true,
	"fuck": true, "fucking": true, "fucker": true, "motherfucker": true, "nigger": true,
	"nigga": true, "pussy": true, "shit": true, "shitty": true, "slut": true,
	"whore": true, "faggot": true, "retard": true, "ass": true,
}

var profanityRoots = []string{
	"anjing", "bangsat", "bajingan", "kampret", "keparat", "kontol", "ngentot",
	"memek", "jembut", "goblok", "fuck", "bitch", "asshole", "motherfuck",
	"nigger", "faggot", "bastard", "whore",
}

func tokenizeLower(value string) []string {
	lower := strings.ToLower(value)
	var tokens []string
	var current strings.Builder
	flush := func() {
		if current.Len() > 0 {
			tokens = append(tokens, current.String())
			current.Reset()
		}
	}
	for _, r := range lower {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			current.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func containsProfanity(normalized string) bool {
	for _, token := range tokenizeLower(normalized) {
		if profanityTokens[token] {
			return true
		}
		for _, root := range profanityRoots {
			if strings.Contains(token, root) {
				return true
			}
		}
	}
	return false
}

// validateDisplayName menerapkan D-12: trim + NFC, 2–24 code point, tanpa
// kontrol/NUL, dan filter kata kasar Indonesia/Inggris.
func validateDisplayName(raw string) (string, string) {
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, '\x00') {
		return "", "invalid"
	}
	normalized := norm.NFC.String(strings.TrimSpace(raw))
	if normalized == "" {
		return "", "required"
	}
	for _, r := range normalized {
		if unicode.IsControl(r) {
			return "", "invalid"
		}
	}
	count := utf8.RuneCountInString(normalized)
	if count < 2 {
		return "", "too_short"
	}
	if count > 24 {
		return "", "too_long"
	}
	if containsProfanity(normalized) {
		return "", "blocked"
	}
	return normalized, ""
}

func normalizeJoinCode(raw string) string {
	return strings.ToUpper(strings.TrimSpace(raw))
}
