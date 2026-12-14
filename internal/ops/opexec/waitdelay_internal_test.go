package opexec_test

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

func shellOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
}

// The shared runner keeps its old contract: it waits for every byte, even from
// a descendant that writes after the command exited.
func TestSharedRunnerReturnsLateOutputOfADescendant(t *testing.T) {
	shellOnly(t)
	script := "echo first; (sleep 1; echo second) &"
	out, err := opexec.RealRunner{}.Output(context.Background(), "sh", []string{"-c", script})
	if err != nil || string(out) != "first\nsecond\n" {
		t.Fatalf("Output = %q, %v", out, err)
	}
	var sink strings.Builder
	err = opexec.RealRunner{}.Run(context.Background(), opexec.Spec{Name: "sh", Args: []string{"-c", script}, Stdout: &sink})
	if err != nil || sink.String() != "first\nsecond\n" {
		t.Fatalf("Run = %q, %v", sink.String(), err)
	}
}

// BoundedOutput does not wait for a killed command's descendant.
func TestBoundedOutputReturnsWhenDescendantHoldsThePipe(t *testing.T) {
	shellOnly(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := opexec.RealRunner{WaitDelay: 300 * time.Millisecond}.BoundedOutput(ctx, "sh", []string{"-c", "sleep 20 & sleep 20"})
	if err == nil {
		t.Fatal("expected an error from the cancelled command")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("waited %s for a descendant holding the pipe", elapsed)
	}
}

// Truncated output with exit 0 is surfaced as exec.ErrWaitDelay, not as success.
func TestBoundedOutputReportsTruncationDistinctly(t *testing.T) {
	shellOnly(t)
	out, err := opexec.RealRunner{WaitDelay: 200 * time.Millisecond}.BoundedOutput(context.Background(), "sh", []string{"-c", "echo first; (sleep 20; echo second) &"})
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("err = %v, want exec.ErrWaitDelay", err)
	}
	if string(out) != "first\n" {
		t.Fatalf("out = %q", out)
	}
}

// A real non-zero exit stays an ExitError with its code, after the delay.
func TestBoundedOutputKeepsTheExitCodeWhileAPipeIsHeld(t *testing.T) {
	shellOnly(t)
	out, err := opexec.RealRunner{WaitDelay: 200 * time.Millisecond}.BoundedOutput(context.Background(), "sh", []string{"-c", "echo forbidden >&2; sleep 20 & exit 23"})
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 23 {
		t.Fatalf("err = %v, want exit 23", err)
	}
	if !strings.Contains(string(out), "forbidden") {
		t.Fatalf("out = %q", out)
	}
}

func TestBoundedOutputNormalCommand(t *testing.T) {
	shellOnly(t)
	out, err := opexec.RealRunner{}.BoundedOutput(context.Background(), "sh", []string{"-c", "echo out; echo err 1>&2"})
	if err != nil || !strings.Contains(string(out), "out") || !strings.Contains(string(out), "err") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}
