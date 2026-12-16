package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

type eventsTicketResponse struct {
	Ticket    string `json:"ticket"`
	ExpiresAt string `json:"expires_at"`
}

func (a *api) handleUploadFrame(w http.ResponseWriter, r *http.Request) {

	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	roomID := r.PathValue("id")
	member, ok := a.authenticateRoomMember(w, r, roomID)
	if !ok {
		return
	}
	if allowed, retryAfter := a.roomFrameLimiter.allow(member.ID); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "Terlalu banyak permintaan. Coba lagi nanti.", nil)
		return
	}
	if member.ConsentPolicyVersion != a.policyVersion() {
		writeRoomError(w, r, errConsentRequired)
		return
	}

	now := a.cfg.Now()
	room, _, err := a.reconcileRoom(r.Context(), roomID, now)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}

	idempotencyKey := r.Header.Get("Idempotency-Key")
	validKey := idempotencyPattern.MatchString(idempotencyKey)
	// Retry idempoten tetap dilayani setelah room meninggalkan capturing,
	// termasuk setelah frame terakhir membuat room result_available.
	mayAttemptReplay := validKey && room.State != roomStateWaiting

	if !mayAttemptReplay {
		if terminalErr := terminalStateError(room.State); terminalErr != nil {
			if room.State == roomStateClosed && room.CloseReason != nil && *room.CloseReason == "capture_incomplete" {
				writeRoomError(w, r, errCaptureClosed)
				return
			}
			writeRoomError(w, r, terminalErr)
			return
		}
		if room.State != roomStateCapturing {
			writeRoomError(w, r, errInvalidState)
			return
		}
		if room.CaptureDeadline == nil || !now.Before(*room.CaptureDeadline) {
			writeRoomError(w, r, errCaptureClosed)
			return
		}
	}

	mediaType, _, parseErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if parseErr != nil || (mediaType != "image/jpeg" && mediaType != "image/png") {
		writeError(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "Gunakan gambar JPEG atau PNG.", nil)
		return
	}
	if r.ContentLength > maxFrameUploadBytes {
		writeError(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "Ukuran gambar terlalu besar.", nil)
		return
	}
	body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxFrameUploadBytes))
	if readErr != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(readErr, &tooLarge) {
			writeError(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "Ukuran gambar terlalu besar.", nil)
		} else {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		}
		return
	}
	if !validKey {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Idempotency-Key tidak valid.", nil)
		return
	}

	normalized, width, height, normErr := normalizeFrameImage(body, mediaType)
	if normErr != nil {
		writeRoomError(w, r, normErr)
		return
	}
	frameID, idErr := newUUID()
	if idErr != nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	bodySum := sha256.Sum256(body)
	bodyHash := hex.EncodeToString(bodySum[:])
	keyHash := hashTokenString(idempotencyKey)
	now = a.cfg.Now()

	result, storeErr := a.cfg.Rooms.RecordFrameUpload(r.Context(), FrameUploadParams{
		RoomID:    roomID,
		MemberID:  member.ID,
		FrameID:   frameID,
		KeyHash:   keyHash,
		BodyHash:  bodyHash,
		Width:     width,
		Height:    height,
		SizeBytes: len(normalized),
		Now:       now,
		MediaTTL:  a.cfg.RoomMediaTTL,
		WriteMedia: func(id string) error {
			return a.media.writeFrame(roomID, id, normalized)
		},
		DeleteMedia: func(id string) error {
			return a.media.deleteFrame(roomID, id)
		},
	})
	if storeErr != nil {
		writeRoomError(w, r, storeErr)
		return
	}

	if !result.Replay {
		if result.OldFrameID != "" && result.OldFrameID != result.Frame.ID {
			_ = a.media.deleteFrame(roomID, result.OldFrameID)
		}
		a.broadcastFrameUpload(result, now)
	}

	status := http.StatusCreated
	if result.Replay {
		status = http.StatusOK
	}
	w.Header().Set("Cache-Control", "no-store")
	setJSONHeaders(w)
	w.WriteHeader(status)
	_, _ = w.Write(result.ResponseJSON)
}

