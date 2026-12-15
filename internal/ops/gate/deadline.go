package gate

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"
)

// report is everything a gate's work shares with the caller that may have to
// return without it: the output, whether it passed and the last state it saw.
type report struct {
	mu     sync.Mutex
	w      io.Writer
	closed bool // the caller has given up, so later output is dropped
	passed bool
	last   error
}

func (r *report) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return len(p), nil
	}
	return r.w.Write(p)
}

// pass prints the PASS line, unless the deadline of ctx has gone by. It reads
// the clock as well as ctx, whose timer can fire late on a busy process.
func (r *report) pass(ctx context.Context, format string, args ...any) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	deadline, bounded := ctx.Deadline()
	if r.closed || ctx.Err() != nil || (bounded && !time.Now().Before(deadline)) {
		return false
	}
	fmt.Fprintf(r.w, format, args...)
	r.passed = true
	return true
}

func (r *report) saw(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = err
}

// within runs work and returns inside budget whatever work is doing. Checking
// the clock between steps is not enough: decoding one large reply cannot be
// interrupted. Work that is still going is abandoned, its output dropped, and
// expired gives the failure. A CLI exits right after, which ends it.
func within(budget time.Duration, r *report, work func() error, expired func(out io.Writer, last error) error) error {
	done := make(chan error, 1)
	// The end of the commands' deadline plus drain (see bound). The spare after
	// it absorbs timer lateness under garbage collection, and process exit.
	timer := time.NewTimer(budget - min(budget/10, maxSpare))
	defer timer.Stop()
	go func() { done <- work() }()
	select {
	case err := <-done:
		return err
	case <-timer.C:
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.passed {
		return nil // PASS was printed in time
	}
	r.closed = true
	return expired(r.w, r.last)
}
