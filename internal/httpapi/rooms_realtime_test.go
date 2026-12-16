package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
)

func wsEndpoint(serverURL, roomID, ticket string) string {
	return strings.Replace(serverURL, "http", "ws", 1) + "/api/v1/rooms/" + roomID + "/events?ticket=" + url.QueryEscape(ticket)
}

func dialWS(serverURL, roomID, ticket string, header http.Header) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return websocket.Dial(ctx, wsEndpoint(serverURL, roomID, ticket), &websocket.DialOptions{HTTPHeader: header})
}

func dialWSStatus(t *testing.T, serverURL, roomID, ticket string, header http.Header) (*websocket.Conn, int, []byte) {
	t.Helper()
	conn, resp, err := dialWS(serverURL, roomID, ticket, header)
	if err == nil {
		return conn, http.StatusSwitchingProtocols, nil
	}
	if resp == nil {
		t.Fatalf("dial WS gagal tanpa respons: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return nil, resp.StatusCode, body
}

func readWS(t *testing.T, conn *websocket.Conn, timeout time.Duration) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	messageType, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("membaca WS: %v", err)
	}
	if messageType != websocket.MessageText {
		t.Fatalf("tipe pesan WS = %v, want text", messageType)
	}
	var msg map[string]any
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("pesan WS bukan JSON: %v (%s)", err, string(data))
	}
	return msg
}

func readWSMatching(t *testing.T, conn *websocket.Conn, timeout time.Duration, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatal("timeout menunggu event WS yang cocok")
		}
		ctx, cancel := context.WithTimeout(context.Background(), remaining)
		messageType, data, err := conn.Read(ctx)
		cancel()
		if err != nil {
			t.Fatalf("WS berakhir saat menunggu event: %v", err)
		}
		if messageType != websocket.MessageText {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatalf("pesan WS bukan JSON: %v", err)
		}
		if match(msg) {
			return msg
		}
	}
}

func readWSUntilClose(t *testing.T, conn *websocket.Conn, timeout time.Duration) ([]map[string]any, websocket.StatusCode) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var messages []map[string]any
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("timeout menunggu penutupan WS; pesan=%v", messages)
		}
		ctx, cancel := context.WithTimeout(context.Background(), remaining)
		messageType, data, err := conn.Read(ctx)
		cancel()
		if err != nil {
			return messages, websocket.CloseStatus(err)
		}
		if messageType == websocket.MessageText {
			var msg map[string]any
			if json.Unmarshal(data, &msg) == nil {
				messages = append(messages, msg)
			}
		}
	}
}

func num(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}

func mapOf(t *testing.T, msg map[string]any, key string) map[string]any {
	t.Helper()
	value, ok := msg[key].(map[string]any)
	if !ok {
		t.Fatalf("field %q bukan objek: %#v", key, msg[key])
	}
	return value
}

func parseTimestamp(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse("2006-01-02T15:04:05.000Z", value)
	if err != nil {
		t.Fatalf("timestamp %q tidak valid: %v", value, err)
	}
	return parsed
}

