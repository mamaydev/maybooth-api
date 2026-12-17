package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type roomInvite struct {
	Path string `json:"path"`
	Code string `json:"code"`
}

type createRoomResponse struct {
	Snapshot snapshotResponse `json:"snapshot"`
	Member   snapshotMember   `json:"member"`
	Token    string           `json:"token"`
	Invite   roomInvite       `json:"invite"`
}

type joinRoomResponse struct {
	Snapshot snapshotResponse `json:"snapshot"`
	Member   snapshotMember   `json:"member"`
	Token    string           `json:"token"`
}

func (a *api) policyVersion() string {
	if a.cfg.RoomPolicyVersion != "" {
		return a.cfg.RoomPolicyVersion
	}
	return defaultRoomPolicyVersion
}

func memberDTO(member MemberRecord, connected bool, policyVersion string) snapshotMember {
	return snapshotMember{
		ID:             member.ID,
		DisplayName:    member.DisplayName,
		Role:           member.Role,
		Ready:          member.Ready,
		Connected:      connected,
		ConsentCurrent: member.ConsentPolicyVersion == policyVersion,
	}
}

func (a *api) requireRoomStore(w http.ResponseWriter, r *http.Request) bool {
	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return false
	}
	return true
}

func bearerToken(r *http.Request) (string, bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		return "", false
	}
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	token := strings.TrimSpace(parts[1])
	if token == "" {
		return "", false
	}
	return token, true
}

func (a *api) authenticateRoomMember(w http.ResponseWriter, r *http.Request, roomID string) (MemberRecord, bool) {
	token, ok := bearerToken(r)
	if !ok {
		writeRoomError(w, r, errInvalidCredential)
		return MemberRecord{}, false
	}
	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return MemberRecord{}, false
	}
	member, found, err := a.cfg.Rooms.FindMemberByTokenHash(r.Context(), hashTokenString(token))
	if err != nil {
		writeRoomError(w, r, err)
		return MemberRecord{}, false
	}
	if !found {
		writeRoomError(w, r, errInvalidCredential)
		return MemberRecord{}, false
	}
	if member.RoomID != roomID {
		writeRoomError(w, r, errForbidden)
		return MemberRecord{}, false
	}
	return member, true
}

func (a *api) reconcileRoom(ctx context.Context, roomID string, now time.Time) (RoomRecord, bool, error) {
	room, changed, err := a.cfg.Rooms.ReconcileRoom(ctx, roomID, now)
	if err != nil {
		return RoomRecord{}, false, err
	}
	if changed {
		a.broadcastStateChanged(room, now)
		if room.State == roomStateClosed || room.State == roomStateExpired {
			a.hub.closeRoom(room.ID)
		}
	}
	return room, changed, nil
}

func (a *api) buildSnapshotForViewer(ctx context.Context, aggregate RoomAggregate, viewer MemberRecord, now time.Time) snapshotResponse {
	return buildSnapshot(aggregate.Room, aggregate.Members, aggregate.Frames, viewer, a.hub.connectedMap(aggregate.Room.ID), a.policyVersion(), now)
}

func stateChangedPayload(room RoomRecord, seq int64, now time.Time) map[string]any {
	return map[string]any{
		"type":             "room.state_changed",
		"seq":              seq,
		"room_id":          room.ID,
		"server_time_ms":   now.UnixMilli(),
		"state":            room.State,
		"start_at":         formatTimestampPtr(room.StartAt),
		"capture_at":       formatTimestampPtr(room.CaptureAt),
		"capture_deadline": formatTimestampPtr(room.CaptureDeadline),
		"result_ready_at":  formatTimestampPtr(room.ResultReadyAt),
		"media_delete_at":  formatTimestampPtr(room.MediaDeleteAt),
		"closed_at":        formatTimestampPtr(room.ClosedAt),
		"close_reason":     room.CloseReason,
	}
}

func (a *api) broadcastStateChanged(room RoomRecord, now time.Time) {
	a.hub.broadcast(room.ID, stateChangedPayload(room, room.Seq, now))
}

