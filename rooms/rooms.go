package rooms

import (
	"io"
	"sort"
	"sync"
	"time"
)

// Member represents a connected client in a room with presence metadata.
type Member struct {
	ClientID string         `json:"client_id"`
	Meta     map[string]any `json:"meta,omitempty"`
	JoinedAt time.Time      `json:"joined_at"`
}

type clientEntry struct {
	member Member
	conn   io.WriteCloser
	mu     sync.Mutex
}

// Hub manages WebSocket rooms, pub/sub broadcasting, and client presence.
type Hub struct {
	mu    sync.RWMutex
	rooms map[string]map[string]*clientEntry
}

// NewHub creates a new WebSocket room Hub.
func NewHub() *Hub {
	return &Hub{
		rooms: make(map[string]map[string]*clientEntry),
	}
}

// Join registers clientID with optional metadata and connection into room.
// If clientID is already in the room, the previous entry is replaced.
func (h *Hub) Join(room, clientID string, meta map[string]any, conn io.WriteCloser) {
	var metaCopy map[string]any
	if len(meta) > 0 {
		metaCopy = make(map[string]any, len(meta))
		for k, v := range meta {
			metaCopy[k] = v
		}
	}
	entry := &clientEntry{
		member: Member{
			ClientID: clientID,
			Meta:     metaCopy,
			JoinedAt: time.Now().UTC(),
		},
		conn: conn,
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.rooms[room]
	if !ok {
		r = make(map[string]*clientEntry)
		h.rooms[room] = r
	}
	r[clientID] = entry
}

// Leave removes clientID from room and cleans up empty rooms.
func (h *Hub) Leave(room, clientID string) {
	h.mu.Lock()
	r, ok := h.rooms[room]
	if !ok {
		h.mu.Unlock()
		return
	}
	delete(r, clientID)
	if len(r) == 0 {
		delete(h.rooms, room)
	}
	h.mu.Unlock()
}

// Broadcast sends payload to all clients in room except exceptClientID (if non-empty).
// Clients whose connections return a write error are automatically removed.
func (h *Hub) Broadcast(room string, payload []byte, exceptClientID string) int {
	h.mu.RLock()
	r, ok := h.rooms[room]
	if !ok || len(r) == 0 {
		h.mu.RUnlock()
		return 0
	}
	targets := make([]*clientEntry, 0, len(r))
	for id, entry := range r {
		if exceptClientID != "" && id == exceptClientID {
			continue
		}
		targets = append(targets, entry)
	}
	h.mu.RUnlock()

	sent := 0
	var failed []string
	for _, entry := range targets {
		if entry.conn == nil {
			continue
		}
		entry.mu.Lock()
		_, err := entry.conn.Write(payload)
		entry.mu.Unlock()
		if err != nil {
			failed = append(failed, entry.member.ClientID)
		} else {
			sent++
		}
	}

	for _, id := range failed {
		h.Leave(room, id)
	}
	return sent
}

// Presence returns a sorted snapshot of all active members in room.
func (h *Hub) Presence(room string) []Member {
	h.mu.RLock()
	r, ok := h.rooms[room]
	if !ok || len(r) == 0 {
		h.mu.RUnlock()
		return nil
	}
	out := make([]Member, 0, len(r))
	for _, entry := range r {
		m := entry.member
		if len(m.Meta) > 0 {
			cp := make(map[string]any, len(m.Meta))
			for k, v := range m.Meta {
				cp[k] = v
			}
			m.Meta = cp
		}
		out = append(out, m)
	}
	h.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		return out[i].ClientID < out[j].ClientID
	})
	return out
}