func TestRoomWebSocketEventsReconnectClose(t *testing.T) {
	env := newRoomEnv(t, func(c *Config) {
		c.RoomCreateRateLimit = 100
		c.RoomJoinRateLimit = 100
		c.RoomFrameRateLimit = 100
	})
	host := env.mustCreateRoom(2, "Alya")
	roomID := host.Snapshot.Room.ID
	code := host.Invite.Code
	participant := env.mustJoinRoom(roomID, code, "Budi")

	// Tiket: wajib bearer, sekali pakai, terikat room, berumur 30 detik.
	status, _, raw := env.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/events-ticket", "", map[string]any{}, nil)
	if status != http.StatusUnauthorized || decodeErrorBody(t, raw).Code != "invalid_credential" {
		t.Fatalf("tiket tanpa bearer: status=%d body=%s", status, bodyString(raw))
	}
	status, ticket1, raw := env.issueTicket(roomID, host.Token)
	if status != http.StatusCreated || ticket1.Ticket == "" {
		t.Fatalf("issue tiket: status=%d body=%s", status, bodyString(raw))
	}
	if ticket1.ExpiresAt != formatTimestamp(env.clock.Now().Add(30*time.Second)) {
		t.Fatalf("expires_at tiket = %q", ticket1.ExpiresAt)
	}
	_, status, body := dialWSStatus(t, env.server.URL, roomID, "", nil)
	if status != http.StatusUnauthorized || decodeErrorBody(t, body).Code != "invalid_credential" {
		t.Fatalf("WS tanpa tiket: status=%d body=%s", status, bodyString(body))
	}
	_, status, body = dialWSStatus(t, env.server.URL, roomID, "tiket-palsu", nil)
	if status != http.StatusUnauthorized || decodeErrorBody(t, body).Code != "invalid_credential" {
		t.Fatalf("WS tiket palsu: status=%d body=%s", status, bodyString(body))
	}

	// Tiket untuk room salah ditolak dan hangus.
	status, wrongRoomTicket, _ := env.issueTicket(roomID, host.Token)
	if status != http.StatusCreated {
		t.Fatal("gagal issue tiket room salah")
	}
	_, status, body = dialWSStatus(t, env.server.URL, "66666666-6666-4666-8666-666666666666", wrongRoomTicket.Ticket, nil)
	if status != http.StatusUnauthorized || decodeErrorBody(t, body).Code != "invalid_credential" {
		t.Fatalf("WS tiket room salah: status=%d body=%s", status, bodyString(body))
	}

	hostConn, status, body := dialWSStatus(t, env.server.URL, roomID, ticket1.Ticket, nil)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("dial host WS: status=%d body=%s", status, bodyString(body))
	}
	// Pemakaian ulang tiket yang sama ditolak.
	_, status, body = dialWSStatus(t, env.server.URL, roomID, ticket1.Ticket, nil)
	if status != http.StatusUnauthorized || decodeErrorBody(t, body).Code != "invalid_credential" {
		t.Fatalf("tiket sekali pakai: status=%d body=%s", status, bodyString(body))
	}

	snapshotMsg := readWS(t, hostConn, 2*time.Second)
	if snapshotMsg["type"] != "snapshot" || snapshotMsg["room_id"] != roomID {
		t.Fatalf("pesan pertama bukan snapshot: %#v", snapshotMsg)
	}
	snapshotSeq := num(snapshotMsg["seq"])
	snap := mapOf(t, snapshotMsg, "snapshot")
	snapRoom := mapOf(t, snap, "room")
	if snapRoom["id"] != roomID || num(snapRoom["seq"]) != snapshotSeq || snapshotMsg["server_time_ms"] == nil {
		t.Fatalf("snapshot awal = %#v", snapshotMsg)
	}
	members := snap["members"].([]any)
	if len(members) != 2 {
		t.Fatalf("snapshot awal members = %d", len(members))
	}
	connectedByID := map[string]bool{}
	for _, rawMember := range members {
		m := rawMember.(map[string]any)
		connectedByID[m["id"].(string)] = m["connected"].(bool)
	}
	if !connectedByID[host.Member.ID] || connectedByID[participant.Member.ID] {
		t.Fatalf("connected snapshot awal = %#v", connectedByID)
	}

	// Koneksi host memicu participant.updated connected=true.
	presence := readWSMatching(t, hostConn, 2*time.Second, func(msg map[string]any) bool {
		return msg["type"] == "participant.updated"
	})
	presenceMember := mapOf(t, presence, "member")
	if presenceMember["id"] != host.Member.ID || presenceMember["connected"] != true || num(presence["seq"]) <= snapshotSeq {
		t.Fatalf("event presence host = %#v", presence)
	}

	// time_sync.
	clientTime := env.clock.Now().UnixMilli()
	syncPayload := map[string]any{"type": "time_sync", "id": "sync-1", "client_time_ms": clientTime}
	syncBytes, _ := json.Marshal(syncPayload)
	writeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	if err := hostConn.Write(writeCtx, websocket.MessageText, syncBytes); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	syncReply := readWS(t, hostConn, 2*time.Second)
	if syncReply["type"] != "time_sync" || syncReply["id"] != "sync-1" ||
		num(syncReply["client_time_ms"]) != clientTime || num(syncReply["server_time_ms"]) != clientTime {
		t.Fatalf("balasan time_sync = %#v", syncReply)
	}

	// Peserta terhubung.
	status, ticket2, raw := env.issueTicket(roomID, participant.Token)
	if status != http.StatusCreated {
		t.Fatalf("tiket peserta: %d %s", status, bodyString(raw))
	}
	participantConn, status, body := dialWSStatus(t, env.server.URL, roomID, ticket2.Ticket, nil)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("dial peserta WS: status=%d body=%s", status, bodyString(body))
	}
	participantSnapshot := readWS(t, participantConn, 2*time.Second)
	if participantSnapshot["type"] != "snapshot" {
		t.Fatalf("pesan pertama peserta = %#v", participantSnapshot)
	}
	for _, conn := range []*websocket.Conn{hostConn, participantConn} {
		msg := readWSMatching(t, conn, 2*time.Second, func(m map[string]any) bool {
			member, _ := m["member"].(map[string]any)
			return m["type"] == "participant.updated" && member != nil && member["id"] == participant.Member.ID && member["connected"] == true
		})
		if num(msg["seq"]) <= snapshotSeq {
			t.Fatalf("seq presence peserta = %d", num(msg["seq"]))
		}
	}

	// Event mutasi HTTP.
	env.setReady(roomID, host.Token, true)
	for _, conn := range []*websocket.Conn{hostConn, participantConn} {
		msg := readWSMatching(t, conn, 2*time.Second, func(m map[string]any) bool {
			member, _ := m["member"].(map[string]any)
			return m["type"] == "participant.updated" && member != nil && member["id"] == host.Member.ID && member["ready"] == true
		})
		if num(msg["seq"]) <= 0 {
			t.Fatalf("seq ready host = %#v", msg)
		}
	}
	env.setReady(roomID, participant.Token, true)
	for _, conn := range []*websocket.Conn{hostConn, participantConn} {
		readWSMatching(t, conn, 2*time.Second, func(m map[string]any) bool {
			member, _ := m["member"].(map[string]any)
			return m["type"] == "participant.updated" && member != nil && member["id"] == participant.Member.ID && member["ready"] == true
		})
	}

	status, _, raw = env.doJSON(http.MethodPatch, "/api/v1/rooms/"+roomID+"/settings", host.Token,
		map[string]any{"countdown_seconds": 3}, nil)
	if status != http.StatusOK {
		t.Fatalf("settings WS flow: %d %s", status, bodyString(raw))
	}
	for _, conn := range []*websocket.Conn{hostConn, participantConn} {
		msg := readWSMatching(t, conn, 2*time.Second, func(m map[string]any) bool {
			return m["type"] == "settings.updated"
		})
		settings := mapOf(t, msg, "settings")
		if num(settings["countdown_seconds"]) != 3 {
			t.Fatalf("settings.updated = %#v", msg)
		}
	}

	started := env.startRoom(roomID, host.Token)
	startSeq := started.Room.Seq
	for _, conn := range []*websocket.Conn{hostConn, participantConn} {
		msg := readWSMatching(t, conn, 2*time.Second, func(m map[string]any) bool {
			return m["type"] == "room.state_changed"
		})
		if msg["state"] != "capturing" || num(msg["seq"]) != startSeq || msg["capture_at"] == nil {
			t.Fatalf("room.state_changed start = %#v", msg)
		}
	}

	hostJPEG := testJPEG(t, 640, 480)
	status, hostUpload, raw := env.uploadFrame(roomID, host.Token, "ws-frame-key-00001", "image/jpeg", hostJPEG)
	if status != http.StatusCreated {
		t.Fatalf("upload host WS flow: %d %s", status, bodyString(raw))
	}
	for _, conn := range []*websocket.Conn{hostConn, participantConn} {
		msg := readWSMatching(t, conn, 2*time.Second, func(m map[string]any) bool {
			return m["type"] == "frame.received"
		})
		frame := mapOf(t, msg, "frame")
		if frame["id"] != hostUpload.Frame.ID || num(msg["seq"]) != hostUpload.Seq || msg["server_time_ms"] == nil {
			t.Fatalf("frame.received = %#v", msg)
		}
		if _, leaked := frame["data"]; leaked {
			t.Fatalf("frame.received membocorkan byte: %#v", frame)
		}
	}

	participantJPEG := testJPEG(t, 800, 600)
	status, participantUpload, raw := env.uploadFrame(roomID, participant.Token, "ws-frame-key-00002", "image/jpeg", participantJPEG)
	if status != http.StatusCreated {
		t.Fatalf("upload peserta WS flow: %d %s", status, bodyString(raw))
	}
	if participantUpload.RoomState != "result_available" {
		t.Fatalf("upload peserta room_state = %q", participantUpload.RoomState)
	}
	for _, conn := range []*websocket.Conn{hostConn, participantConn} {
		frameMsg := readWSMatching(t, conn, 2*time.Second, func(m map[string]any) bool { return m["type"] == "frame.received" })
		stateMsg := readWSMatching(t, conn, 2*time.Second, func(m map[string]any) bool { return m["type"] == "room.state_changed" })
		resultMsg := readWSMatching(t, conn, 2*time.Second, func(m map[string]any) bool { return m["type"] == "result.ready" })
		if num(frameMsg["seq"]) != participantUpload.Seq-2 ||
			num(stateMsg["seq"]) != participantUpload.Seq-1 ||
			stateMsg["state"] != "result_available" ||
			num(resultMsg["seq"]) != participantUpload.Seq {
			t.Fatalf("urutan event frame final: frame=%v state=%v result=%v", frameMsg["seq"], stateMsg["seq"], resultMsg["seq"])
		}
		if resultMsg["result_ready_at"] != *participantUpload.ResultReadyAt || resultMsg["media_delete_at"] != *participantUpload.MediaDeleteAt {
			t.Fatalf("result.ready = %#v", resultMsg)
		}
	}

	// Putus koneksi host -> presence connected=false terkirim ke peserta.
	hostConn.CloseNow()
	disconnectMsg := readWSMatching(t, participantConn, 2*time.Second, func(m map[string]any) bool {
		member, _ := m["member"].(map[string]any)
		return m["type"] == "participant.updated" && member != nil && member["id"] == host.Member.ID && member["connected"] == false
	})
	if num(disconnectMsg["seq"]) <= participantUpload.Seq {
		t.Fatalf("seq disconnect = %d", num(disconnectMsg["seq"]))
	}

	// Reconnect host: snapshot baru lebih dulu, lalu presence connected=true.
	status, ticket3, raw := env.issueTicket(roomID, host.Token)
	if status != http.StatusCreated {
		t.Fatalf("tiket reconnect: %d %s", status, bodyString(raw))
	}
	hostConn2, status, body := dialWSStatus(t, env.server.URL, roomID, ticket3.Ticket, nil)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("dial reconnect: status=%d body=%s", status, bodyString(body))
	}
	reconnectSnapshot := readWS(t, hostConn2, 2*time.Second)
	if reconnectSnapshot["type"] != "snapshot" {
		t.Fatalf("snapshot reconnect = %#v", reconnectSnapshot)
	}
	reSnap := mapOf(t, reconnectSnapshot, "snapshot")
	reRoom := mapOf(t, reSnap, "room")
	if reRoom["state"] != "result_available" || len(reSnap["frames"].([]any)) != 2 {
		t.Fatalf("snapshot reconnect isi = %#v", reSnap)
	}
	if num(reconnectSnapshot["seq"]) != num(reRoom["seq"]) {
		t.Fatalf("seq snapshot reconnect tidak konsisten")
	}
	for _, conn := range []*websocket.Conn{hostConn2, participantConn} {
		msg := readWSMatching(t, conn, 2*time.Second, func(m map[string]any) bool {
			member, _ := m["member"].(map[string]any)
			return m["type"] == "participant.updated" && member != nil && member["id"] == host.Member.ID && member["connected"] == true
		})
		if num(msg["seq"]) <= num(reconnectSnapshot["seq"]) {
			t.Fatalf("seq presence reconnect = %d", num(msg["seq"]))
		}
	}

	// Tutup room: room.state_changed lalu WS ditutup kode 1000.
	status, _, raw = env.doJSON(http.MethodDelete, "/api/v1/rooms/"+roomID, host.Token, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("DELETE room WS flow: %d %s", status, bodyString(raw))
	}
	hostMsgs, hostClose := readWSUntilClose(t, hostConn2, 3*time.Second)
	participantMsgs, participantClose := readWSUntilClose(t, participantConn, 3*time.Second)
	if hostClose != websocket.StatusNormalClosure || participantClose != websocket.StatusNormalClosure {
		t.Fatalf("kode tutup WS = %v / %v, want 1000", hostClose, participantClose)
	}
	for _, messages := range [][]map[string]any{hostMsgs, participantMsgs} {
		found := false
		for _, msg := range messages {
			if msg["type"] == "room.state_changed" && msg["state"] == "closed" && msg["close_reason"] == "host_closed" {
				found = true
			}
		}
		if !found {
			t.Fatalf("room.state_changed closed tidak diterima sebelum close: %#v", messages)
		}
	}

	// Tiket yang diterbitkan setelah room ditutup ditolak 410 saat upgrade.
	status, closedTicket, raw := env.issueTicket(roomID, host.Token)
	if status != http.StatusCreated {
		t.Fatalf("tiket room closed: %d %s", status, bodyString(raw))
	}
	_, status, body = dialWSStatus(t, env.server.URL, roomID, closedTicket.Ticket, nil)
	if status != http.StatusGone || decodeErrorBody(t, body).Code != "room_closed" {
		t.Fatalf("WS room closed: status=%d body=%s", status, bodyString(body))
	}
}

