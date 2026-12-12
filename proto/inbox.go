package proto

// Attention is the GUI inbox bucket derived from session state.
type Attention string

const (
	AttentionWaiting   Attention = "waiting"   // needs a human: approval or input
	AttentionError     Attention = "error"     // failed or lost
	AttentionCompleted Attention = "completed" // idle or stopped (unread flag tells what's new)
	AttentionRunning   Attention = "running"   // in progress, nothing to do
)

// AttentionOf maps a session state to its inbox bucket.
func AttentionOf(s SessionState) Attention {
	switch s {
	case SessionAwaitingApproval, SessionAwaitingInput:
		return AttentionWaiting
	case SessionFailed, SessionLost:
		return AttentionError
	case SessionIdle, SessionStopped:
		return AttentionCompleted
	default: // pending, starting, running, stopping
		return AttentionRunning
	}
}

// AcceptsFollowUp reports whether session.send is valid in state s.
func AcceptsFollowUp(s SessionState) bool {
	return s == SessionIdle || s == SessionAwaitingInput || s == SessionFailed
}
