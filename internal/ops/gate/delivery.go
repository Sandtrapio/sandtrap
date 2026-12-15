package gate

import (
	"bytes"
	"io"
	"sync"
	"time"
)

// delivery writes to w from its own goroutine, so a reader that has stopped
// reading blocks that goroutine and never the gate. Each Write is queued and
// written whole, in order.
type delivery struct {
	mu       sync.Mutex
	queue    [][]byte
	finished bool // nothing more will be queued
	dropped  bool // the caller has given up: start no further write
	wake     chan struct{}
	done     chan struct{}
	// Set before done is closed.
	at     time.Time
	failed bool
}

func deliver(w io.Writer) *delivery {
	d := &delivery{wake: make(chan struct{}, 1), done: make(chan struct{})}
	go d.run(w)
	return d
}

func (d *delivery) run(w io.Writer) {
	defer close(d.done)
	for {
		d.mu.Lock()
		queue, finished, dropped := d.queue, d.finished, d.dropped
		d.queue = nil
		d.mu.Unlock()
		for _, p := range queue {
			if d.givenUp() || d.failed {
				break
			}
			if _, err := w.Write(p); err != nil {
				d.failed = true
			}
		}
		switch {
		case dropped:
			d.failed = true
			return
		case finished && len(queue) == 0:
			d.at = time.Now()
			return
		case len(queue) == 0:
			<-d.wake
		}
	}
}

func (d *delivery) givenUp() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dropped
}

func (d *delivery) signal() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Write queues a copy of p and never blocks.
func (d *delivery) Write(p []byte) (int, error) {
	d.mu.Lock()
	d.queue = append(d.queue, bytes.Clone(p))
	d.mu.Unlock()
	d.signal()
	return len(p), nil
}

// finish waits until by for everything queued to be written, and reports
// whether all of it was written by then. If not, what has not started is
// dropped. A write already blocked ends when the process exits.
func (d *delivery) finish(by time.Time) bool {
	d.mu.Lock()
	d.finished = true
	d.mu.Unlock()
	d.signal()
	wait := time.NewTimer(time.Until(by))
	defer wait.Stop()
	select {
	case <-d.done:
	case <-wait.C:
		select {
		case <-d.done:
		default:
			d.mu.Lock()
			d.dropped = true
			d.mu.Unlock()
			d.signal()
			return false
		}
	}
	return !d.failed && !d.at.After(by)
}