func TestRoomTicketExpiryAndOrigin(t *testing.T) {
	env := newRoomEnv(t, func(c *Config) {
		c.PublicOrigin = "http://127.0.0.1:4173"
		c.RoomCreateRateLimit = 100
	})
	host := env.mustCreateRoom(2, "Alya")
	roomID := host.Snapshot.Room.ID

	status, ticket, raw := env.issueTicket(roomID, host.Token)
	if status != http.StatusCreated {
		t.Fatalf("tiket: %d %s", status, bodyString(raw))
	}
	env.clock.Advance(30 * time.Second)
	_, status, body := dialWSStatus(t, env.server.URL, roomID, ticket.Ticket, nil)
	if status != http.StatusUnauthorized || decodeErrorBody(t, body).Code != "invalid_credential" {
		t.Fatalf("tiket kedaluwarsa: status=%d body=%s", status, bodyString(body))
	}

	// Origin asing ditolak sebelum upgrade.
	status, originTicket, _ := env.issueTicket(roomID, host.Token)
	if status != http.StatusCreated {
		t.Fatal("gagal issue tiket origin")
	}
	evil := http.Header{"Origin": []string{"http://evil.example"}}
	_, status, body = dialWSStatus(t, env.server.URL, roomID, originTicket.Ticket, evil)
	if status == http.StatusSwitchingProtocols || status == 0 {
		t.Fatalf("origin asing tidak ditolak: status=%d body=%s", status, bodyString(body))
	}

	// Origin PUBLIC_ORIGIN diizinkan.
	status, goodTicket, _ := env.issueTicket(roomID, host.Token)
	if status != http.StatusCreated {
		t.Fatal("gagal issue tiket origin baik")
	}
	allowed := http.Header{"Origin": []string{"http://127.0.0.1:4173"}}
	conn, status, body := dialWSStatus(t, env.server.URL, roomID, goodTicket.Ticket, allowed)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("origin diizinkan ditolak: status=%d body=%s", status, bodyString(body))
	}
	defer conn.CloseNow()
	msg := readWS(t, conn, 2*time.Second)
	if msg["type"] != "snapshot" {
		t.Fatalf("snapshot origin test = %#v", msg)
	}
}

