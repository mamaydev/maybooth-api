package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestRoomCreateValidationAndSnapshot(t *testing.T) {
	env := newRoomEnv(t, func(c *Config) {
		c.RoomCreateRateLimit = 100
	})

	validBody := func() map[string]any {
		return map[string]any{
			"capacity":     2,
			"display_name": "Alya",
			"consent":      consentBody("2026-12-16"),
		}
	}

	// Content-Type dan bentuk JSON.
	status, _, raw := env.doRaw(http.MethodPost, "/api/v1/rooms", "", []byte(`{"capacity":2}`), "text/plain", nil)
	if status != http.StatusUnsupportedMediaType || decodeErrorBody(t, raw).Code != "unsupported_media_type" {
		t.Fatalf("content-type salah: status=%d body=%s", status, bodyString(raw))
	}
	for _, body := range []string{"{", `{"capacity":2} {}`, `[1,2,3]`} {
		status, _, raw = env.doRaw(http.MethodPost, "/api/v1/rooms", "", []byte(body), "application/json", nil)
		if status != http.StatusBadRequest || decodeErrorBody(t, raw).Code != "invalid_request" {
			t.Fatalf("JSON tidak valid %q: status=%d body=%s", body, status, bodyString(raw))
		}
	}
	unknown := validBody()
	unknown["extra"] = true
	status, _, raw = env.doJSON(http.MethodPost, "/api/v1/rooms", "", unknown, nil)
	if status != http.StatusBadRequest || decodeErrorBody(t, raw).Code != "invalid_request" {
		t.Fatalf("field tak dikenal: status=%d body=%s", status, bodyString(raw))
	}
	big := strings.Repeat("a", maxRoomJSONBytes+100)
	status, _, raw = env.doRaw(http.MethodPost, "/api/v1/rooms", "", []byte(`{"display_name":"`+big+`"}`), "application/json", nil)
	if status != http.StatusRequestEntityTooLarge || decodeErrorBody(t, raw).Code != "payload_too_large" {
		t.Fatalf("body > 16KiB: status=%d body=%s", status, bodyString(raw))
	}

	validationCases := []struct {
		name  string
		field string
		code  string
		edit  func(map[string]any)
	}{
		{"kapasitas kurang", "capacity", "invalid", func(m map[string]any) { m["capacity"] = 1 }},
		{"kapasitas lebih", "capacity", "invalid", func(m map[string]any) { m["capacity"] = 5 }},
		{"kapasitas hilang", "capacity", "required", func(m map[string]any) { delete(m, "capacity") }},
		{"nama pendek", "display_name", "too_short", func(m map[string]any) { m["display_name"] = "A" }},
		{"nama panjang", "display_name", "too_long", func(m map[string]any) { m["display_name"] = strings.Repeat("a", 25) }},
		{"nama kasar", "display_name", "blocked", func(m map[string]any) { m["display_name"] = "bangsat" }},
		{"nama kontrol", "display_name", "invalid", func(m map[string]any) { m["display_name"] = "A\x00lya" }},
		{"nama hilang", "display_name", "required", func(m map[string]any) { delete(m, "display_name") }},
		{"consent hilang", "consent", "required", func(m map[string]any) { delete(m, "consent") }},
		{"consent ditolak", "consent", "not_accepted", func(m map[string]any) {
			m["consent"] = map[string]any{"accepted": false, "policy_version": "2026-12-16"}
		}},
		{"consent versi salah", "consent", "policy_version_mismatch", func(m map[string]any) {
			m["consent"] = map[string]any{"accepted": true, "policy_version": "1999-01-01"}
		}},
	}
	for _, tc := range validationCases {
		payload := validBody()
		tc.edit(payload)
		status, _, raw := env.doJSON(http.MethodPost, "/api/v1/rooms", "", payload, nil)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status=%d body=%s", tc.name, status, bodyString(raw))
		}
		detail := decodeErrorBody(t, raw)
		if detail.Code != "validation_failed" || fieldErrorCode(t, detail, tc.field) != tc.code {
			t.Fatalf("%s: detail=%#v", tc.name, detail)
		}
	}

	capacityType := validBody()
	capacityType["capacity"] = "2"
	status, _, raw = env.doJSON(http.MethodPost, "/api/v1/rooms", "", capacityType, nil)
	if status != http.StatusBadRequest || decodeErrorBody(t, raw).Code != "invalid_request" {
		t.Fatalf("kapasitas string: status=%d body=%s", status, bodyString(raw))
	}
	consentExtra := validBody()
	consentExtra["consent"] = map[string]any{"accepted": true, "policy_version": "2026-12-16", "extra": true}
	status, _, raw = env.doJSON(http.MethodPost, "/api/v1/rooms", "", consentExtra, nil)
	if status != http.StatusBadRequest || decodeErrorBody(t, raw).Code != "invalid_request" {
		t.Fatalf("consent field tambahan: status=%d body=%s", status, bodyString(raw))
	}

	var count int
	if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM rooms`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("room tersimpan saat validasi gagal: %d", count)
	}

	created := env.mustCreateRoom(2, "  Sinta  ")
	if created.Token == "" || len(created.Token) < 43 || strings.ContainsAny(created.Token, "+/=") {
		t.Fatalf("token tidak sesuai: %q", created.Token)
	}
	if !regexp.MustCompile(`^[ABCDEFGHJKLMNPQRSTUVWXYZ23456789]{8}$`).MatchString(created.Invite.Code) {
		t.Fatalf("kode undangan = %q", created.Invite.Code)
	}
	roomID := created.Snapshot.Room.ID
	if !isUUID(roomID) {
		t.Fatalf("room id = %q", roomID)
	}
	if created.Invite.Path != "/room/"+roomID+"#kode="+created.Invite.Code {
		t.Fatalf("invite path = %q", created.Invite.Path)
	}
	if created.Member.DisplayName != "Sinta" || created.Member.Role != "host" || created.Member.Ready || !created.Member.ConsentCurrent {
		t.Fatalf("member pembuat = %#v", created.Member)
	}
	room := created.Snapshot.Room
	if room.State != "waiting" || room.Capacity != 2 || room.Seq != 1 || room.PolicyVersion != "2026-12-16" {
		t.Fatalf("room snapshot = %#v", room)
	}
	if room.Settings.DesignID != "klasik-kertas" || room.Settings.PaperID != "kertas-putih" ||
		room.Settings.FilterID != "asli" || room.Settings.BackgroundID != nil || room.Settings.CountdownSeconds != 5 {
		t.Fatalf("settings default = %#v", room.Settings)
	}
	if room.InvitePath != created.Invite.Path || room.InviteCode != created.Invite.Code {
		t.Fatalf("invite di snapshot pembuat = %q / %q", room.InvitePath, room.InviteCode)
	}
	nowMs := env.clock.Now().UnixMilli()
	if room.CreatedAt != formatTimestamp(env.clock.Now()) || room.ExpiresAt != formatTimestamp(env.clock.Now().Add(30*time.Minute)) {
		t.Fatalf("timestamp room = %q / %q", room.CreatedAt, room.ExpiresAt)
	}
	if room.ServerTimeMs != nowMs {
		t.Fatalf("server_time_ms = %d, want %d", room.ServerTimeMs, nowMs)
	}
	if len(created.Snapshot.Members) != 1 || len(created.Snapshot.Frames) != 0 {
		t.Fatalf("members/frames = %#v / %#v", created.Snapshot.Members, created.Snapshot.Frames)
	}

	// GET snapshot dan autentikasi.
	status, headers, raw := env.doJSON(http.MethodGet, "/api/v1/rooms/"+roomID, created.Token, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET snapshot host: status=%d body=%s", status, bodyString(raw))
	}
	if headers.Get("Cache-Control") != "no-store" || headers.Get("X-Request-ID") == "" {
		t.Fatalf("header snapshot = %v", headers)
	}
	var snap snapshotResponse
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Room.ID != roomID || len(snap.Members) != 1 || snap.Room.InviteCode != created.Invite.Code {
		t.Fatalf("snapshot host tidak sesuai: %#v", snap)
	}

	status, _, raw = env.doJSON(http.MethodGet, "/api/v1/rooms/"+roomID, "", nil, nil)
	if status != http.StatusUnauthorized || decodeErrorBody(t, raw).Code != "invalid_credential" {
		t.Fatalf("GET tanpa token: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.doJSON(http.MethodGet, "/api/v1/rooms/"+roomID, "token-palsu", nil, nil)
	if status != http.StatusUnauthorized || decodeErrorBody(t, raw).Code != "invalid_credential" {
		t.Fatalf("GET token palsu: status=%d body=%s", status, bodyString(raw))
	}

	other := env.mustCreateRoom(3, "Bima")
	status, _, raw = env.doJSON(http.MethodGet, "/api/v1/rooms/"+roomID, other.Token, nil, nil)
	if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "forbidden" {
		t.Fatalf("token room lain: status=%d body=%s", status, bodyString(raw))
	}

	// Token disimpan sebagai hash, bukan plaintext.
	var storedHash string
	if err := env.pool.QueryRow(context.Background(), `SELECT token_hash FROM room_members WHERE room_id = $1::uuid AND role = 'host'`, roomID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if storedHash == created.Token || storedHash != hashTokenString(created.Token) {
		t.Fatalf("token_hash tidak sesuai SHA-256")
	}
}

func TestRoomLobbySettingsReadyStart(t *testing.T) {
	env := newRoomEnv(t, func(c *Config) {
		c.RoomCreateRateLimit = 100
		c.RoomJoinRateLimit = 100
	})
	host := env.mustCreateRoom(2, "Alya")
	roomID := host.Snapshot.Room.ID
	code := host.Invite.Code

	// Validasi join & kode undangan.
	status, _, raw := env.joinRoom(roomID, "SALAHKOD", "Budi", "2026-12-16")
	if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "invalid_join_code" {
		t.Fatalf("kode salah: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.joinRoom("33333333-3333-4333-8333-333333333333", code, "Budi", "2026-12-16")
	if status != http.StatusNotFound || decodeErrorBody(t, raw).Code != "room_not_found" {
		t.Fatalf("room tidak ada: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.joinRoom(roomID, code, "A", "2026-12-16")
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("nama pendek join: status=%d body=%s", status, bodyString(raw))
	}

	participant := env.mustJoinRoom(roomID, code, "Budi Santoso")
	if participant.Token == "" || participant.Member.Role != "participant" || participant.Member.DisplayName != "Budi Santoso" {
		t.Fatalf("join response = %#v", participant)
	}
	if participant.Snapshot.Room.InviteCode != "" || participant.Snapshot.Room.InvitePath != "" {
		t.Fatalf("snapshot peserta membocorkan invite: %#v", participant.Snapshot.Room)
	}
	if len(participant.Snapshot.Members) != 2 || participant.Snapshot.Room.Seq != 2 {
		t.Fatalf("snapshot setelah join: seq=%d members=%d", participant.Snapshot.Room.Seq, len(participant.Snapshot.Members))
	}
	// Snapshot GET peserta juga tanpa invite.
	status, _, raw = env.doJSON(http.MethodGet, "/api/v1/rooms/"+roomID, participant.Token, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET peserta: %d", status)
	}
	if strings.Contains(string(raw), "invite_code") || strings.Contains(string(raw), "invite_path") {
		t.Fatalf("snapshot peserta memuat field invite: %s", bodyString(raw))
	}

	// Room penuh: join saat kapasitas penuh.
	status, _, raw = env.joinRoom(roomID, code, "Citra", "2026-12-16")
	if status != http.StatusConflict || decodeErrorBody(t, raw).Code != "room_full" {
		t.Fatalf("room penuh: status=%d body=%s", status, bodyString(raw))
	}

	// Hak akses pengaturan dan validasinya.
	status, _, raw = env.doJSON(http.MethodPatch, "/api/v1/rooms/"+roomID+"/settings", participant.Token,
		map[string]any{"countdown_seconds": 3}, nil)
	if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "forbidden" {
		t.Fatalf("peserta ubah settings: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.doJSON(http.MethodPatch, "/api/v1/rooms/"+roomID+"/settings", host.Token,
		map[string]any{"design_id": "tiket-malam"}, nil)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("desain tanpa varian 2: status=%d body=%s", status, bodyString(raw))
	}
	detail := decodeErrorBody(t, raw)
	if detail.Code != "validation_failed" || fieldErrorCode(t, detail, "design_id") != "invalid" {
		t.Fatalf("detail desain invalid = %#v", detail)
	}
	for _, tc := range []struct {
		payload map[string]any
		field   string
	}{
		{map[string]any{"paper_id": "kertas-tidak-ada"}, "paper_id"},
		{map[string]any{"filter_id": "filter-tidak-ada"}, "filter_id"},
		{map[string]any{"background_id": "latar-tidak-ada"}, "background_id"},
		{map[string]any{"countdown_seconds": 7}, "countdown_seconds"},
	} {
		status, _, raw := env.doJSON(http.MethodPatch, "/api/v1/rooms/"+roomID+"/settings", host.Token, tc.payload, nil)
		if status != http.StatusUnprocessableEntity {
			t.Fatalf("settings invalid %v: status=%d body=%s", tc.payload, status, bodyString(raw))
		}
		if fieldErrorCode(t, decodeErrorBody(t, raw), tc.field) == "" {
			t.Fatalf("field %s tidak dilaporkan", tc.field)
		}
	}
	status, _, raw = env.doJSON(http.MethodPatch, "/api/v1/rooms/"+roomID+"/settings", host.Token,
		map[string]any{"unknown": true}, nil)
	if status != http.StatusBadRequest || decodeErrorBody(t, raw).Code != "invalid_request" {
		t.Fatalf("settings field asing: status=%d body=%s", status, bodyString(raw))
	}

	settingsStatus, _, settingsRaw := env.doJSON(http.MethodPatch, "/api/v1/rooms/"+roomID+"/settings", host.Token, map[string]any{
		"design_id":         "film-perak",
		"paper_id":          "kertas-putih",
		"filter_id":         "asli",
		"background_id":     "latar-krem",
		"countdown_seconds": 3,
	}, nil)
	if settingsStatus != http.StatusOK {
		t.Fatalf("settings valid: status=%d body=%s", settingsStatus, bodyString(settingsRaw))
	}
	var settingsSnap snapshotResponse
	if err := json.Unmarshal(settingsRaw, &settingsSnap); err != nil {
		t.Fatal(err)
	}
	gotSettings := settingsSnap.Room.Settings
	if gotSettings.DesignID != "film-perak" || gotSettings.BackgroundID == nil || *gotSettings.BackgroundID != "latar-krem" || gotSettings.CountdownSeconds != 3 {
		t.Fatalf("settings tersimpan = %#v", gotSettings)
	}
	if settingsSnap.Room.Seq != 3 {
		t.Fatalf("seq setelah settings = %d, want 3", settingsSnap.Room.Seq)
	}
	// background_id null diterima.
	status, _, raw = env.doJSON(http.MethodPatch, "/api/v1/rooms/"+roomID+"/settings", host.Token,
		map[string]any{"background_id": nil}, nil)
	if status != http.StatusOK {
		t.Fatalf("background null: status=%d body=%s", status, bodyString(raw))
	}
	if err := json.Unmarshal(raw, &settingsSnap); err != nil {
		t.Fatal(err)
	}
	if settingsSnap.Room.Settings.BackgroundID != nil {
		t.Fatalf("background tidak menjadi null: %#v", settingsSnap.Room.Settings.BackgroundID)
	}

	// Ready dan mulai.
	status, _, raw = env.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/start", host.Token, map[string]any{}, nil)
	if status != http.StatusConflict || decodeErrorBody(t, raw).Code != "not_all_ready" {
		t.Fatalf("start belum siap: status=%d body=%s", status, bodyString(raw))
	}
	hostReady := env.setReady(roomID, host.Token, true)
	seqAfterReady := hostReady.Room.Seq
	again := env.setReady(roomID, host.Token, true)
	if again.Room.Seq != seqAfterReady {
		t.Fatalf("ready idempoten menaikkan seq: %d -> %d", seqAfterReady, again.Room.Seq)
	}
	status, _, raw = env.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/start", participant.Token, map[string]any{}, nil)
	if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "forbidden" {
		t.Fatalf("peserta start: status=%d body=%s", status, bodyString(raw))
	}
	env.setReady(roomID, participant.Token, true)

	started := env.startRoom(roomID, host.Token)
	startAt := env.clock.Now()
	if started.Room.State != "capturing" || started.Room.StartAt == nil || started.Room.CaptureAt == nil || started.Room.CaptureDeadline == nil {
		t.Fatalf("snapshot start = %#v", started.Room)
	}
	if *started.Room.StartAt != formatTimestamp(startAt) ||
		*started.Room.CaptureAt != formatTimestamp(startAt.Add(3*time.Second)) ||
		*started.Room.CaptureDeadline != formatTimestamp(startAt.Add(33*time.Second)) {
		t.Fatalf("timestamp start = %v / %v / %v", *started.Room.StartAt, *started.Room.CaptureAt, *started.Room.CaptureDeadline)
	}
	retry := env.startRoom(roomID, host.Token)
	if retry.Room.Seq != started.Room.Seq || *retry.Room.CaptureAt != *started.Room.CaptureAt {
		t.Fatalf("start retry mengubah state: %#v vs %#v", retry.Room, started.Room)
	}

	// Join setelah mulai (state dicek sebelum kapasitas).
	status, _, raw = env.joinRoom(roomID, code, "Citra", "2026-12-16")
	if status != http.StatusConflict || decodeErrorBody(t, raw).Code != "room_already_started" {
		t.Fatalf("join setelah mulai: status=%d body=%s", status, bodyString(raw))
	}

	// Settings/ready saat capturing ditolak.
	status, _, raw = env.doJSON(http.MethodPatch, "/api/v1/rooms/"+roomID+"/settings", host.Token,
		map[string]any{"countdown_seconds": 5}, nil)
	if status != http.StatusConflict || decodeErrorBody(t, raw).Code != "invalid_state" {
		t.Fatalf("settings saat capturing: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/ready", host.Token, map[string]any{"ready": false}, nil)
	if status != http.StatusConflict || decodeErrorBody(t, raw).Code != "invalid_state" {
		t.Fatalf("ready saat capturing: status=%d body=%s", status, bodyString(raw))
	}
}

func TestRoomFrameUploadAndContent(t *testing.T) {
	env := newRoomEnv(t, func(c *Config) {
		c.RoomCreateRateLimit = 100
		c.RoomJoinRateLimit = 100
		c.RoomFrameRateLimit = 100
	})
	host := env.mustCreateRoom(2, "Alya")
	roomID := host.Snapshot.Room.ID
	code := host.Invite.Code
	participant := env.mustJoinRoom(roomID, code, "Budi")
	env.setReady(roomID, host.Token, true)
	env.setReady(roomID, participant.Token, true)
	env.startRoom(roomID, host.Token)

	// Validasi urutan: Content-Type, ukuran, Idempotency-Key, gambar.
	status, _, raw := env.uploadFrame(roomID, host.Token, "frame-key-00000001", "text/plain", []byte("halo"))
	if status != http.StatusUnsupportedMediaType || decodeErrorBody(t, raw).Code != "unsupported_media_type" {
		t.Fatalf("content-type salah: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.uploadFrame(roomID, host.Token, "frame-key-00000002", "image/jpeg", make([]byte, maxFrameUploadBytes+1))
	if status != http.StatusRequestEntityTooLarge || decodeErrorBody(t, raw).Code != "payload_too_large" {
		t.Fatalf("body terlalu besar: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.uploadFrame(roomID, host.Token, "", "image/jpeg", testJPEG(t, 640, 480))
	if status != http.StatusBadRequest || decodeErrorBody(t, raw).Code != "invalid_request" {
		t.Fatalf("tanpa idempotency key: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.uploadFrame(roomID, host.Token, "pendek", "image/jpeg", testJPEG(t, 640, 480))
	if status != http.StatusBadRequest || decodeErrorBody(t, raw).Code != "invalid_request" {
		t.Fatalf("idempotency key pendek: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.uploadFrame(roomID, host.Token, "frame-key-00000003", "image/jpeg", []byte("bukan gambar"))
	if status != http.StatusUnprocessableEntity || decodeErrorBody(t, raw).Code != "invalid_frame" {
		t.Fatalf("bukan gambar: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.uploadFrame(roomID, host.Token, "frame-key-00000004", "image/jpeg", testJPEG(t, 120, 120))
	if status != http.StatusUnprocessableEntity || decodeErrorBody(t, raw).Code != "invalid_frame" {
		t.Fatalf("dimensi kecil: status=%d body=%s", status, bodyString(raw))
	}

	// Upload PNG besar dinormalisasi ke JPEG <= 1600 px.
	before := env.getSnapshot(roomID, host.Token)
	pngBody := testPNG(t, 2400, 1600)
	status, uploaded, raw := env.uploadFrame(roomID, host.Token, "frame-key-00000005", "image/png", pngBody)
	if status != http.StatusCreated {
		t.Fatalf("upload host: status=%d body=%s", status, bodyString(raw))
	}
	if uploaded.Frame.ContentType != "image/jpeg" || uploaded.Frame.Width != 1600 || uploaded.Frame.Height != 1067 ||
		uploaded.RoomState != "capturing" || uploaded.ResultReadyAt != nil || uploaded.MediaDeleteAt != nil {
		t.Fatalf("respons upload host = %#v", uploaded)
	}
	if uploaded.Frame.ParticipantID != host.Member.ID {
		t.Fatalf("participant_id = %q, want %q", uploaded.Frame.ParticipantID, host.Member.ID)
	}
	if uploaded.Seq != before.Room.Seq+1 {
		t.Fatalf("seq upload = %d, want %d", uploaded.Seq, before.Room.Seq+1)
	}
	firstFrameID := uploaded.Frame.ID
	if !fileExists(env.mediaPath(roomID, firstFrameID)) {
		t.Fatal("berkas frame host tidak tersimpan")
	}
	if len(raw) == 0 {
		t.Fatal("respons upload kosong")
	}

	// Replay kunci+body sama -> 200 body identik tanpa menulis ulang.
	status, replay, replayRaw := env.uploadFrame(roomID, host.Token, "frame-key-00000005", "image/png", pngBody)
	if status != http.StatusOK {
		t.Fatalf("replay upload: status=%d body=%s", status, bodyString(replayRaw))
	}
	if bodyString(replayRaw) != bodyString(raw) {
		t.Fatalf("body replay berbeda:\n got %s\nwant %s", replayRaw, raw)
	}
	if replay.Frame.ID != firstFrameID {
		t.Fatalf("replay frame id = %q, want %q", replay.Frame.ID, firstFrameID)
	}
	snapAfterReplay := env.getSnapshot(roomID, host.Token)
	if snapAfterReplay.Room.Seq != uploaded.Seq || len(snapAfterReplay.Frames) != 1 {
		t.Fatalf("replay mengubah state: seq=%d frames=%d", snapAfterReplay.Room.Seq, len(snapAfterReplay.Frames))
	}

	// Kunci sama body berbeda -> 409 idempotency_conflict.
	otherJPEG := testJPEG(t, 800, 600)
	status, _, raw = env.uploadFrame(roomID, host.Token, "frame-key-00000005", "image/jpeg", otherJPEG)
	if status != http.StatusConflict || decodeErrorBody(t, raw).Code != "idempotency_conflict" {
		t.Fatalf("konflik idempotensi: status=%d body=%s", status, bodyString(raw))
	}

	// Kunci baru menggantikan frame host dan menghapus berkas lama.
	status, replaced, raw := env.uploadFrame(roomID, host.Token, "frame-key-00000006", "image/jpeg", otherJPEG)
	if status != http.StatusCreated {
		t.Fatalf("upload pengganti: status=%d body=%s", status, bodyString(raw))
	}
	if replaced.Frame.ID == firstFrameID || fileExists(env.mediaPath(roomID, firstFrameID)) {
		t.Fatalf("frame lama tidak diganti/dihapus: %q", replaced.Frame.ID)
	}
	snapAfterReplace := env.getSnapshot(roomID, host.Token)
	if len(snapAfterReplace.Frames) != 1 || snapAfterReplace.Frames[0].ID != replaced.Frame.ID {
		t.Fatalf("frames setelah penggantian = %#v", snapAfterReplace.Frames)
	}
	hostFrameID := replaced.Frame.ID

	// Consent anggota: simulasikan versi kebijakan anggota belum berlaku.
	if _, err := env.pool.Exec(context.Background(), `UPDATE room_members SET consent_policy_version = '2020-01-01' WHERE id = $1::uuid`, participant.Member.ID); err != nil {
		t.Fatal(err)
	}
	status, _, raw = env.uploadFrame(roomID, participant.Token, "frame-key-00000007", "image/jpeg", testJPEG(t, 700, 700))
	if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "consent_required" {
		t.Fatalf("upload tanpa consent berlaku: status=%d body=%s", status, bodyString(raw))
	}
	snapConsent := env.getSnapshot(roomID, participant.Token)
	foundConsentFalse := false
	for _, member := range snapConsent.Members {
		if member.ID == participant.Member.ID && !member.ConsentCurrent {
			foundConsentFalse = true
		}
	}
	if !foundConsentFalse {
		t.Fatalf("snapshot tidak menunjukkan consent_current=false: %#v", snapConsent.Members)
	}
	status, _, raw = env.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/consent", participant.Token,
		map[string]any{"accepted": true, "policy_version": "2026-12-16"}, nil)
	if status != http.StatusOK {
		t.Fatalf("POST consent: status=%d body=%s", status, bodyString(raw))
	}
	if strings.Contains(string(raw), `"consent_current":false`) {
		t.Fatalf("snapshot setelah consent masih false: %s", bodyString(raw))
	}

	// Frame terakhir peserta membuat room result_available dan seq +3.
	beforeFinal := env.getSnapshot(roomID, host.Token)
	participantJPEG := testJPEG(t, 900, 700)
	status, finalResp, finalRaw := env.uploadFrame(roomID, participant.Token, "frame-key-00000008", "image/jpeg", participantJPEG)
	if status != http.StatusCreated {
		t.Fatalf("upload frame final: status=%d body=%s", status, bodyString(finalRaw))
	}
	now := env.clock.Now()
	if finalResp.RoomState != "result_available" || finalResp.ResultReadyAt == nil || finalResp.MediaDeleteAt == nil {
		t.Fatalf("respons frame final = %#v", finalResp)
	}
	if *finalResp.ResultReadyAt != formatTimestamp(now) || *finalResp.MediaDeleteAt != formatTimestamp(now.Add(15*time.Minute)) {
		t.Fatalf("timestamp retensi = %v / %v", *finalResp.ResultReadyAt, *finalResp.MediaDeleteAt)
	}
	if finalResp.Seq != beforeFinal.Room.Seq+3 {
		t.Fatalf("seq final = %d, want %d", finalResp.Seq, beforeFinal.Room.Seq+3)
	}
	finalSeq := finalResp.Seq

	// Replay unggahan terakhir setelah result_available tetap 200.
	status, replayFinal, replayFinalRaw := env.uploadFrame(roomID, participant.Token, "frame-key-00000008", "image/jpeg", participantJPEG)
	if status != http.StatusOK {
		t.Fatalf("replay final: status=%d body=%s", status, bodyString(replayFinalRaw))
	}
	if bodyString(replayFinalRaw) != bodyString(finalRaw) || replayFinal.Frame.ID != finalResp.Frame.ID {
		t.Fatalf("replay final tidak identik")
	}
	// Unggahan baru di luar capturing ditolak.
	status, _, raw = env.uploadFrame(roomID, host.Token, "frame-key-00000009", "image/jpeg", testJPEG(t, 640, 480))
	if status != http.StatusConflict || decodeErrorBody(t, raw).Code != "invalid_state" {
		t.Fatalf("upload di result_available: status=%d body=%s", status, bodyString(raw))
	}
	if env.getSnapshot(roomID, host.Token).Room.Seq != finalSeq {
		t.Fatal("replay/penolakan mengubah seq")
	}

	// Akses byte frame.
	contentPath := "/api/v1/rooms/" + roomID + "/frames/" + finalResp.Frame.ID + "/content"
	status, headers, content := env.doRaw(http.MethodGet, contentPath, host.Token, nil, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET content: status=%d body=%s", status, bodyString(content))
	}
	if headers.Get("Content-Type") != "image/jpeg" ||
		headers.Get("Cache-Control") != "private, no-store" ||
		headers.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("header content = %v", headers)
	}
	fileBytes, err := readFile(env.mediaPath(roomID, finalResp.Frame.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(content, fileBytes) {
		t.Fatal("byte respons content berbeda dengan berkas tersimpan")
	}
	width, height := decodeJPEGSize(t, content)
	if width != 900 || height != 700 {
		t.Fatalf("dimensi content = %dx%d, want 900x700", width, height)
	}

	// Semua anggota room boleh mengambil byte frame room yang sama.
	status, _, _ = env.doRaw(http.MethodGet, "/api/v1/rooms/"+roomID+"/frames/"+hostFrameID+"/content", participant.Token, nil, "", nil)
	if status != http.StatusOK {
		t.Fatalf("peserta ambil frame host: status=%d", status)
	}
	// Token room lain ditolak.
	other := env.mustCreateRoom(3, "Citra")
	status, _, raw = env.doRaw(http.MethodGet, contentPath, other.Token, nil, "", nil)
	if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "forbidden" {
		t.Fatalf("token room lain content: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.doRaw(http.MethodGet, contentPath, "", nil, "", nil)
	if status != http.StatusUnauthorized || decodeErrorBody(t, raw).Code != "invalid_credential" {
		t.Fatalf("content tanpa token: status=%d body=%s", status, bodyString(raw))
	}
	// Frame milik room lain / tidak ada.
	if _, err := env.pool.Exec(context.Background(), `UPDATE rooms SET state = 'result_available', result_ready_at = $2, media_delete_at = $3 WHERE id = $1::uuid`,
		other.Snapshot.Room.ID, env.clock.Now(), env.clock.Now().Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	status, _, raw = env.doRaw(http.MethodGet, "/api/v1/rooms/"+other.Snapshot.Room.ID+"/frames/"+finalResp.Frame.ID+"/content", other.Token, nil, "", nil)
	if status != http.StatusNotFound || decodeErrorBody(t, raw).Code != "frame_not_found" {
		t.Fatalf("frame bukan milik room: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.doRaw(http.MethodGet, "/api/v1/rooms/"+roomID+"/frames/44444444-4444-4444-8444-444444444444/content", host.Token, nil, "", nil)
	if status != http.StatusNotFound || decodeErrorBody(t, raw).Code != "frame_not_found" {
		t.Fatalf("frame tidak ada: status=%d body=%s", status, bodyString(raw))
	}

	// Consent dicabut/versi berubah -> akses byte ditolak 403 consent_required.
	if _, err := env.pool.Exec(context.Background(), `UPDATE room_members SET consent_policy_version = 'lama' WHERE id = $1::uuid`, host.Member.ID); err != nil {
		t.Fatal(err)
	}
	status, _, raw = env.doRaw(http.MethodGet, contentPath, host.Token, nil, "", nil)
	if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "consent_required" {
		t.Fatalf("content tanpa consent berlaku: status=%d body=%s", status, bodyString(raw))
	}
	if _, err := env.pool.Exec(context.Background(), `UPDATE room_members SET consent_policy_version = '2026-12-16' WHERE id = $1::uuid`, host.Member.ID); err != nil {
		t.Fatal(err)
	}

	// Tutup room oleh host: idempoten, akses langsung ditolak.
	status, _, raw = env.doJSON(http.MethodDelete, "/api/v1/rooms/"+roomID, participant.Token, nil, nil)
	if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "forbidden" {
		t.Fatalf("peserta tutup room: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.doJSON(http.MethodDelete, "/api/v1/rooms/"+roomID, host.Token, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("host tutup room: status=%d body=%s", status, bodyString(raw))
	}
	var closedSnap snapshotResponse
	if err := json.Unmarshal(raw, &closedSnap); err != nil {
		t.Fatal(err)
	}
	if closedSnap.Room.State != "closed" || closedSnap.Room.CloseReason == nil || *closedSnap.Room.CloseReason != "host_closed" ||
		closedSnap.Room.ClosedAt == nil || closedSnap.Room.MediaDeleteAt == nil {
		t.Fatalf("snapshot tutup = %#v", closedSnap.Room)
	}
	deleteSeq := closedSnap.Room.Seq
	status, _, raw = env.doJSON(http.MethodDelete, "/api/v1/rooms/"+roomID, host.Token, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("DELETE retry: status=%d body=%s", status, bodyString(raw))
	}
	if err := json.Unmarshal(raw, &closedSnap); err != nil {
		t.Fatal(err)
	}
	if closedSnap.Room.State != "closed" || closedSnap.Room.Seq != deleteSeq {
		t.Fatalf("DELETE retry mengubah terminal: seq=%d want %d", closedSnap.Room.Seq, deleteSeq)
	}
	status, _, raw = env.doRaw(http.MethodGet, contentPath, host.Token, nil, "", nil)
	if status != http.StatusGone || decodeErrorBody(t, raw).Code != "room_closed" {
		t.Fatalf("content setelah room ditutup: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.doJSON(http.MethodGet, "/api/v1/rooms/"+roomID, host.Token, nil, nil)
	if status != http.StatusGone || decodeErrorBody(t, raw).Code != "room_closed" {
		t.Fatalf("GET snapshot setelah ditutup: status=%d body=%s", status, bodyString(raw))
	}
}

func TestRoomCompletesWithFewerMembersThanCapacity(t *testing.T) {
	env := newRoomEnv(t, func(c *Config) {
		c.RoomCreateRateLimit = 100
		c.RoomJoinRateLimit = 100
		c.RoomFrameRateLimit = 100
	})
	for _, capacity := range []int{3, 4} {
		host := env.mustCreateRoom(capacity, "Alya")
		roomID := host.Snapshot.Room.ID
		participant := env.mustJoinRoom(roomID, host.Invite.Code, "Budi")
		env.setReady(roomID, host.Token, true)
		env.setReady(roomID, participant.Token, true)
		started := env.startRoom(roomID, host.Token)
		if started.Room.State != "capturing" || started.Room.Capacity != capacity {
			t.Fatalf("kapasitas %d: snapshot start = %#v", capacity, started.Room)
		}

		status, first, raw := env.uploadFrame(roomID, host.Token, "fewer-members-key-0001", "image/jpeg", testJPEG(t, 640, 480))
		if status != http.StatusCreated || first.RoomState != "capturing" || first.ResultReadyAt != nil {
			t.Fatalf("kapasitas %d: unggahan pertama status=%d body=%s", capacity, status, bodyString(raw))
		}
		status, second, raw := env.uploadFrame(roomID, participant.Token, "fewer-members-key-0002", "image/jpeg", testJPEG(t, 800, 600))
		if status != http.StatusCreated {
			t.Fatalf("kapasitas %d: unggahan kedua status=%d body=%s", capacity, status, bodyString(raw))
		}
		now := env.clock.Now()
		if second.RoomState != "result_available" || second.ResultReadyAt == nil || second.MediaDeleteAt == nil {
			t.Fatalf("kapasitas %d: unggahan terakhir = %#v", capacity, second)
		}
		if *second.ResultReadyAt != formatTimestamp(now) || *second.MediaDeleteAt != formatTimestamp(now.Add(15*time.Minute)) {
			t.Fatalf("kapasitas %d: timestamp retensi = %v / %v", capacity, *second.ResultReadyAt, *second.MediaDeleteAt)
		}
		snap := env.getSnapshot(roomID, host.Token)
		if snap.Room.State != "result_available" || len(snap.Frames) != 2 || len(snap.Members) != 2 {
			t.Fatalf("kapasitas %d: snapshot akhir state=%s members=%d frames=%d", capacity, snap.Room.State, len(snap.Members), len(snap.Frames))
		}
	}
}

func bodyString(b []byte) string {
	return string(bytes.TrimSpace(b))
}
