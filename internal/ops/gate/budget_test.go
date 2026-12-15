package gate

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

// fakeBinaries puts shell scripts named kubectl and k3s first on PATH.
func fakeBinaries(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"kubectl", "k3s"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// SB-212 defect 5: a descendant (a credential helper) holds the output pipe.
// The budget bounds the return of the whole command, pipe draining included.
func TestBudgetsAreHardBoundsWhenADescendantHoldsThePipe(t *testing.T) {
	const budget = 2 * time.Second
	gates := map[string]func(io.Writer) error{
		"check-endpoints": func(out io.Writer) error {
			return CollectorEndpoints(context.Background(), CollectorEndpointsOptions{
				Runner: opexec.RealRunner{}, Namespace: "sandtrap-system", Budget: budget, Interval: 10 * time.Millisecond, Stdout: out,
			})
		},
		"image verify": func(out io.Writer) error {
			return ControllerImage(context.Background(), ControllerImageOptions{
				Runner: opexec.RealRunner{}, Namespace: "sandtrap-system", Repository: repo, Tag: tag, Digest: digest, Timeout: budget, Stdout: out,
			})
		},
	}
	scripts := map[string]string{
		"the command hangs":              "sleep 8 &\nsleep 8",
		"the command exits successfully": "sleep 8 &\necho '{}'",
	}
	for gateName, run := range gates {
		for scriptName, script := range scripts {
			t.Run(gateName+"/"+scriptName, func(t *testing.T) {
				fakeBinaries(t, script)
				var out bytes.Buffer
				start := time.Now()
				err := run(&out)
				if took := time.Since(start); took > budget {
					t.Errorf("returned after %s, budget %s", took, budget)
				}
				if err == nil || errors.Is(err, context.Canceled) || strings.Contains(out.String(), "PASS") {
					t.Errorf("err = %v\n%s", err, out.String())
				}
			})
		}
	}
}
