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

// The review's reproduction: a reply just under the cap arrives shortly before
// the deadline, and decoding it takes longer than what is left.
func TestBudgetIsAHardBoundForALargeReplyUnderTheCap(t *testing.T) {
	const budget = time.Second
	list := `{"items":[` + strings.Repeat("{},", 1389999) + `{}]}`
	if len(list) >= maxOutput {
		t.Fatalf("the reply is %d bytes, not under the cap", len(list))
	}
	dir := t.TempDir()
	files := map[string]string{
		"list":       list,
		"deployment": deploymentOK,
		"image":      image(cfgNew, repo+"@"+digest),
		"endpoints":  eps(podRef(newPod, "pod-uid")),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The list is the pods reply for one gate and the slices reply for the other.
	fakeBinaries(t, `cd '`+dir+`'
case "$*" in
  crictl*) exec cat image;;
  *"get deployment"*) exec cat deployment;;
  *"get endpoints "*) exec cat endpoints;;
  *) sleep 0.59; exec cat list;;
esac`)
	gates := map[string]func(io.Writer) error{
		"image verify": func(out io.Writer) error {
			return ControllerImage(context.Background(), ControllerImageOptions{
				Runner: opexec.RealRunner{}, Namespace: "sandtrap-system", Repository: repo, Tag: tag, Digest: digest, Timeout: budget, Stdout: out,
			})
		},
		"check-endpoints": func(out io.Writer) error {
			return CollectorEndpoints(context.Background(), CollectorEndpointsOptions{
				Runner: opexec.RealRunner{}, Namespace: "sandtrap-system", Budget: budget, Stdout: out,
			})
		},
	}
	for name, run := range gates {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			start := time.Now()
			err := run(&out)
			took := time.Since(start)
			t.Logf("returned after %s", took)
			if took > budget+SchedulingAllowance {
				t.Errorf("returned after %s, budget %s", took, budget)
			}
			if err == nil || strings.Contains(out.String(), "PASS") {
				t.Errorf("err = %v\n%s", err, out.String())
			}
		})
	}
}

// deaf is a runner that ignores cancellation: the bound does not depend on the
// work noticing that its time is up.
type deaf struct{ *fake }

func (d deaf) Run(ctx context.Context, spec opexec.Spec) error {
	time.Sleep(3 * time.Second)
	return d.fake.Run(context.WithoutCancel(ctx), spec)
}

func TestBudgetIsAHardBoundWhenTheWorkDoesNotStop(t *testing.T) {
	const budget = time.Second
	var out bytes.Buffer
	start := time.Now()
	err := ControllerImage(context.Background(), ControllerImageOptions{
		Runner: deaf{healthy()}, Namespace: "sandtrap-system", Repository: repo, Tag: tag, Digest: digest, Timeout: budget, Stdout: &out,
	})
	if took := time.Since(start); took > budget+SchedulingAllowance {
		t.Errorf("image verify returned after %s", took)
	}
	if !errors.Is(err, ErrGateFailed) || !strings.Contains(out.String(), "FAIL: the time limit passed") || strings.Contains(out.String(), "PASS") {
		t.Errorf("image verify: err = %v\n%s", err, out.String())
	}

	out.Reset()
	start = time.Now()
	err = CollectorEndpoints(context.Background(), CollectorEndpointsOptions{
		Runner: deaf{cluster()}, Namespace: "sandtrap-system", Budget: budget, Stdout: &out,
	})
	if took := time.Since(start); took > budget+SchedulingAllowance {
		t.Errorf("check-endpoints returned after %s", took)
	}
	if !errors.Is(err, ErrBudgetExhausted) || !errors.Is(err, ErrKubectlFailed) || !strings.Contains(out.String(), "FAIL: budget of 1s exhausted") {
		t.Errorf("check-endpoints: err = %v\n%s", err, out.String())
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// A PASS that could not be written was not reported.
func TestAPassThatCannotBeWrittenIsNotAPass(t *testing.T) {
	err := ControllerImage(context.Background(), ControllerImageOptions{
		Runner: healthy(), Namespace: "sandtrap-system", Repository: repo, Tag: tag, Digest: digest, Timeout: time.Second, Stdout: brokenWriter{},
	})
	if !errors.Is(err, ErrGateFailed) {
		t.Errorf("image verify: err = %v", err)
	}
	err = CollectorEndpoints(context.Background(), CollectorEndpointsOptions{
		Runner: cluster(), Namespace: "sandtrap-system", Budget: time.Second, Stdout: brokenWriter{},
	})
	if !errors.Is(err, ErrBudgetExhausted) {
		t.Errorf("check-endpoints: err = %v", err)
	}
}