func participantUpdatedPayload(member MemberRecord, connected bool, seq int64, now time.Time, policyVersion string) map[string]any {
	return map[string]any{
		"type":           "participant.updated",
		"seq":            seq,
		"room_id":        member.RoomID,
		"server_time_ms": now.UnixMilli(),
		"member":         memberDTO(member, connected, policyVersion),
	}
}

func settingsUpdatedPayload(room RoomRecord, seq int64, now time.Time) map[string]any {
	return map[string]any{
		"type":           "settings.updated",
		"seq":            seq,
		"room_id":        room.ID,
		"server_time_ms": now.UnixMilli(),
		"settings":       roomSettingsFromRecord(room),
	}
}

func frameReceivedPayload(frame FrameRecord, seq int64, now time.Time) map[string]any {
	return map[string]any{
		"type":           "frame.received",
		"seq":            seq,
		"room_id":        frame.RoomID,
		"server_time_ms": now.UnixMilli(),
		"frame": snapshotFrame{
			ID:            frame.ID,
			ParticipantID: frame.MemberID,
			ContentType:   frame.ContentType,
			Width:         frame.Width,
			Height:        frame.Height,
			SizeBytes:     frame.SizeBytes,
			UploadedAt:    formatTimestamp(frame.UploadedAt),
		},
	}
}

func (a *api) handleCreateRoom(w http.ResponseWriter, r *http.Request) {

	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	object := decodeRoomJSON(w, r)
	if object == nil {
		return
	}
	if !checkAllowedKeys(object, "capacity", "display_name", "consent") {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	}
	if allowed, retryAfter := a.roomCreateLimiter.allow(clientIP(r, a.cfg.TrustedProxies)); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "Terlalu banyak permintaan. Coba lagi nanti.", nil)
		return
	}

	fields := map[string]string{}
	capacity := 0
	if raw, present := object["capacity"]; !present {
		fields["capacity"] = "required"
	} else if value, ok := readJSONInt(raw); !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	} else if value < 2 || value > 4 {
		fields["capacity"] = "invalid"
	} else {
		capacity = value
	}

	displayName := ""
	if raw, present := object["display_name"]; !present {
		fields["display_name"] = "required"
	} else if value, ok := readJSONString(raw); !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	} else if normalized, code := validateDisplayName(value); code != "" {
		fields["display_name"] = code
	} else {
		displayName = normalized
	}

	consentOK, consentFields := parseConsent(w, r, object, true, a.policyVersion())
	if consentFields != nil {
		for key, value := range consentFields {
			fields[key] = value
		}
	}
	if len(fields) > 0 {
		writeValidationFailed(w, r, fields)
		return
	}
	if !consentOK {
		return
	}
	if !a.requireRoomStore(w, r) {
		return
	}

	token, err := newOpaqueToken()
	if err != nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	now := a.cfg.Now()
	aggregate, member, err := a.cfg.Rooms.CreateRoom(r.Context(), CreateRoomParams{
		Capacity:      capacity,
		DisplayName:   displayName,
		PolicyVersion: a.policyVersion(),
		TokenHash:     hashTokenString(token),
		Now:           now,
		WaitingTTL:    a.cfg.RoomWaitingTTL,
	})
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	snapshot := a.buildSnapshotForViewer(r.Context(), aggregate, member, now)
	response := createRoomResponse{
		Snapshot: snapshot,
		Member:   memberDTO(member, false, a.policyVersion()),
		Token:    token,
		Invite: roomInvite{
			Path: "/room/" + aggregate.Room.ID + "#kode=" + aggregate.Room.InviteCode,
			Code: aggregate.Room.InviteCode,
		},
	}
	writeRoomJSON(w, http.StatusCreated, response)
}