func (a *api) broadcastFrameUpload(result FrameUploadResult, now time.Time) {
	a.hub.broadcast(result.Room.ID, frameReceivedPayload(result.Frame, result.FrameSeq, now))
	if !result.Completed {
		return
	}
	a.hub.broadcast(result.Room.ID, stateChangedPayload(result.Room, result.StateSeq, now))
	a.hub.broadcast(result.Room.ID, map[string]any{
		"type":            "result.ready",
		"seq":             result.ResultSeq,
		"room_id":         result.Room.ID,
		"server_time_ms":  now.UnixMilli(),
		"result_ready_at": formatTimestampPtr(result.Room.ResultReadyAt),
		"media_delete_at": formatTimestampPtr(result.Room.MediaDeleteAt),
	})
}

func (a *api) handleFrameContent(w http.ResponseWriter, r *http.Request) {

	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	roomID := r.PathValue("id")
	frameID := r.PathValue("frameId")
	member, ok := a.authenticateRoomMember(w, r, roomID)
	if !ok {
		return
	}
	now := a.cfg.Now()
	room, _, err := a.reconcileRoom(r.Context(), roomID, now)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	if terminalErr := terminalStateError(room.State); terminalErr != nil {
		if room.State == roomStateExpired && room.CloseReason != nil && *room.CloseReason == "retention_elapsed" {
			writeRoomError(w, r, errMediaExpired)
			return
		}
		writeRoomError(w, r, terminalErr)
		return
	}
	if room.State != roomStateResultAvailable {
		writeRoomError(w, r, errInvalidState)
		return
	}
	if member.ConsentPolicyVersion != a.policyVersion() {
		writeRoomError(w, r, errConsentRequired)
		return
	}
	if room.MediaDeleteAt == nil || !now.Before(*room.MediaDeleteAt) {
		writeRoomError(w, r, errMediaExpired)
		return
	}
	frame, err := a.cfg.Rooms.GetFrame(r.Context(), roomID, frameID)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	data, err := a.media.readFrame(roomID, frame.ID)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (a *api) handleEventsTicket(w http.ResponseWriter, r *http.Request) {

	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	roomID := r.PathValue("id")
	member, ok := a.authenticateRoomMember(w, r, roomID)
	if !ok {
		return
	}
	if allowed, retryAfter := a.roomTicketLimiter.allow(member.ID); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "Terlalu banyak permintaan. Coba lagi nanti.", nil)
		return
	}
	ticket, expiresAt, err := a.tickets.issue(roomID, member.ID)
	if err != nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	writeRoomJSON(w, http.StatusCreated, eventsTicketResponse{
		Ticket:    ticket,
		ExpiresAt: formatTimestamp(expiresAt),
	})
}

func originPatterns(publicOrigin string) []string {
	trimmed := strings.TrimSpace(publicOrigin)
	if trimmed == "" {
		return nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return nil
	}
	patterns := []string{parsed.Host}
	if parsed.Scheme != "" {
		patterns = append(patterns, parsed.Scheme+"://"+parsed.Host)
	}
	return patterns
}

func findMember(members []MemberRecord, memberID string) (MemberRecord, bool) {
	for _, member := range members {
		if member.ID == memberID {
			return member, true
		}
	}
	return MemberRecord{}, false
}

func (a *api) broadcastParticipantConnected(ws *wsConn, member MemberRecord, now time.Time) {
	seq, ok, err := a.cfg.Rooms.BumpSeq(context.Background(), ws.roomID)
	if err != nil || !ok {
		return
	}
	a.hub.broadcast(ws.roomID, participantUpdatedPayload(member, a.hub.isConnected(ws.roomID, member.ID), seq, now, a.policyVersion()))
}

func (a *api) broadcastParticipantDisconnected(ws *wsConn) {
	ctx := context.Background()
	aggregate, err := a.cfg.Rooms.LoadRoom(ctx, ws.roomID)
	if err != nil {
		return
	}
	if terminalStateError(aggregate.Room.State) != nil {
		return
	}
	member, found := findMember(aggregate.Members, ws.memberID)
	if !found {
		return
	}
	seq, ok, err := a.cfg.Rooms.BumpSeq(ctx, ws.roomID)
	if err != nil || !ok {
		return
	}
	now := a.cfg.Now()
	connected := a.hub.isConnected(ws.roomID, ws.memberID)
	a.hub.broadcast(ws.roomID, participantUpdatedPayload(member, connected, seq, now, a.policyVersion()))
}

