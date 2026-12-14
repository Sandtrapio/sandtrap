package opexec

import (
	"context"
	"runtime"
	"testing"
	"time"
)

// A killed command whose descendant still holds stdout and stderr must not keep
// Output waiting for the descendant.
func TestOutputReturnsWhenDescendantHoldsThePipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	old := waitDelay
	waitDelay = 300 * time.Millisecond
	t.Cleanup(func() { waitDelay = old })

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	// The shell is killed at the deadline. The background sleep inherits the
	// pipe and outlives it.
	_, err := RealRunner{}.Output(ctx, "sh", []string{"-c", "sleep 20 & sleep 20"})
	if err == nil {
		t.Fatal("expected an error from the cancelled command")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Output waited %s for a descendant holding the pipe", elapsed)
	}
}

func TestOutputStillReturnsOutputOfNormalCommand(t *testing.T) {
	out, err := RealRunner{}.Output(context.Background(), "sh", []string{"-c", "echo out; echo err 1>&2"})
	if err != nil || string(out) == "" {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

// A command that exits successfully but leaves a descendant on the pipe is a
// success, not ErrWaitDelay.
func TestOutputSuccessWithLingeringDescendantIsNotAnError(t *testing.T) {
	old := waitDelay
	waitDelay = 200 * time.Millisecond
	t.Cleanup(func() { waitDelay = old })
	start := time.Now()
	out, err := RealRunner{}.Output(context.Background(), "sh", []string{"-c", "echo done; sleep 20 &"})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if string(out) != "done\n" || time.Since(start) > 5*time.Second {
		t.Fatalf("out=%q after %s", out, time.Since(start))
	}
}
