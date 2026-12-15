package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

// The four distinct ways the collector endpoint check can fail.
var (
	ErrKubectlFailed   = errors.New("kubectl failed")
	ErrNoEndpoints     = errors.New("no endpoints")
	ErrOldPodListed    = errors.New("an old pod is still listed")
	ErrBudgetExhausted = errors.New("budget exhausted")
)

const (
	defaultBudget   = 30 * time.Second
	defaultInterval = 3 * time.Second
	// oldCollectorPrefix is the pod name prefix of the pre-SB-160 Deployment.
	oldCollectorPrefix = "otel-collector-opentelemetry-collector-"
	newCollectorPrefix = "otel-collector-"
)

// CollectorEndpointsOptions configures CollectorEndpoints.
type CollectorEndpointsOptions struct {
	Runner    opexec.Runner
	Namespace string
	// Budget bounds the whole check, including every kubectl call. Zero means 30s.
	Budget time.Duration
	// Interval is the wait between attempts. Zero means 3s.
	Interval time.Duration
	Stdout   io.Writer
}

type endpoints struct {
	Subsets []struct {
		Addresses []struct {
			TargetRef struct {
				Name string `json:"name"`
			} `json:"targetRef"`
		} `json:"addresses"`
	} `json:"subsets"`
}

// CollectorEndpoints retries until the otel-collector Service has endpoints and
// none of them is a pod of the old collector Deployment. The budget is a wall
// clock for the whole loop, enforced with a context that every kubectl call
// shares, so a slow call (a credential helper, discovery) cannot outlast it.
// Failure returns one of ErrKubectlFailed, ErrNoEndpoints, ErrOldPodListed
// (the last state seen) joined with ErrBudgetExhausted.
func CollectorEndpoints(ctx context.Context, o CollectorEndpointsOptions) error {
	out := o.Stdout
	if out == nil {
		out = io.Discard
	}
	if o.Budget <= 0 {
		o.Budget = defaultBudget
	}
	if o.Interval <= 0 {
		o.Interval = defaultInterval
	}
	ctx, cancel := context.WithTimeout(ctx, o.Budget)
	defer cancel()

	var last error
	for attempt := 1; ; attempt++ {
		names, err := listEndpoints(ctx, o)
		if err == nil {
			fmt.Fprintf(out, "PASS: %d endpoint(s) behind otel-collector, none from the old Deployment: %s\n", len(names), strings.Join(names, ", "))
			return nil
		}
		last = err
		fmt.Fprintf(out, "attempt %d: %v\n", attempt, err)
		select {
		case <-ctx.Done():
			return exhausted(out, o.Budget, last)
		case <-time.After(o.Interval):
		}
		if ctx.Err() != nil {
			return exhausted(out, o.Budget, last)
		}
	}
}

func exhausted(out io.Writer, budget time.Duration, last error) error {
	fmt.Fprintf(out, "FAIL: budget of %s exhausted; last state: %v\n", budget, last)
	return errors.Join(ErrBudgetExhausted, last)
}

// listEndpoints returns the validated pod names behind the Service, or the
// state that stops the check from passing.
func listEndpoints(ctx context.Context, o CollectorEndpointsOptions) ([]string, error) {
	data, err := output(ctx, o.Runner, "kubectl", []string{
		"-n", o.Namespace, "get", "endpoints", "otel-collector", "-o", "json",
	})
	if err != nil {
		return nil, fmt.Errorf("%w (%s)", ErrKubectlFailed, describe(err))
	}
	var ep endpoints
	if json.Unmarshal(data, &ep) != nil {
		return nil, fmt.Errorf("%w (unreadable JSON)", ErrKubectlFailed)
	}
	var names []string
	old := false
	for _, subset := range ep.Subsets {
		for _, addr := range subset.Addresses {
			n := addr.TargetRef.Name
			if strings.HasPrefix(n, oldCollectorPrefix) {
				old = true
			}
			names = append(names, name(n, newCollectorPrefix))
		}
	}
	switch {
	case len(names) == 0:
		return nil, ErrNoEndpoints
	case old:
		return nil, ErrOldPodListed
	}
	return names, nil
}