func (a *api) handleRoomEvents(w http.ResponseWriter, r *http.Request) {

	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	roomID := r.PathValue("id")
	ticketValue := r.URL.Query().Get("ticket")
	if ticketValue == "" {
		writeRoomError(w, r, errInvalidCredential)
		return
	}
	redeemed, err := a.tickets.redeem(ticketValue, roomID)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	if !isUUID(roomID) {
		writeRoomError(w, r, errRoomNotFound)
		return
	}
	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	now := a.cfg.Now()
	room, _, err := a.reconcileRoom(r.Context(), roomID, now)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	if terminalErr := terminalStateError(room.State); terminalErr != nil {
		writeRoomError(w, r, terminalErr)
		return
	}
	aggregate, err := a.cfg.Rooms.LoadRoom(r.Context(), roomID)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	viewer, found := findMember(aggregate.Members, redeemed.memberID)
	if !found {
		writeRoomError(w, r, errInvalidCredential)
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns:       originPatterns(a.cfg.PublicOrigin),
		CompressionMode:      websocket.CompressionDisabled,
		CompressionThreshold: 0,
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(16 * 1024)
	ws := &wsConn{conn: conn, roomID: roomID, memberID: viewer.ID, member: viewer}
	a.hub.register(ws)
	defer func() {
		a.hub.unregister(ws)
		_ = conn.CloseNow()
		a.broadcastParticipantDisconnected(ws)
	}()

	// Tulis snapshot awal sambil menahan writeMu agar event yang disiarkan
	// setelah koneksi ditandai siap selalu terkirim sesudah snapshot.
	ws.writeMu.Lock()
	a.hub.markReady(ws)
	freshAggregate, loadErr := a.cfg.Rooms.LoadRoom(context.Background(), roomID)
	if loadErr != nil {
		ws.writeMu.Unlock()
		return
	}
	freshViewer, viewerFound := findMember(freshAggregate.Members, redeemed.memberID)
	if !viewerFound {
		ws.writeMu.Unlock()
		return
	}
	ws.member = freshViewer
	snapNow := a.cfg.Now()
	snapshotEvent := map[string]any{
		"type":           "snapshot",
		"seq":            freshAggregate.Room.Seq,
		"room_id":        roomID,
		"server_time_ms": snapNow.UnixMilli(),
		"snapshot":       a.buildSnapshotForViewer(context.Background(), freshAggregate, freshViewer, snapNow),
	}
	data, marshalErr := json.Marshal(snapshotEvent)
	if marshalErr != nil {
		ws.writeMu.Unlock()
		return
	}
	writeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	writeErr := conn.Write(writeCtx, websocket.MessageText, data)
	cancel()
	ws.writeMu.Unlock()
	if writeErr != nil {
		return
	}

	a.broadcastParticipantConnected(ws, freshViewer, snapNow)

	for {
		messageType, payload, readErr := conn.Read(context.Background())
		if readErr != nil {
			return
		}
		if messageType != websocket.MessageText {
			continue
		}
		var incoming struct {
			Type         string `json:"type"`
			ID           string `json:"id"`
			ClientTimeMs *int64 `json:"client_time_ms"`
		}
		if err := json.Unmarshal(payload, &incoming); err != nil {
			continue
		}
		if incoming.Type != "time_sync" || incoming.ID == "" || incoming.ClientTimeMs == nil {
			continue
		}
		reply := map[string]any{
			"type":           "time_sync",
			"id":             incoming.ID,
			"client_time_ms": *incoming.ClientTimeMs,
			"server_time_ms": a.cfg.Now().UnixMilli(),
		}
		if err := ws.writeJSON(reply); err != nil {
			return
		}
	}
}

func (a *api) handleDeleteRoom(w http.ResponseWriter, r *http.Request) {

	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	roomID := r.PathValue("id")
	member, ok := a.authenticateRoomMember(w, r, roomID)
	if !ok {
		return
	}
	if member.Role != roomRoleHost {
		writeRoomError(w, r, errForbidden)
		return
	}
	if !isUUID(roomID) {
		writeRoomError(w, r, errRoomNotFound)
		return
	}
	now := a.cfg.Now()
	aggregate, err := a.cfg.Rooms.CloseRoom(r.Context(), roomID, now)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	if aggregate.Room.State == roomStateClosed || aggregate.Room.State == roomStateExpired {
		a.broadcastStateChanged(aggregate.Room, now)
		a.hub.closeRoom(aggregate.Room.ID)
	}
	snapshot := a.buildSnapshotForViewer(r.Context(), aggregate, member, now)
	writeRoomJSON(w, http.StatusOK, snapshot)
}
