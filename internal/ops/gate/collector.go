package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

// The distinct ways the collector endpoint check can fail.
var (
	ErrKubectlFailed   = errors.New("kubectl failed")
	ErrNoEndpoints     = errors.New("no endpoints")
	ErrOldPodListed    = errors.New("an old pod is still listed")
	ErrForeignEndpoint = errors.New("an address is not a new collector pod")
	ErrBudgetExhausted = errors.New("budget exhausted")
)

const (
	defaultBudget   = 30 * time.Second
	defaultInterval = 3 * time.Second
	// oldCollectorPrefix is the pod name prefix of the pre-SB-160 Deployment.
	// It only chooses the failure message: the UID chain rejects these pods anyway.
	oldCollectorPrefix = "otel-collector-opentelemetry-collector-"
)

// CollectorEndpointsOptions configures CollectorEndpoints.
type CollectorEndpointsOptions struct {
	Runner    opexec.Runner
	Namespace string
	// Budget is a wall-clock bound on the whole check, including every kubectl
	// call and the draining of its pipes. Zero means 30s.
	Budget time.Duration
	// Interval is the wait between attempts. Zero means 3s.
	Interval time.Duration
	Stdout   io.Writer
}

type objectRef struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid"`
}

type endpoints struct {
	Subsets []struct {
		Addresses []struct {
			IP        string     `json:"ip"`
			TargetRef *objectRef `json:"targetRef"`
		} `json:"addresses"`
	} `json:"subsets"`
}

type ownerRef struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid"`
	Controller bool   `json:"controller"`
}

type endpointSlices struct {
	Items []struct {
		Endpoints []struct {
			// Ready is nil when unset, which the API treats as ready.
			Conditions struct {
				Ready *bool `json:"ready"`
			} `json:"conditions"`
			Addresses []string   `json:"addresses"`
			TargetRef *objectRef `json:"targetRef"`
		} `json:"endpoints"`
	} `json:"items"`
}

// object is the part of a Pod, ReplicaSet or Deployment that the chain reads.
type object struct {
	Metadata struct {
		UID             string     `json:"uid"`
		OwnerReferences []ownerRef `json:"ownerReferences"`
	} `json:"metadata"`
	// Status is read for a Pod only.
	Status struct {
		PodIP  string `json:"podIP"`
		PodIPs []struct {
			IP string `json:"ip"`
		} `json:"podIPs"`
	} `json:"status"`
}

// target is one ready entry: where traffic goes and the object it is said to be.
type target struct {
	ips []string
	ref *objectRef
}

// hasIPs reports whether there is at least one address and each is an IP of the pod.
func (pod object) hasIPs(ips []string) bool {
	own := map[netip.Addr]bool{}
	for _, v := range append([]struct {
		IP string `json:"ip"`
	}{{pod.Status.PodIP}}, pod.Status.PodIPs...) {
		if a, err := netip.ParseAddr(v.IP); err == nil {
			own[a] = true
		}
	}
	for _, v := range ips {
		if a, err := netip.ParseAddr(v); err != nil || !own[a] {
			return false
		}
	}
	return len(ips) > 0
}

// CollectorEndpoints retries until the otel-collector Service has ready
// endpoints and every one of them is, by UID, a pod of the Deployment
// otel-collector. It returns within the budget, whatever its commands do.
// Failure returns ErrBudgetExhausted joined with the last state seen:
// ErrKubectlFailed, ErrNoEndpoints, ErrOldPodListed or ErrForeignEndpoint.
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
	ctx, cancel, drain := bound(ctx, o.Budget)
	defer cancel()
	r := newReport(out)
	err := within(o.Budget, r, func() error { return retryEndpoints(ctx, o, drain, r) },
		func(out io.Writer, last error) error {
			if last == nil {
				last = fmt.Errorf("%w (timed out before a check finished)", ErrKubectlFailed)
			}
			return exhausted(out, o.Budget, last)
		})
	if errors.Is(err, ErrNotWritten) {
		return errors.Join(ErrBudgetExhausted, err)
	}
	return err
}