func TestRoomLifecycleCleanupLogs(t *testing.T) {
	env := newRoomEnv(t, func(c *Config) {
		c.RoomCreateRateLimit = 100
		c.RoomJoinRateLimit = 100
		c.RoomFrameRateLimit = 100
	})
	ctx := context.Background()
	secrets := []string{}

	// 1. waiting -> expired waiting_expired -> cleanup hapus baris.
	room1 := env.mustCreateRoom(2, "Rahasia Satu")
	room1ID := room1.Snapshot.Room.ID
	secrets = append(secrets, room1.Token, room1.Invite.Code, "Rahasia Satu", room1ID)
	env.clock.Advance(30 * time.Minute)
	status, _, raw := env.doJSON(http.MethodGet, "/api/v1/rooms/"+room1ID, room1.Token, nil, nil)
	if status != http.StatusGone || decodeErrorBody(t, raw).Code != "room_expired" {
		t.Fatalf("waiting expired: status=%d body=%s", status, bodyString(raw))
	}
	var roomState, closeReason string
	if err := env.pool.QueryRow(ctx, `SELECT state, close_reason FROM rooms WHERE id = $1::uuid`, room1ID).Scan(&roomState, &closeReason); err != nil {
		t.Fatal(err)
	}
	if roomState != "expired" || closeReason != "waiting_expired" {
		t.Fatalf("state room1 = %s / %s", roomState, closeReason)
	}
	status, _, raw = env.joinRoom(room1ID, room1.Invite.Code, "Terlambat", "2026-12-16")
	if status != http.StatusGone || decodeErrorBody(t, raw).Code != "room_expired" {
		t.Fatalf("join room expired: status=%d body=%s", status, bodyString(raw))
	}
	env.handler.api.cleanupRoomsOnce(ctx)
	assertRoomGone(t, env.pool, room1ID)

	// 2. capturing lewat deadline tanpa frame lengkap -> 409 capture_closed/410 room_closed capture_incomplete.
	room2 := env.mustCreateRoom(2, "Rahasia Dua")
	room2ID := room2.Snapshot.Room.ID
	participant2 := env.mustJoinRoom(room2ID, room2.Invite.Code, "Rahasia Tiga")
	secrets = append(secrets, room2.Token, participant2.Token, room2.Invite.Code, "Rahasia Dua", "Rahasia Tiga", room2ID)
	env.setReady(room2ID, room2.Token, true)
	env.setReady(room2ID, participant2.Token, true)
	started2 := env.startRoom(room2ID, room2.Token)
	deadline2 := parseTimestamp(t, *started2.Room.CaptureDeadline)
	env.clock.Set(deadline2)
	status, _, raw = env.uploadFrame(room2ID, room2.Token, "late-frame-key-0001", "image/jpeg", testJPEG(t, 640, 480))
	if status != http.StatusConflict || decodeErrorBody(t, raw).Code != "capture_closed" {
		t.Fatalf("upload di deadline: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.doJSON(http.MethodGet, "/api/v1/rooms/"+room2ID, room2.Token, nil, nil)
	if status != http.StatusGone || decodeErrorBody(t, raw).Code != "room_closed" {
		t.Fatalf("capturing tidak lengkap: status=%d body=%s", status, bodyString(raw))
	}
	if err := env.pool.QueryRow(ctx, `SELECT state, close_reason FROM rooms WHERE id = $1::uuid`, room2ID).Scan(&roomState, &closeReason); err != nil {
		t.Fatal(err)
	}
	if roomState != "closed" || closeReason != "capture_incomplete" {
		t.Fatalf("state room2 = %s / %s", roomState, closeReason)
	}
	env.handler.api.cleanupRoomsOnce(ctx)
	assertRoomGone(t, env.pool, room2ID)

	// 3. result_available lewat media_delete_at -> 410 media_expired + cleanup berkas & baris.
	room3 := env.mustCreateRoom(2, "Rahasia Empat")
	room3ID := room3.Snapshot.Room.ID
	participant3 := env.mustJoinRoom(room3ID, room3.Invite.Code, "Rahasia Lima")
	secrets = append(secrets, room3.Token, participant3.Token, room3.Invite.Code, room3ID)
	env.setReady(room3ID, room3.Token, true)
	env.setReady(room3ID, participant3.Token, true)
	env.startRoom(room3ID, room3.Token)
	status, upload1, raw := env.uploadFrame(room3ID, room3.Token, "life-key-00000001", "image/jpeg", testJPEG(t, 640, 480))
	if status != http.StatusCreated {
		t.Fatalf("upload lifecycle 1: %d %s", status, bodyString(raw))
	}
	status, upload2, raw := env.uploadFrame(room3ID, participant3.Token, "life-key-00000002", "image/jpeg", testJPEG(t, 640, 480))
	if status != http.StatusCreated {
		t.Fatalf("upload lifecycle 2: %d %s", status, bodyString(raw))
	}
	uploadID1, uploadID2 := upload1.Frame.ID, upload2.Frame.ID
	secrets = append(secrets, uploadID1, uploadID2)
	if !fileExists(env.mediaPath(room3ID, uploadID1)) || !fileExists(env.mediaPath(room3ID, uploadID2)) {
		t.Fatal("berkas frame lifecycle tidak ada")
	}
	mediaDeleteAt := parseTimestamp(t, *upload2.MediaDeleteAt)
	env.clock.Set(mediaDeleteAt)
	contentPath := "/api/v1/rooms/" + room3ID + "/frames/" + uploadID1 + "/content"
	status, _, raw = env.doRaw(http.MethodGet, contentPath, room3.Token, nil, "", nil)
	if status != http.StatusGone || decodeErrorBody(t, raw).Code != "media_expired" {
		t.Fatalf("content di media_delete_at: status=%d body=%s", status, bodyString(raw))
	}
	if err := env.pool.QueryRow(ctx, `SELECT state, close_reason FROM rooms WHERE id = $1::uuid`, room3ID).Scan(&roomState, &closeReason); err != nil {
		t.Fatal(err)
	}
	if roomState != "expired" || closeReason != "retention_elapsed" {
		t.Fatalf("state room3 = %s / %s", roomState, closeReason)
	}

	env.handler.api.cleanupRoomsOnce(ctx)
	assertRoomGone(t, env.pool, room3ID)
	if fileExists(env.mediaPath(room3ID, uploadID1)) || fileExists(env.mediaPath(room3ID, uploadID2)) {
		t.Fatal("berkas frame tertinggal setelah cleanup")
	}
	if fileExists(filepath.Join(env.mediaDir, "rooms", room3ID)) {
		t.Fatal("direktori room tertinggal setelah cleanup")
	}
	logs := env.logs.String()
	if !strings.Contains(logs, "msg=room_cleanup") || !strings.Contains(logs, "rooms_deleted=1") || !strings.Contains(logs, "frames_deleted=2") {
		t.Fatalf("log cleanup tidak memuat jumlah terhapus: %s", logs)
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if strings.Contains(logs, secret) {
			t.Fatalf("log membocorkan data sensitif %q", secret)
		}
	}
	if strings.Contains(logs, "kode=") || strings.Contains(logs, "ticket=") || strings.Contains(logs, "Bearer ") {
		t.Fatalf("log memuat pola sensitif: %s", logs)
	}
	if !strings.Contains(logs, "route=/api/v1/rooms/{id}/frames/{frameId}/content") ||
		!strings.Contains(logs, "route=/api/v1/rooms/{id}") {
		t.Fatalf("log request tidak memakai pola rute: %s", logs)
	}

	// Cleanup idempoten saat tidak ada kandidat.
	env.handler.api.cleanupRoomsOnce(ctx)

	// Orphan media: berkas lama dihapus, berkas baru dipertahankan oleh grace period.
	orphanRoom := "55555555-5555-4555-8555-555555555555"
	orphanDir := filepath.Join(env.mediaDir, "rooms", orphanRoom)
	if err := os.MkdirAll(orphanDir, 0o750); err != nil {
		t.Fatal(err)
	}
	oldJPG := filepath.Join(orphanDir, "66666666-6666-4666-8666-666666666666.jpg")
	oldTXT := filepath.Join(orphanDir, "catatan.txt")
	freshJPG := filepath.Join(orphanDir, "77777777-7777-4777-8777-777777777777.jpg")
	for _, path := range []string{oldJPG, oldTXT, freshJPG} {
		if err := os.WriteFile(path, []byte("sintetis"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-5 * time.Minute)
	if err := os.Chtimes(oldJPG, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldTXT, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	env.handler.api.cleanupRoomsOnce(ctx)
	if fileExists(oldJPG) || fileExists(oldTXT) {
		t.Fatal("orphan media lama tidak dibersihkan")
	}
	if !fileExists(freshJPG) {
		t.Fatal("orphan media baru terhapus sebelum grace period")
	}
	if err := os.Chtimes(freshJPG, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	env.handler.api.cleanupRoomsOnce(ctx)
	if fileExists(freshJPG) {
		t.Fatal("orphan media tidak dibersihkan setelah melewati grace period")
	}
}

func assertRoomGone(t *testing.T, pool *pgxpool.Pool, roomID string) {
	t.Helper()
	ctx := context.Background()
	queries := []string{
		`SELECT count(*) FROM rooms WHERE id = $1::uuid`,
		`SELECT count(*) FROM room_members WHERE room_id = $1::uuid`,
		`SELECT count(*) FROM room_frames WHERE room_id = $1::uuid`,
		`SELECT count(*) FROM room_frame_idempotency WHERE room_id = $1::uuid`,
	}
	for _, query := range queries {
		var count int
		if err := pool.QueryRow(ctx, query, roomID).Scan(&count); err != nil {
			t.Fatalf("cek cleanup %q: %v", query, err)
		}
		if count != 0 {
			t.Fatalf("baris tersisa setelah cleanup (%s): %d", query, count)
		}
	}
}

func TestRoomRateLimits(t *testing.T) {
	env := newRoomEnv(t, func(c *Config) {
		c.RoomCreateRateLimit = 2
		c.RoomCreateRateWindow = 10 * time.Minute
		c.RoomJoinRateLimit = 20
		c.RoomJoinFailureLimit = 2
		c.RoomJoinFailureWindow = time.Minute
		c.RoomFrameRateLimit = 2
		c.RoomFrameRateWindow = time.Minute
		c.RoomEventTicketRateLimit = 2
		c.RoomEventTicketRateWindow = time.Minute
	})

	roomA := env.mustCreateRoom(2, "Alya")
	roomB := env.mustCreateRoom(3, "Bima")
	status, _, raw := env.createRoom(2, "Citra", "2026-12-16")
	if status != http.StatusTooManyRequests || decodeErrorBody(t, raw).Code != "rate_limited" {
		t.Fatalf("create rate limit: status=%d body=%s", status, bodyString(raw))
	}

	roomAID := roomA.Snapshot.Room.ID
	for i := 0; i < 2; i++ {
		status, _, raw = env.joinRoom(roomAID, "SALAHKOD", "Budi", "2026-12-16")
		if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "invalid_join_code" {
			t.Fatalf("join gagal %d: status=%d body=%s", i, status, bodyString(raw))
		}
	}
	status, _, raw = env.joinRoom(roomAID, roomA.Invite.Code, "Budi", "2026-12-16")
	if status != http.StatusTooManyRequests || decodeErrorBody(t, raw).Code != "rate_limited" {
		t.Fatalf("join failure limit: status=%d body=%s", status, bodyString(raw))
	}

	for i := 0; i < 2; i++ {
		status, _, raw = env.issueTicket(roomAID, roomA.Token)
		if status != http.StatusCreated {
			t.Fatalf("tiket %d: status=%d body=%s", i, status, bodyString(raw))
		}
	}
	status, _, raw = env.issueTicket(roomAID, roomA.Token)
	if status != http.StatusTooManyRequests || decodeErrorBody(t, raw).Code != "rate_limited" {
		t.Fatalf("ticket rate limit: status=%d body=%s", status, bodyString(raw))
	}

	roomBID := roomB.Snapshot.Room.ID
	for i := 0; i < 2; i++ {
		status, _, raw = env.uploadFrame(roomBID, roomB.Token, "rate-key-0000000"+string(rune('1'+i)), "text/plain", []byte("x"))
		if status != http.StatusConflict {
			t.Fatalf("frame sebelum limit %d: status=%d body=%s", i, status, bodyString(raw))
		}
	}
	status, _, raw = env.doRaw(http.MethodPost, "/api/v1/rooms/"+roomBID+"/frames", roomB.Token, []byte("x"), "text/plain",
		map[string]string{"Idempotency-Key": "rate-key-00000003"})
	if status != http.StatusTooManyRequests || decodeErrorBody(t, raw).Code != "rate_limited" {
		t.Fatalf("frame rate limit: status=%d body=%s", status, bodyString(raw))
	}
	// Retry-After ada pada respons 429.
	status, headers, _ := env.doRaw(http.MethodPost, "/api/v1/rooms/"+roomBID+"/frames", roomB.Token, []byte("x"), "text/plain",
		map[string]string{"Idempotency-Key": "rate-key-00000004"})
	if status != http.StatusTooManyRequests || headers.Get("Retry-After") == "" {
		t.Fatalf("Retry-After kosong: status=%d headers=%v", status, headers)
	}
}

func TestRoomConsentPolicyVersionChange(t *testing.T) {
	env := newRoomEnv(t, func(c *Config) {
		c.RoomCreateRateLimit = 100
		c.RoomJoinRateLimit = 100
		c.RoomFrameRateLimit = 100
	})
	host := env.mustCreateRoom(2, "Alya")
	roomID := host.Snapshot.Room.ID
	participant := env.mustJoinRoom(roomID, host.Invite.Code, "Budi")
	env.setReady(roomID, host.Token, true)
	env.setReady(roomID, participant.Token, true)
	env.startRoom(roomID, host.Token)

	// Versi kebijakan server naik.
	env.handler.api.cfg.RoomPolicyVersion = "2026-12-17"
	status, _, raw := env.uploadFrame(roomID, host.Token, "consent-key-000001", "image/jpeg", testJPEG(t, 640, 480))
	if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "consent_required" {
		t.Fatalf("upload versi lama: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/consent", host.Token,
		map[string]any{"accepted": true, "policy_version": "2026-12-16"}, nil)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("consent versi salah: status=%d body=%s", status, bodyString(raw))
	}
	detail := decodeErrorBody(t, raw)
	if detail.Code != "validation_failed" || fieldErrorCode(t, detail, "consent") != "policy_version_mismatch" {
		t.Fatalf("detail consent versi salah = %#v", detail)
	}
	status, _, raw = env.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/consent", host.Token,
		map[string]any{"accepted": true, "policy_version": "2026-12-17"}, nil)
	if status != http.StatusOK {
		t.Fatalf("consent versi baru: status=%d body=%s", status, bodyString(raw))
	}
	status, upload, raw := env.uploadFrame(roomID, host.Token, "consent-key-000002", "image/jpeg", testJPEG(t, 640, 480))
	if status != http.StatusCreated {
		t.Fatalf("upload setelah consent: status=%d body=%s", status, bodyString(raw))
	}
	// Peserta belum consent -> ditolak, lalu consent -> frame final sukses.
	status, _, raw = env.uploadFrame(roomID, participant.Token, "consent-key-000003", "image/jpeg", testJPEG(t, 640, 480))
	if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "consent_required" {
		t.Fatalf("upload peserta tanpa consent: status=%d body=%s", status, bodyString(raw))
	}
	status, _, raw = env.doJSON(http.MethodPost, "/api/v1/rooms/"+roomID+"/consent", participant.Token,
		map[string]any{"accepted": true, "policy_version": "2026-12-17"}, nil)
	if status != http.StatusOK {
		t.Fatalf("consent peserta: status=%d body=%s", status, bodyString(raw))
	}
	status, finalUpload, raw := env.uploadFrame(roomID, participant.Token, "consent-key-000004", "image/jpeg", testJPEG(t, 640, 480))
	if status != http.StatusCreated || finalUpload.RoomState != "result_available" {
		t.Fatalf("upload final setelah consent: status=%d body=%s", status, bodyString(raw))
	}
	// Byte frame dapat diakses setelah consent berlaku.
	contentPath := "/api/v1/rooms/" + roomID + "/frames/" + upload.Frame.ID + "/content"
	status, _, _ = env.doRaw(http.MethodGet, contentPath, host.Token, nil, "", nil)
	if status != http.StatusOK {
		t.Fatalf("content setelah consent berlaku: status=%d", status)
	}
	// Naikkan versi lagi -> byte ditolak consent_required.
	env.handler.api.cfg.RoomPolicyVersion = "2026-12-18"
	status, _, raw = env.doRaw(http.MethodGet, contentPath, host.Token, nil, "", nil)
	if status != http.StatusForbidden || decodeErrorBody(t, raw).Code != "consent_required" {
		t.Fatalf("content tanpa consent versi baru: status=%d body=%s", status, bodyString(raw))
	}
}
