package controller

import (
	"context"
	"time"
)

// DefaultExpiryInterval is how often the controller claims and tears down idle sandboxes.
const DefaultExpiryInterval = 5 * time.Minute

// ExpiryScheduler periodically runs ExpireIdle until the context is cancelled.
type ExpiryScheduler struct {
	Reconciler Reconciler
	Interval   time.Duration
	Logf       func(string, ...any)
}

// Run blocks, invoking ExpireIdle immediately and then on each interval tick.
func (s ExpiryScheduler) Run(ctx context.Context) {
	interval := s.Interval
	if interval <= 0 {
		interval = DefaultExpiryInterval
	}
	s.tick(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick(ctx)
		}
	}
}

func (s ExpiryScheduler) tick(ctx context.Context) {
	if err := s.Reconciler.ExpireIdle(ctx); err != nil {
		if s.Logf != nil {
			s.Logf("expiry reconcile failed: %v", err)
		}
	}
}
