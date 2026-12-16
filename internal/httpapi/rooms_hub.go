package httpapi

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type wsConn struct {
	conn     *websocket.Conn
	roomID   string
	memberID string
	member   MemberRecord
	writeMu  sync.Mutex
	ready    bool
}

func (c *wsConn) writeJSON(payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return c.writeRaw(data)
}

func (c *wsConn) writeRaw(data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return c.conn.Write(ctx, websocket.MessageText, data)
}

func (c *wsConn) closeWith(code websocket.StatusCode, reason string) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.Close(code, reason)
}

type wsHub struct {
	mu    sync.Mutex
	rooms map[string]map[*wsConn]struct{}
}

func newWSHub() *wsHub {
	return &wsHub{rooms: make(map[string]map[*wsConn]struct{})}
}

func (h *wsHub) register(c *wsConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	conns := h.rooms[c.roomID]
	if conns == nil {
		conns = make(map[*wsConn]struct{})
		h.rooms[c.roomID] = conns
	}
	conns[c] = struct{}{}
}

func (h *wsHub) markReady(c *wsConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c.ready = true
}

func (h *wsHub) unregister(c *wsConn) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	conns := h.rooms[c.roomID]
	if conns != nil {
		delete(conns, c)
		if len(conns) == 0 {
			delete(h.rooms, c.roomID)
		}
	}
	return len(conns)
}

func (h *wsHub) isConnected(roomID, memberID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.rooms[roomID] {
		if c.memberID == memberID {
			return true
		}
	}
	return false
}

func (h *wsHub) connectedMap(roomID string) map[string]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	result := make(map[string]bool)
	for c := range h.rooms[roomID] {
		result[c.memberID] = true
	}
	return result
}

func (h *wsHub) readyCount(roomID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	count := 0
	for c := range h.rooms[roomID] {
		if c.ready {
			count++
		}
	}
	return count
}

func (h *wsHub) broadcast(roomID string, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	h.mu.Lock()
	var targets []*wsConn
	for c := range h.rooms[roomID] {
		if c.ready {
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()
	for _, c := range targets {
		if err := c.writeRaw(data); err != nil {
			go func(target *wsConn) {
				_ = target.conn.CloseNow()
			}(c)
		}
	}
}

func (h *wsHub) closeRoom(roomID string) {
	h.mu.Lock()
	var targets []*wsConn
	for c := range h.rooms[roomID] {
		targets = append(targets, c)
	}
	h.mu.Unlock()
	for _, c := range targets {
		go func(target *wsConn) {
			_ = target.closeWith(websocket.StatusNormalClosure, "room_closed")
		}(c)
	}
}

func (h *wsHub) closeAll() {
	h.mu.Lock()
	var targets []*wsConn
	for _, conns := range h.rooms {
		for c := range conns {
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()
	for _, c := range targets {
		go func(target *wsConn) {
			_ = target.closeWith(websocket.StatusGoingAway, "server_shutdown")
		}(c)
	}
}
