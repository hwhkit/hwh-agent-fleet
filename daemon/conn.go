package daemon

import (
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"agentfleet/proto"
)

// ConnFSM guards the hub link state with proto.ConnMachine. The dial /
// handshake / replay loop (M1) drives it; nothing else may set the state.
type ConnFSM struct {
	mu      sync.Mutex
	state   proto.ConnState
	attempt int
	readyAt time.Time // when the link last became ready
	log     *slog.Logger
	onState func(proto.ConnState)
}

// ReadyStable is how long the link must stay ready before the backoff
// attempt counter resets; a hub that accepts and then drops the link right
// away keeps the node backing off instead of redialing every second.
var ReadyStable = 30 * time.Second

func NewConnFSM(log *slog.Logger, onState func(proto.ConnState)) *ConnFSM {
	return &ConnFSM{state: proto.ConnDisconnected, log: log, onState: onState}
}

func (c *ConnFSM) State() proto.ConnState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// To performs a checked transition.
func (c *ConnFSM) To(next proto.ConnState) error {
	c.mu.Lock()
	if err := proto.ConnMachine.Check(c.state, next); err != nil {
		c.mu.Unlock()
		return err
	}
	prev := c.state
	c.state = next
	switch next {
	case proto.ConnReady:
		c.readyAt = time.Now()
	case proto.ConnBackoff:
		if !c.readyAt.IsZero() && time.Since(c.readyAt) >= ReadyStable {
			c.attempt = 0
		}
		c.readyAt = time.Time{}
		c.attempt++
	}
	c.mu.Unlock()
	c.log.Info("hub connection", "from", prev, "to", next)
	if c.onState != nil {
		c.onState(next)
	}
	return nil
}

// BackoffDelay: exponential 1s→60s, ±20% jitter; retryAfter (rate_limited) wins.
func (c *ConnFSM) BackoffDelay(retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return retryAfter
	}
	c.mu.Lock()
	n := c.attempt
	c.mu.Unlock()
	d := time.Second << min(max(n-1, 0), 6)
	if d > time.Minute {
		d = time.Minute
	}
	jitter := 0.8 + 0.4*rand.Float64()
	return time.Duration(float64(d) * jitter)
}
