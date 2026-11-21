// Package opexec provides injectable process execution for maintainer ops.
package opexec

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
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
}

// RealRunner shells out with os/exec.
type RealRunner struct{}

func (RealRunner) Run(ctx context.Context, spec Spec) error {
	cmd := exec.CommandContext(ctx, spec.Name, spec.Args...)
	cmd.Dir = spec.Dir
	if spec.Env != nil {
		cmd.Env = spec.Env
	}
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	return cmd.Run()
}

func (RealRunner) Output(ctx context.Context, name string, args []string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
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
