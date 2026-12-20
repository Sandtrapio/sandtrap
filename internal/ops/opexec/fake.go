package opexec

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
)

// Recorded is one captured invocation for tests.
type Recorded struct {
	Name  string
	Args  []string
	Dir   string
	Env   []string
	Stdin string
}

// FakeRunner records commands and returns scripted results.
type FakeRunner struct {
	mu       sync.Mutex
	Commands []Recorded
	Look     map[string]string
	// Outputs is keyed by "name arg1 arg2 ..."; empty key is default.
	Outputs map[string]OutputResult
	// RunErr is returned from Run when no per-command override matches.
	RunErr error
	// RunResults keyed like Outputs override RunErr / discard.
	RunResults map[string]error
	// StdinCapture when true stores Spec.Stdin into Recorded.Stdin.
	StdinCapture bool
}

// OutputResult is a scripted Output response.
type OutputResult struct {
	Data []byte
	Err  error
}

func (f *FakeRunner) key(name string, args []string) string {
	return strings.TrimSpace(name + " " + strings.Join(args, " "))
}

func (f *FakeRunner) Run(_ context.Context, spec Spec) error {
	rec := Recorded{Name: spec.Name, Args: append([]string(nil), spec.Args...), Dir: spec.Dir, Env: append([]string(nil), spec.Env...)}
	if f.StdinCapture && spec.Stdin != nil {
		data, _ := io.ReadAll(spec.Stdin)
		rec.Stdin = string(data)
	} else if spec.Stdin != nil {
		_, _ = io.Copy(io.Discard, spec.Stdin)
	}
	f.record(rec)
	if spec.Stdout != nil {
		if out, ok := f.Outputs[f.key(spec.Name, spec.Args)]; ok && len(out.Data) > 0 {
			_, _ = spec.Stdout.Write(out.Data)
		}
	}
	if f.RunResults != nil {
		if err, ok := f.RunResults[f.key(spec.Name, spec.Args)]; ok {
			return err
		}
	}
	return f.RunErr
}

func (f *FakeRunner) Output(_ context.Context, name string, args []string) ([]byte, error) {
	f.record(Recorded{Name: name, Args: append([]string(nil), args...)})
	if f.Outputs != nil {
		if out, ok := f.Outputs[f.key(name, args)]; ok {
			return append([]byte(nil), out.Data...), out.Err
		}
		if out, ok := f.Outputs[""]; ok {
			return append([]byte(nil), out.Data...), out.Err
		}
	}
	return nil, fmt.Errorf("fake output not configured for %s", f.key(name, args))
}

func (f *FakeRunner) record(command Recorded) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Commands = append(f.Commands, command)
}

func (f *FakeRunner) LookPath(file string) (string, error) {
	if f.Look != nil {
		if path, ok := f.Look[file]; ok {
			if path == "" {
				return "", fmt.Errorf("look path %s: not found", file)
			}
			return path, nil
		}
	}
	return "/usr/bin/" + file, nil
}

// DiscardWriters returns stdout/stderr sinks for tests that ignore output.
func DiscardWriters() (io.Writer, io.Writer) {
	return io.Discard, io.Discard
}

// BufferWriters returns capturing stdout/stderr buffers.
func BufferWriters() (*bytes.Buffer, *bytes.Buffer) {
	return &bytes.Buffer{}, &bytes.Buffer{}
}