func (a *api) handleJoinRoom(w http.ResponseWriter, r *http.Request) {

	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	object := decodeRoomJSON(w, r)
	if object == nil {
		return
	}
	if !checkAllowedKeys(object, "code", "display_name", "consent") {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	}
	ip := clientIP(r, a.cfg.TrustedProxies)
	if allowed, retryAfter := a.roomJoinLimiter.allow(ip); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "Terlalu banyak permintaan. Coba lagi nanti.", nil)
		return
	}
	if allowed, retryAfter := a.roomJoinFailureLimiter.peek(ip); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "Terlalu banyak permintaan. Coba lagi nanti.", nil)
		return
	}

	fields := map[string]string{}
	code := ""
	if raw, present := object["code"]; !present {
		fields["code"] = "required"
	} else if value, ok := readJSONString(raw); !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	} else if strings.TrimSpace(value) == "" {
		fields["code"] = "required"
	} else {
		code = normalizeJoinCode(value)
	}

	displayName := ""
	if raw, present := object["display_name"]; !present {
		fields["display_name"] = "required"
	} else if value, ok := readJSONString(raw); !ok {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	} else if normalized, nameCode := validateDisplayName(value); nameCode != "" {
		fields["display_name"] = nameCode
	} else {
		displayName = normalized
	}

	consentOK, consentFields := parseConsent(w, r, object, true, a.policyVersion())
	if consentFields != nil {
		for key, value := range consentFields {
			fields[key] = value
		}
	}
	if len(fields) > 0 {
		writeValidationFailed(w, r, fields)
		return
	}
	if !consentOK {
		return
	}
	if !isUUID(r.PathValue("id")) {
		writeRoomError(w, r, errRoomNotFound)
		return
	}
	if !a.requireRoomStore(w, r) {
		return
	}

	token, err := newOpaqueToken()
	if err != nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	now := a.cfg.Now()
	roomID := r.PathValue("id")
	aggregate, member, err := a.cfg.Rooms.JoinRoom(r.Context(), JoinRoomParams{
		RoomID:        roomID,
		Code:          code,
		DisplayName:   displayName,
		PolicyVersion: a.policyVersion(),
		TokenHash:     hashTokenString(token),
		Now:           now,
	})
	if err != nil {
		if errors.Is(err, errInvalidJoinCode) {
			a.roomJoinFailureLimiter.consume(ip)
		}
		writeRoomError(w, r, err)
		return
	}
	snapshot := a.buildSnapshotForViewer(r.Context(), aggregate, member, now)
	response := joinRoomResponse{
		Snapshot: snapshot,
		Member:   memberDTO(member, a.hub.isConnected(aggregate.Room.ID, member.ID), a.policyVersion()),
		Token:    token,
	}
	event := map[string]any{
		"type":           "participant.joined",
		"seq":            aggregate.Room.Seq,
		"room_id":        aggregate.Room.ID,
		"server_time_ms": now.UnixMilli(),
		"member":         response.Member,
	}
	a.hub.broadcast(aggregate.Room.ID, event)
	writeRoomJSON(w, http.StatusCreated, response)
}

