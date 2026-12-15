package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// SchedulingAllowance is how far past its budget a gate command may be observed
// to return. It is not a real-time guarantee: timers, goroutines and processes
// are scheduled late on a loaded machine, and the garbage collector delays them
// while a large reply is decoded.
const SchedulingAllowance = 100 * time.Millisecond

// ErrNotWritten means the output, PASS included, was not written in time.
var ErrNotWritten = errors.New("the output could not be written by the deadline")

// ReportBy is when a gate command stops waiting for failure output to be
// written, on stdout or stderr: half the spare before the budget ends.
func ReportBy(start time.Time, budget time.Duration) time.Time {
	return start.Add(budget - min(budget/10, maxSpare)/2)
}

// report is everything a gate's work shares with the caller that may have to
// return without it: the output, whether it passed and the last state it saw.
// Its lock is never held across a write.
type report struct {
	mu     sync.Mutex
	out    *delivery
	closed bool // the caller has given up, so later output is dropped
	passed bool
	last   error
}

func newReport(w io.Writer) *report { return &report{out: deliver(w)} }

func (r *report) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return len(p), nil
	}
	return r.out.Write(p)
}

// pass queues the PASS line, unless the deadline of ctx has gone by. It reads
// the clock as well as ctx, whose timer can fire late on a busy process. The
// verdict stands only if within then sees the line written in time.
func (r *report) pass(ctx context.Context, format string, args ...any) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	deadline, bounded := ctx.Deadline()
	if r.closed || ctx.Err() != nil || (bounded && !time.Now().Before(deadline)) {
		return false
	}
	fmt.Fprintf(r.out, format, args...)
	r.passed = true
	return true
}

func (r *report) saw(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = err
}

// giveUp stops taking output from the work. Unless it had already passed, the
// failure from expired is the last thing queued and the result.
func (r *report) giveUp(expired func(out io.Writer, last error) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if r.passed {
		return nil
	}
	return expired(r.out, r.last)
}

// within runs work and returns inside budget whatever work, or the reader of its
// output, is doing. Checking the clock between steps is not enough: decoding one
// large reply cannot be interrupted, nor can a write to a full pipe. Work that
// is still going is abandoned and expired gives the failure. A pass counts only
// if it was written in time, else the result is ErrNotWritten. A CLI exits right
// after, which ends whatever was abandoned.
func within(budget time.Duration, r *report, work func() error, expired func(out io.Writer, last error) error) error {
	spare := min(budget/10, maxSpare)
	start := time.Now()
	// A PASS must be written by the end of the commands' deadline plus drain
	// (see bound); failure lines get half the spare after that. The rest absorbs
	// late timers and process exit.
	verdictBy := start.Add(budget - spare)
	reportBy := ReportBy(start, budget)
	done := make(chan error, 1)
	timer := time.NewTimer(time.Until(verdictBy))
	defer timer.Stop()
	go func() { done <- work() }()
	var err error
	select {
	case err = <-done:
	case <-timer.C:
		err = r.giveUp(expired)
	}
	if err != nil {
		r.out.finish(reportBy) // it has failed, written or not
		return err
	}
	if !r.out.finish(verdictBy) {
		return ErrNotWritten
	}
	return nil
}
