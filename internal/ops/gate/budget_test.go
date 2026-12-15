package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// The budget covers reading and parsing too: the review's stress case, 2,000
// slices of 100 ready entries each.
func TestBudgetIsAHardBoundForAHugeEndpointList(t *testing.T) {
	const budget = time.Second
	dir := t.TempDir()
	ref := podRef(newPod, "pod-uid")
	entries := strings.TrimSuffix(strings.Repeat(endpoint(ref, "")+",", 100), ",")
	lists := strings.TrimSuffix(strings.Repeat(`{"endpoints":[`+entries+`]},`, 2000), ",")
	files := map[string]string{
		"endpoints":  eps(ref),
		"slices":     `{"items":[` + lists + `]}`,
		"pod":        objectJSON("pod-uid", owner("ReplicaSet", newRS, "rs-uid", true)),
		"replicaset": objectJSON("rs-uid", owner("Deployment", "otel-collector", "dep-uid", true)),
		"deployment": objectJSON("dep-uid"),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fakeBinaries(t, `case "$4" in endpointslices) f=slices;; *) f=$4;; esac; exec cat '`+dir+`'/$f`)
	var out bytes.Buffer
	start := time.Now()
	err := CollectorEndpoints(context.Background(), CollectorEndpointsOptions{
		Runner: opexec.RealRunner{}, Namespace: "sandtrap-system", Budget: budget, Stdout: &out,
	})
	if took := time.Since(start); took > budget {
		t.Errorf("returned after %s, budget %s", took, budget)
	}
	if err == nil || strings.Contains(out.String(), "PASS") || !strings.Contains(out.String(), "output too large") {
		t.Errorf("err = %v\n%s", err, out.String())
	}
}

// slow answers like the fake, but each call takes a while and ignores
// cancellation. It counts the calls started after the deadline.
type slow struct {
	*fake
	each  time.Duration
	after int
}

func (s *slow) Run(ctx context.Context, spec opexec.Spec) error {
	if ctx.Err() != nil {
		s.after++
	}
	time.Sleep(s.each)
	return s.fake.Run(context.WithoutCancel(ctx), spec)
}

func TestNothingRunsAfterTheDeadline(t *testing.T) {
	f := cluster()
	var refs []string
	for i := range 200 {
		name := fmt.Sprintf("otel-collector-6d9f-%d", i)
		refs = append(refs, podRef(name, "pod-uid"))
		f.on(podKey(name), reply{data: objectJSON("pod-uid", owner("ReplicaSet", newRS, "rs-uid", true))})
	}
	f.on(epKey, reply{data: eps(refs...)})
	s := &slow{fake: f, each: 10 * time.Millisecond}
	err := CollectorEndpoints(context.Background(), CollectorEndpointsOptions{
		Runner: s, Namespace: "sandtrap-system", Budget: 200 * time.Millisecond, Stdout: io.Discard,
	})
	if err == nil || s.after != 0 {
		t.Errorf("check-endpoints: err = %v, %d calls after the deadline", err, s.after)
	}

	h := healthy()
	var items []string
	for i := range 200 {
		items = append(items, pod(fmt.Sprintf("sandtrap-controller-%d", i), ref, "Running", cfgNew))
	}
	h.on(podsKey, reply{data: pods(items...)})
	s = &slow{fake: h, each: 10 * time.Millisecond}
	err = ControllerImage(context.Background(), ControllerImageOptions{
		Runner: s, Namespace: "sandtrap-system", Repository: repo, Tag: tag, Digest: digest, Timeout: 200 * time.Millisecond, Stdout: io.Discard,
	})
	if err == nil || s.after != 0 {
		t.Errorf("image verify: err = %v, %d calls after the deadline", err, s.after)
	}
}

// Good answers that arrive after the deadline are not a pass.
func TestASuccessAfterTheDeadlineIsNotAPass(t *testing.T) {
	var out bytes.Buffer
	err := CollectorEndpoints(context.Background(), CollectorEndpointsOptions{
		Runner: &slow{fake: cluster(), each: 60 * time.Millisecond}, Namespace: "sandtrap-system", Budget: 200 * time.Millisecond, Stdout: &out,
	})
	if err == nil || strings.Contains(out.String(), "PASS") {
		t.Errorf("check-endpoints: err = %v\n%s", err, out.String())
	}
	out.Reset()
	err = ControllerImage(context.Background(), ControllerImageOptions{
		Runner: &slow{fake: healthy(), each: 60 * time.Millisecond}, Namespace: "sandtrap-system",
		Repository: repo, Tag: tag, Digest: digest, Timeout: 200 * time.Millisecond, Stdout: &out,
	})
	if err == nil || strings.Contains(out.String(), "PASS") {
		t.Errorf("image verify: err = %v\n%s", err, out.String())
	}
}