func (a *api) handleGetRoom(w http.ResponseWriter, r *http.Request) {

	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	roomID := r.PathValue("id")
	member, ok := a.authenticateRoomMember(w, r, roomID)
	if !ok {
		return
	}
	if !isUUID(roomID) {
		writeRoomError(w, r, errRoomNotFound)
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
	snapshot := a.buildSnapshotForViewer(r.Context(), aggregate, member, now)
	writeRoomJSON(w, http.StatusOK, snapshot)
}

func (a *api) handleConsent(w http.ResponseWriter, r *http.Request) {

	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	roomID := r.PathValue("id")
	member, ok := a.authenticateRoomMember(w, r, roomID)
	if !ok {
		return
	}
	object := decodeRoomJSON(w, r)
	if object == nil {
		return
	}
	if !checkAllowedKeys(object, "accepted", "policy_version") {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	}
	acceptedRaw, hasAccepted := object["accepted"]
	versionRaw, hasVersion := object["policy_version"]
	if !hasAccepted || !hasVersion {
		writeValidationFailed(w, r, map[string]string{"consent": "invalid"})
		return
	}
	accepted, okType := readJSONBool(acceptedRaw)
	if !okType {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	}
	version, okType := readJSONString(versionRaw)
	if !okType {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	}
	if !accepted {
		writeValidationFailed(w, r, map[string]string{"consent": "not_accepted"})
		return
	}
	if version != a.policyVersion() {
		writeValidationFailed(w, r, map[string]string{"consent": "policy_version_mismatch"})
		return
	}
	if !isUUID(roomID) {
		writeRoomError(w, r, errRoomNotFound)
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
	updatedRoom, updatedMember, changed, err := a.cfg.Rooms.UpdateConsent(r.Context(), roomID, member.ID, a.policyVersion(), now)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	aggregate, err := a.cfg.Rooms.LoadRoom(r.Context(), roomID)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	if changed {
		a.hub.broadcast(roomID, participantUpdatedPayload(updatedMember, a.hub.isConnected(roomID, updatedMember.ID), updatedRoom.Seq, now, a.policyVersion()))
	}
	snapshot := a.buildSnapshotForViewer(r.Context(), aggregate, updatedMember, now)
	writeRoomJSON(w, http.StatusOK, snapshot)
}

func (a *api) handleSettings(w http.ResponseWriter, r *http.Request) {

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
	object := decodeRoomJSON(w, r)
	if object == nil {
		return
	}
	if !checkAllowedKeys(object, "design_id", "paper_id", "filter_id", "background_id", "countdown_seconds") {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	}
	if len(object) == 0 {
		writeValidationFailed(w, r, map[string]string{"settings": "required"})
		return
	}
	if !isUUID(roomID) {
		writeRoomError(w, r, errRoomNotFound)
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
	if room.State != roomStateWaiting {
		writeRoomError(w, r, errInvalidState)
		return
	}

	next := roomSettingsFromRecord(room)
	fields := map[string]string{}
	needCatalog := false
	var rawDesign, rawPaper, rawFilter string
	designSet, paperSet, filterSet, backgroundSet, countdownSet := false, false, false, false, false
	var rawBackground *string
	backgroundNull := false
	countdown := 0

	if raw, present := object["design_id"]; present {
		value, okType := readJSONString(raw)
		if !okType {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
			return
		}
		rawDesign, designSet, needCatalog = value, true, true
	}
	if raw, present := object["paper_id"]; present {
		value, okType := readJSONString(raw)
		if !okType {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
			return
		}
		rawPaper, paperSet, needCatalog = value, true, true
	}
	if raw, present := object["filter_id"]; present {
		value, okType := readJSONString(raw)
		if !okType {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
			return
		}
		rawFilter, filterSet, needCatalog = value, true, true
	}
	if raw, present := object["background_id"]; present {
		backgroundSet = true
		needCatalog = true
		if strings.TrimSpace(string(raw)) == "null" {
			backgroundNull = true
		} else {
			value, okType := readJSONString(raw)
			if !okType {
				writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
				return
			}
			rawBackground = &value
		}
	}
	if raw, present := object["countdown_seconds"]; present {
		value, okType := readJSONInt(raw)
		if !okType {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
			return
		}
		if value != 3 && value != 5 && value != 10 {
			fields["countdown_seconds"] = "invalid"
		} else {
			countdown = value
			countdownSet = true
		}
	}

	if needCatalog {
		if a.cfg.Catalog == nil {
			writeRoomError(w, r, errRoomUnavailable)
			return
		}
		items, err := a.cfg.Catalog.ListPublished(r.Context())
		if err != nil {
			writeRoomError(w, r, errRoomUnavailable)
			return
		}
		kinds := make(map[string]map[string]json.RawMessage)
		for _, item := range items {
			if kinds[item.Kind] == nil {
				kinds[item.Kind] = make(map[string]json.RawMessage)
			}
			kinds[item.Kind][item.Slug] = item.Spec
		}
		if designSet {
			spec, exists := kinds["strip_design"][rawDesign]
			if !exists || !designSupportsCapacity(spec, room.Capacity) {
				fields["design_id"] = "invalid"
			} else {
				next.DesignID = rawDesign
			}
		}
		if paperSet {
			if _, exists := kinds["paper"][rawPaper]; !exists {
				fields["paper_id"] = "invalid"
			} else {
				next.PaperID = rawPaper
			}
		}
		if filterSet {
			if _, exists := kinds["filter"][rawFilter]; !exists {
				fields["filter_id"] = "invalid"
			} else {
				next.FilterID = rawFilter
			}
		}
		if backgroundSet {
			if backgroundNull {
				next.BackgroundID = nil
			} else if rawBackground != nil {
				if _, exists := kinds["background"][*rawBackground]; !exists {
					fields["background_id"] = "invalid"
				} else {
					next.BackgroundID = rawBackground
				}
			}
		}
	}
	if countdownSet {
		next.CountdownSeconds = countdown
	}
	if len(fields) > 0 {
		writeValidationFailed(w, r, fields)
		return
	}

	updatedRoom, err := a.cfg.Rooms.UpdateSettings(r.Context(), roomID, next, now)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	aggregate, err := a.cfg.Rooms.LoadRoom(r.Context(), roomID)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	a.hub.broadcast(roomID, settingsUpdatedPayload(updatedRoom, updatedRoom.Seq, now))
	snapshot := a.buildSnapshotForViewer(r.Context(), aggregate, member, now)
	writeRoomJSON(w, http.StatusOK, snapshot)
}

func (a *api) handleReady(w http.ResponseWriter, r *http.Request) {

	if a.cfg.Rooms == nil {
		writeRoomError(w, r, errRoomUnavailable)
		return
	}
	roomID := r.PathValue("id")
	member, ok := a.authenticateRoomMember(w, r, roomID)
	if !ok {
		return
	}
	object := decodeRoomJSON(w, r)
	if object == nil {
		return
	}
	if !checkAllowedKeys(object, "ready") {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	}
	raw, present := object["ready"]
	if !present {
		writeValidationFailed(w, r, map[string]string{"ready": "required"})
		return
	}
	ready, okType := readJSONBool(raw)
	if !okType {
		writeError(w, r, http.StatusBadRequest, "invalid_request", "Permintaan tidak valid.", nil)
		return
	}
	if !isUUID(roomID) {
		writeRoomError(w, r, errRoomNotFound)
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
	if room.State != roomStateWaiting {
		writeRoomError(w, r, errInvalidState)
		return
	}
	updatedRoom, updatedMember, changed, err := a.cfg.Rooms.SetReady(r.Context(), roomID, member.ID, ready, now)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	aggregate, err := a.cfg.Rooms.LoadRoom(r.Context(), roomID)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	if changed {
		a.hub.broadcast(roomID, participantUpdatedPayload(updatedMember, a.hub.isConnected(roomID, updatedMember.ID), updatedRoom.Seq, now, a.policyVersion()))
	}
	snapshot := a.buildSnapshotForViewer(r.Context(), aggregate, updatedMember, now)
	writeRoomJSON(w, http.StatusOK, snapshot)
}

func (a *api) handleStart(w http.ResponseWriter, r *http.Request) {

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
	room, _, err := a.reconcileRoom(r.Context(), roomID, now)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	if terminalErr := terminalStateError(room.State); terminalErr != nil {
		writeRoomError(w, r, terminalErr)
		return
	}
	updatedRoom, started, err := a.cfg.Rooms.StartRoom(r.Context(), roomID, now, a.cfg.RoomCaptureWindow)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	aggregate, err := a.cfg.Rooms.LoadRoom(r.Context(), roomID)
	if err != nil {
		writeRoomError(w, r, err)
		return
	}
	if started {
		a.broadcastStateChanged(updatedRoom, now)
	}
	snapshot := a.buildSnapshotForViewer(r.Context(), aggregate, member, now)
	writeRoomJSON(w, http.StatusOK, snapshot)
}