// retryEndpoints is the work of CollectorEndpoints, on options with defaults.
func retryEndpoints(ctx context.Context, o CollectorEndpointsOptions, drain time.Duration, out *report) error {
	var last error
	for attempt := 1; ; attempt++ {
		count, err := checkEndpoints(ctx, o, drain)
		if err == nil {
			if out.pass(ctx, "PASS: %d ready endpoint(s) behind otel-collector, all pods of the new Deployment\n", count) {
				return nil
			}
			err = fmt.Errorf("%w (timed out before the check finished)", ErrKubectlFailed)
		}
		fmt.Fprintf(out, "attempt %d: %v\n", attempt, err)
		// An attempt the budget cut off does not replace what a complete one saw.
		if last == nil || ctx.Err() == nil {
			last = err
			out.saw(last)
		}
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

// get runs `kubectl -n <ns> get <args...> -o json` and parses it.
func get(ctx context.Context, o CollectorEndpointsOptions, drain time.Duration, into any, args ...string) error {
	full := append([]string{"-n", o.Namespace, "get"}, args...)
	data, err := output(ctx, o.Runner, drain, "kubectl", append(full, "-o", "json"))
	if err != nil {
		return fmt.Errorf("%w (get %s: %s)", ErrKubectlFailed, args[0], describe(err))
	}
	if json.Unmarshal(data, into) != nil {
		return fmt.Errorf("%w (get %s: unreadable JSON)", ErrKubectlFailed, args[0])
	}
	return nil
}

// controllerOwner returns the one managing controller of an object, if it is of
// the wanted kind and has a UID.
func controllerOwner(refs []ownerRef, kind string) (ownerRef, bool) {
	var found ownerRef
	n := 0
	for _, ref := range refs {
		if ref.Controller {
			found, n = ref, n+1
		}
	}
	return found, n == 1 && found.Kind == kind && found.UID != ""
}

func isName(n string) bool { return len(n) <= 253 && dnsNameRE.MatchString(n) }

// checkTarget follows endpoint -> Pod -> ReplicaSet -> Deployment by UID. A name
// only says which object to fetch. It is never the comparison.
func checkTarget(ctx context.Context, o CollectorEndpointsOptions, drain time.Duration, t target, deploymentUID string) error {
	ref := t.ref
	switch {
	case ref == nil:
		return fmt.Errorf("%w: it has no targetRef", ErrForeignEndpoint)
	case strings.HasPrefix(ref.Name, oldCollectorPrefix):
		return ErrOldPodListed
	case ref.Kind != "Pod" || ref.Namespace != o.Namespace:
		return fmt.Errorf("%w: its targetRef is not a Pod in the namespace", ErrForeignEndpoint)
	case ref.UID == "" || !isName(ref.Name):
		return fmt.Errorf("%w: its targetRef has no usable name and uid", ErrForeignEndpoint)
	}
	var pod object
	if err := get(ctx, o, drain, &pod, "pod", ref.Name); err != nil {
		return err
	}
	if pod.Metadata.UID != ref.UID {
		return fmt.Errorf("%w: its targetRef uid is not the uid of the pod of that name", ErrForeignEndpoint)
	}
	if !pod.hasIPs(t.ips) {
		return fmt.Errorf("%w: its address is not an IP of its pod", ErrForeignEndpoint)
	}
	rsRef, ok := controllerOwner(pod.Metadata.OwnerReferences, "ReplicaSet")
	if !ok || !isName(rsRef.Name) {
		return fmt.Errorf("%w: its pod is not controlled by a ReplicaSet", ErrForeignEndpoint)
	}
	var rs object
	if err := get(ctx, o, drain, &rs, "replicaset", rsRef.Name); err != nil {
		return err
	}
	if rs.Metadata.UID != rsRef.UID {
		return fmt.Errorf("%w: its pod's owner uid is not the uid of the ReplicaSet of that name", ErrForeignEndpoint)
	}
	depRef, ok := controllerOwner(rs.Metadata.OwnerReferences, "Deployment")
	if !ok || depRef.UID != deploymentUID {
		return fmt.Errorf("%w: its ReplicaSet is not controlled by the otel-collector Deployment", ErrForeignEndpoint)
	}
	return nil
}

// readyTargets returns every ready address of the Endpoints
// object and, separately, of every ready endpoint of its EndpointSlices.
func readyTargets(ctx context.Context, o CollectorEndpointsOptions, drain time.Duration) (fromEndpoints, fromSlices []target, err error) {
	var ep endpoints
	if err := get(ctx, o, drain, &ep, "endpoints", "otel-collector"); err != nil {
		return nil, nil, err
	}
	for _, subset := range ep.Subsets {
		for _, addr := range subset.Addresses {
			fromEndpoints = append(fromEndpoints, target{[]string{addr.IP}, addr.TargetRef})
		}
	}
	var list endpointSlices
	if err := get(ctx, o, drain, &list, "endpointslices", "-l", "kubernetes.io/service-name=otel-collector"); err != nil {
		return nil, nil, err
	}
	for _, slice := range list.Items {
		for _, e := range slice.Endpoints {
			if e.Conditions.Ready == nil || *e.Conditions.Ready {
				fromSlices = append(fromSlices, target{e.Addresses, e.TargetRef})
			}
		}
	}
	return fromEndpoints, fromSlices, nil
}

// checkEndpoints makes one attempt and returns the number of ready addresses.
func checkEndpoints(ctx context.Context, o CollectorEndpointsOptions, drain time.Duration) (int, error) {
	fromEndpoints, fromSlices, err := readyTargets(ctx, o, drain)
	if err != nil {
		return 0, err
	}
	// Both views must show a ready endpoint: one without the other is ambiguous.
	if len(fromEndpoints) == 0 || len(fromSlices) == 0 {
		return 0, ErrNoEndpoints
	}
	var deployment object
	if err := get(ctx, o, drain, &deployment, "deployment", "otel-collector"); err != nil {
		return 0, err
	}
	if deployment.Metadata.UID == "" {
		return 0, fmt.Errorf("%w: the otel-collector Deployment has no uid", ErrForeignEndpoint)
	}
	// An old pod is the more useful thing to report, wherever it is listed.
	var first error
	for _, t := range append(fromSlices, fromEndpoints...) {
		if ctx.Err() != nil {
			break
		}
		err := checkTarget(ctx, o, drain, t, deployment.Metadata.UID)
		if errors.Is(err, ErrOldPodListed) {
			return 0, err
		}
		if first == nil {
			first = err
		}
	}
	// Reading and parsing count against the budget too: a check that did not
	// finish inside it did not pass.
	if first == nil && ctx.Err() != nil {
		first = fmt.Errorf("%w (timed out before every address was checked)", ErrKubectlFailed)
	}
	return len(fromEndpoints), first
}
