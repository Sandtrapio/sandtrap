//go:build unix

package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/ops/gate"
)

const testDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// gateStubs are kubectl, k3s and sudo scripts for a cluster that passes both gates.
func gateStubs(t *testing.T) string {
	t.Helper()
	const ref = "ghcr.io/sandtrapio/sandtrap-controller:0.1.1"
	const image = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	const target = `"targetRef":{"kind":"Pod","namespace":"sandtrap-system","name":"otel-collector-a-b","uid":"p"}`
	scripts := map[string]string{
		"sudo": `exec "$@"`,
		"k3s":  `echo '{"status":{"id":"` + image + `","repoDigests":["ghcr.io/sandtrapio/sandtrap-controller@` + testDigest + `"]}}'`,
		"kubectl": `case "$*" in
*"get deployment sandtrap-controller"*) echo '{"spec":{"template":{"spec":{"containers":[{"name":"controller","image":"` + ref + `"}]}}}}';;
*"get pods"*) echo '{"items":[{"spec":{"containers":[{"name":"controller","image":"` + ref + `"}]},"status":{"phase":"Running","containerStatuses":[{"name":"controller","state":{"running":{}},"imageID":"` + image + `"}]}}]}';;
*"get endpoints "*) echo '{"subsets":[{"addresses":[{"ip":"10.0.0.1",` + target + `}]}]}';;
*"get endpointslices"*) echo '{"items":[{"endpoints":[{"addresses":["10.0.0.1"],` + target + `}]}]}';;
*"get pod "*) echo '{"metadata":{"uid":"p","ownerReferences":[{"kind":"ReplicaSet","name":"otel-collector-a","uid":"r","controller":true}]},"status":{"podIP":"10.0.0.1"}}';;
*"get replicaset"*) echo '{"metadata":{"uid":"r","ownerReferences":[{"kind":"Deployment","name":"otel-collector","uid":"d","controller":true}]}}';;
*"get deployment otel-collector"*) echo '{"metadata":{"uid":"d"}}';;
*) exit 1;;
esac`,
	}
	dir := t.TempDir()
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// fullPipe is a pipe that accepts nothing more until something reads it.
func fullPipe(t *testing.T) (r, w *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	if err := w.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	filler := bytes.Repeat([]byte("x"), 4096)
	for {
		if _, err := w.Write(filler); err != nil {
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatal(err)
			}
			return r, w
		}
	}
}

// The budget rule of SB-212, against the built binary: a pass counts only if it
// was written before the deadline, a reader that has stopped reading never gets
// a late pass or exit code 0, and the process returns within the budget plus
// gate.SchedulingAllowance.
func TestGateCommandsNeverOutliveABlockedReader(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sandtrap-ops")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	stubs := gateStubs(t)
	const budget = time.Second
	verify := []string{"image", "verify", "--tag", "0.1.1", "--digest", testDigest, "--timeout", "1s"}
	endpoints := []string{"collector", "check-endpoints", "--budget", "1s"}
	// A namespace the stubs answer for, and a digest they do not have.
	failVerify := []string{"image", "verify", "--tag", "0.1.1", "--digest", "sha256:" + strings.Repeat("0", 64), "--timeout", "1s"}

	for _, tc := range []struct {
		name               string
		args               []string
		blockOut, blockErr bool
		failingKubectl     bool
		drainAfter         time.Duration
		wantPass           bool
	}{
		{name: "verify, stdout never read", args: verify, blockOut: true, drainAfter: 1500 * time.Millisecond},
		{name: "endpoints, stdout never read", args: endpoints, blockOut: true, drainAfter: 1500 * time.Millisecond},
		{name: "endpoints, reader unblocks long after", args: endpoints, blockOut: true, drainAfter: 2500 * time.Millisecond},
		{name: "verify fails, stderr never read", args: failVerify, blockErr: true, drainAfter: 1500 * time.Millisecond},
		{name: "endpoints fail, stderr never read", args: endpoints, blockErr: true, failingKubectl: true, drainAfter: 1500 * time.Millisecond},
		{name: "verify, neither read", args: failVerify, blockOut: true, blockErr: true, drainAfter: 1500 * time.Millisecond},
		{name: "endpoints, slow reader in time", args: endpoints, blockOut: true, drainAfter: 200 * time.Millisecond, wantPass: true},
		{name: "verify, slow reader in time", args: verify, blockOut: true, drainAfter: 200 * time.Millisecond, wantPass: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := stubs
			if tc.failingKubectl {
				path = gateStubs(t)
				if err := os.WriteFile(filepath.Join(path, "kubectl"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), bin, tc.args...)
			cmd.Env = append(os.Environ(), "PATH="+path+string(os.PathListSeparator)+os.Getenv("PATH"))
			var readers []*os.File
			var writers []*os.File
			if tc.blockOut {
				r, w := fullPipe(t)
				cmd.Stdout, readers, writers = w, append(readers, r), append(writers, w)
			}
			if tc.blockErr {
				r, w := fullPipe(t)
				cmd.Stderr, readers, writers = w, append(readers, r), append(writers, w)
			}
			start := time.Now()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var took time.Duration
			exited := make(chan error, 1)
			go func() {
				err := cmd.Wait()
				took = time.Since(start)
				exited <- err
			}()
			time.Sleep(time.Until(start.Add(tc.drainAfter)))
			// Only now does anyone read. The child's copy of each writer is the
			// last one once ours is closed, so the reads end when it exits.
			read := make(chan string, len(readers))
			for i, r := range readers {
				_ = writers[i].Close()
				go func() {
					data, _ := io.ReadAll(r)
					read <- strings.TrimLeft(string(data), "x")
				}()
			}
			var err error
			select {
			case err = <-exited:
			case <-time.After(10 * time.Second):
				t.Fatal("the process did not exit")
			}
			var output strings.Builder
			for range readers {
				output.WriteString(<-read)
			}
			if limit := budget + gate.SchedulingAllowance; took > limit {
				t.Errorf("returned after %s, limit %s", took, limit)
			}
			if passed := strings.Contains(output.String(), "PASS"); passed != tc.wantPass || (err == nil) != tc.wantPass {
				t.Errorf("want pass %t: PASS written %t, exit error %v\n%s", tc.wantPass, passed, err, output.String())
			}
		})
	}
}
