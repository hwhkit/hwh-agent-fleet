package hub

import (
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"agentfleet/proto"
)

func (s *Server) handleDispatchPreview(w http.ResponseWriter, r *http.Request) {
	var req proto.CreateDispatchRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.PreviewDispatch(r.Context(), req)
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleStopDispatch(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.StopDispatch(r.Context(), r.PathValue("id"), actor(r))
	respond(w, http.StatusAccepted, v, err)
}

func (s *Server) handleGetEmergency(w http.ResponseWriter, r *http.Request) {
	v, err := s.store.Emergency(r.Context())
	respond(w, http.StatusOK, v, err)
}

func (s *Server) handleSetEmergency(w http.ResponseWriter, r *http.Request) {
	var req proto.EmergencyStopRequest
	if err := decode(r, &req); err != nil {
		writeError(w, err)
		return
	}
	v, err := s.store.SetEmergency(r.Context(), req, actor(r))
	if err == nil {
		s.log.Warn("emergency stop changed", "engaged", v.Engaged, "by", v.By, "stopped", v.Stopped, "reason", v.Reason)
	}
	respond(w, http.StatusOK, v, err)
}

// rateLimiter is a fixed-window counter per key (source IP). It guards the
// unauthenticated enroll endpoint against token guessing (review U-18).
type rateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string]*window
}

type window struct {
	start time.Time
	n     int
}

func newRateLimiter(limit int, per time.Duration) *rateLimiter {
	return &rateLimiter{limit: limit, window: per, hits: map[string]*window{}}
}

// allow reports whether key may proceed, and if not how long to wait.
func (l *rateLimiter) allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.hits) > 10000 { // bound memory under a spray of source addresses
		for k, w := range l.hits {
			if now.Sub(w.start) > l.window {
				delete(l.hits, k)
			}
		}
	}
	w := l.hits[key]
	if w == nil || now.Sub(w.start) > l.window {
		w = &window{start: now}
		l.hits[key] = w
	}
	if w.n >= l.limit {
		return false, w.start.Add(l.window).Sub(now)
	}
	w.n++
	return true, 0
}

// clientIP is the direct peer address. Behind a reverse proxy every request
// shares the proxy's address, which still bounds the global enroll rate.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) limitEnroll(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, wait := s.enroll.allow(clientIP(r)); !ok {
			secs := int(wait.Seconds()) + 1
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			writeError(w, &proto.APIError{Code: proto.ErrRateLimited, Message: "too many enroll attempts",
				Details: map[string]any{"retry_after_sec": secs}})
			return
		}
		next(w, r)
	}
}
