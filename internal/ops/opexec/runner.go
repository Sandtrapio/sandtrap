// Package opexec provides injectable process execution for maintainer ops.
package opexec

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Runner executes external commands. Tests supply recording fakes.
type Runner interface {
	Run(ctx context.Context, spec Spec) error
	Output(ctx context.Context, name string, args []string) ([]byte, error)
	LookPath(file string) (string, error)
}

// Spec describes one process invocation.
type Spec struct {
	Name   string
	Args   []string
	Dir    string
	Env    []string // if non-nil, replaces the process environment
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// WaitDelay, when positive, bounds how long Run waits on I/O pipes after
	// the command exits or its context ends. A run cut off this way after a
	// successful exit returns an error that satisfies
	// errors.Is(err, exec.ErrWaitDelay). Zero waits for all output.
	WaitDelay time.Duration
}

// DefaultWaitDelay is how long BoundedOutput waits on I/O pipes after the
// command exits or its context ends.
const DefaultWaitDelay = 3 * time.Second

// BoundedRunner is implemented by runners that can run a command with a bound
// on pipe draining. It is separate from Runner on purpose: Run and Output wait
// for all output, and callers rely on that. BoundedOutput is for callers that
// only classify or parse small results and must not hang on a descendant (a
// kubectl credential helper, for example) that inherited stdout or stderr.
type BoundedRunner interface {
	// BoundedOutput returns stdout and stderr combined. When the command
	// exited successfully but a descendant still held its pipes after the
	// delay, the output read so far is returned with an error that satisfies
	// errors.Is(err, exec.ErrWaitDelay): the output can be incomplete.
	BoundedOutput(ctx context.Context, name string, args []string) ([]byte, error)
}

// RealRunner shells out with os/exec. Run and Output wait for the command's
// output to end, as exec does by default, unless a Spec sets WaitDelay.
type RealRunner struct {
	// WaitDelay is the pipe-drain bound for BoundedOutput. Zero means
	// DefaultWaitDelay.
	WaitDelay time.Duration
}

func (RealRunner) Run(ctx context.Context, spec Spec) error {
	cmd := exec.CommandContext(ctx, spec.Name, spec.Args...)
	cmd.Dir = spec.Dir
	if spec.Env != nil {
		cmd.Env = spec.Env
	}
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	cmd.WaitDelay = spec.WaitDelay
	return cmd.Run()
}

func (RealRunner) Output(ctx context.Context, name string, args []string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// BoundedOutput implements BoundedRunner.
func (r RealRunner) BoundedOutput(ctx context.Context, name string, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = r.WaitDelay
	if cmd.WaitDelay <= 0 {
		cmd.WaitDelay = DefaultWaitDelay
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.Bytes(), err
}

func (RealRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// RequireCommand fails when name is not on PATH.
func RequireCommand(r Runner, name string) error {
	if _, err := r.LookPath(name); err != nil {
		return fmt.Errorf("required command is missing: %s", name)
	}
	return nil
}

// PrivilegedPrefix returns sudo when the process is not root and sudo exists.
func PrivilegedPrefix(r Runner, euid int) ([]string, error) {
	if euid == 0 {
		return nil, nil
	}
	if _, err := r.LookPath("sudo"); err != nil {
		return nil, fmt.Errorf("run as root or install sudo for the current Ubuntu user")
	}
	return []string{"sudo"}, nil
}

// Prefixed builds name/args with an optional privilege prefix (e.g. sudo).
func Prefixed(prefix []string, name string, args ...string) (string, []string) {
	if len(prefix) == 0 {
		return name, args
	}
	out := append([]string{}, prefix...)
	out = append(out, name)
	out = append(out, args...)
	return out[0], out[1:]
}

// EnvironWith merges key=value overrides onto the current process environment.
func EnvironWith(overrides map[string]string) []string {
	env := os.Environ()
	if len(overrides) == 0 {
		return env
	}
	keys := make(map[string]struct{}, len(overrides))
	for k := range overrides {
		keys[strings.ToUpper(k)] = struct{}{}
	}
	filtered := make([]string, 0, len(env)+len(overrides))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			filtered = append(filtered, entry)
			continue
		}
		if _, drop := keys[strings.ToUpper(key)]; drop {
			continue
		}
		filtered = append(filtered, entry)
	}
	for k, v := range overrides {
		filtered = append(filtered, k+"="+v)
	}
	return filtered
}

// Pipe runs left and feeds its stdout into right's stdin.
func Pipe(ctx context.Context, r Runner, left, right Spec) error {
	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		defer func() { _ = pw.Close() }()
		left.Stdout = pw
		if left.Stderr == nil {
			left.Stderr = right.Stderr
		}
		errCh <- r.Run(ctx, left)
	}()
	right.Stdin = pr
	rightErr := r.Run(ctx, right)
	leftErr := <-errCh
	_ = pr.Close()
	if leftErr != nil {
		return leftErr
	}
	return rightErr
}
