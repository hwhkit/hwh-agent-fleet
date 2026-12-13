package hub

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"sync"
	"time"

	"agentfleet/proto"
)

// tickets holds single-use WebSocket tickets (protocol.md §5.3). They live in
// memory only: a Hub restart simply forces GUIs to request a new one.
type tickets struct {
	mu sync.Mutex
	m  map[string]ticket
}

type ticket struct {
	actor string
	exp   time.Time
}

func (t *tickets) issue(actor string) proto.WSTicketResponse {
	var b [24]byte
	_, _ = rand.Read(b[:])
	id := base64.RawURLEncoding.EncodeToString(b[:])
	exp := time.Now().Add(proto.WSTicketTTL)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[string]ticket{}
	}
	now := time.Now()
	for k, v := range t.m { // opportunistic GC; the map stays tiny
		if now.After(v.exp) {
			delete(t.m, k)
		}
	}
	t.m[id] = ticket{actor: actor, exp: exp}
	return proto.WSTicketResponse{Ticket: id, ExpiresAt: exp}
}

// redeem consumes a ticket; it is valid exactly once.
func (t *tickets) redeem(id string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.m[id]
	if !ok {
		return "", false
	}
	delete(t.m, id)
	if time.Now().After(v.exp) {
		return "", false
	}
	return v.actor, true
}

func (s *Server) handleWSTicket(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusCreated, s.tickets.issue(actor(r)))
}
