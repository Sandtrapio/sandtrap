package lifecycle

import "time"

const IdleTimeout = time.Hour

type State string

const (
	Draft    State = "draft"
	Running  State = "running"
	Idle     State = "idle"
	TornDown State = "torn_down"
)

type Sandbox struct {
	ID           string
	OwnerID      string
	Namespace    string
	State        State
	LastActivity time.Time
	ExpiresAt    time.Time
}

func New(id, ownerID string, now time.Time) Sandbox {
	return Sandbox{ID: id, OwnerID: ownerID, Namespace: id, State: Running, LastActivity: now, ExpiresAt: now.Add(IdleTimeout)}
}

func (s Sandbox) Reconcile(now time.Time) State {
	if s.State == TornDown {
		return TornDown
	}
	if !now.Before(s.LastActivity.Add(IdleTimeout)) {
		return Idle
	}
	return Running
}

func (s Sandbox) Destroy() Sandbox {
	s.State = TornDown
	return s
}
