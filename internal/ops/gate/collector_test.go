package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	kget      = "kubectl -n sandtrap-system get "
	epKey     = kget + "endpoints otel-collector -o json"
	slicesKey = kget + "endpointslices -l kubernetes.io/service-name=otel-collector -o json"
	depKey    = kget + "deployment otel-collector -o json"
)

func podKey(name string) string { return kget + "pod " + name + " -o json" }
func rsKey(name string) string  { return kget + "replicaset " + name + " -o json" }

func targetRef(kind, namespace, name, uid string) string {
	return fmt.Sprintf(`{"kind":%q,"namespace":%q,"name":%q,"uid":%q}`, kind, namespace, name, uid)
}

func podRef(name, uid string) string { return targetRef("Pod", "sandtrap-system", name, uid) }

// eps is a core/v1 Endpoints object with one ready address per targetRef. An
// empty targetRef is an address without one.
func eps(refs ...string) string {
	if len(refs) == 0 {
		return `{}`
	}
	return `{"subsets":[{"addresses":[` + strings.Join(addresses(refs), ",") + `]}]}`
}

func addresses(refs []string) []string {
	var out []string
	for _, r := range refs {
		if r == "" {
			out = append(out, `{"ip":"10.42.0.9"}`)
			continue
		}
		out = append(out, `{"ip":"10.42.0.9","targetRef":`+r+`}`)
	}
	return out
}

// endpoint is one entry of an EndpointSlice. Empty conditions leave readiness unset.
func endpoint(ref, conditions string) string {
	fields := []string{`"addresses":["10.42.0.9"]`, `"conditions":{` + conditions + `}`}
	if ref != "" {
		fields = append(fields, `"targetRef":`+ref)
	}
	return "{" + strings.Join(fields, ",") + "}"
}

func sliceList(endpoints ...string) string {
	return `{"items":[{"endpoints":[` + strings.Join(endpoints, ",") + `]}]}`
}

// objectJSON is a Pod, ReplicaSet or Deployment with its UID and owner references.
// The pod IPs matter only for a Pod.
func objectJSON(uid string, owners ...string) string {
	return fmt.Sprintf(`{"metadata":{"uid":%q,"ownerReferences":[%s]},"status":{"podIP":"10.42.0.9","podIPs":[{"ip":"10.42.0.9"}]}}`, uid, strings.Join(owners, ","))
}

func owner(kind, name, uid string, controller bool) string {
	return fmt.Sprintf(`{"kind":%q,"name":%q,"uid":%q,"controller":%t}`, kind, name, uid, controller)
}

const (
	newPod = "otel-collector-6d9f-abc12"
	newRS  = "otel-collector-6d9f"
	oldPod = "otel-collector-opentelemetry-collector-77b-xyz89"
)

// cluster sets up a passing collector: one new pod behind the Service.
func cluster() *fake {
	f := newFake()
	f.on(epKey, reply{data: eps(podRef(newPod, "pod-uid"))})
	f.on(slicesKey, reply{data: sliceList(endpoint(podRef(newPod, "pod-uid"), `"ready":true`))})
	f.on(podKey(newPod), reply{data: objectJSON("pod-uid", owner("ReplicaSet", newRS, "rs-uid", true))})
	f.on(rsKey(newRS), reply{data: objectJSON("rs-uid", owner("Deployment", "otel-collector", "dep-uid", true))})
	f.on(depKey, reply{data: objectJSON("dep-uid")})
	return f
}

func runEndpoints(f *fake, budget time.Duration) (string, error) {
	var out bytes.Buffer
	err := CollectorEndpoints(context.Background(), CollectorEndpointsOptions{
		Runner: f, Namespace: "sandtrap-system", Budget: budget, Interval: time.Millisecond, Stdout: &out,
	})
	return out.String(), err
}

// mustFail runs the check against a short budget and requires the state.
func mustFail(t *testing.T, f *fake, state error) string {
	t.Helper()
	out, err := runEndpoints(f, 200*time.Millisecond)
	if !errors.Is(err, ErrBudgetExhausted) || !errors.Is(err, state) {
		t.Errorf("err = %v, want budget exhausted and %v\n%s", err, state, out)
	}
	if strings.Contains(out, "PASS") {
		t.Errorf("a failed check printed PASS:\n%s", out)
	}
	return out
}

func TestCollectorEndpointsPass(t *testing.T) {
	out, err := runEndpoints(cluster(), time.Second)
	if err != nil || !strings.Contains(out, "PASS:") {
		t.Fatalf("err=%v\n%s", err, out)
	}
	t.Logf("sample pass output (fake runner):\n%s", out)
}

// SB-212 defect 4: a ready address that cannot be traced to a new collector pod
// is a failure.
func TestCollectorEndpointsRejectsAnAddressWithoutAPod(t *testing.T) {
	f := cluster()
	f.on(epKey, reply{data: eps("")})
	mustFail(t, f, ErrForeignEndpoint)
}

func TestCollectorEndpointsRejectsAnUnrelatedPod(t *testing.T) {
	f := cluster()
	f.on(epKey, reply{data: eps(podRef("lookalike", "u2"))})
	f.on(podKey("lookalike"), reply{data: objectJSON("u2", owner("ReplicaSet", "other-rs", "rs2", true))})
	f.on(rsKey("other-rs"), reply{data: objectJSON("rs2", owner("Deployment", "other", "dep2", true))})
	mustFail(t, f, ErrForeignEndpoint)
}

func TestCollectorEndpointsWaitsForTheOldPodToGo(t *testing.T) {
	f := cluster()
	f.on(epKey,
		reply{data: eps(podRef(oldPod, "old-uid"), podRef(newPod, "pod-uid"))},
		reply{data: eps(podRef(newPod, "pod-uid"))})
	out, err := runEndpoints(f, time.Second)
	if err != nil || !strings.Contains(out, "an old pod is still listed") || !strings.Contains(out, "PASS:") {
		t.Fatalf("err=%v\n%s", err, out)
	}
}

func TestCollectorEndpointsDistinctFailures(t *testing.T) {
	cases := []struct {
		name  string
		reply func(t *testing.T) reply
		state error
	}{
		{"old pod only", func(*testing.T) reply { return reply{data: eps(podRef(oldPod, "old-uid"))} }, ErrOldPodListed},
		{"old and new", func(*testing.T) reply {
			return reply{data: eps(podRef(oldPod, "old-uid"), podRef(newPod, "pod-uid"))}
		}, ErrOldPodListed},
		{"no endpoints", func(*testing.T) reply { return reply{data: eps()} }, ErrNoEndpoints},
		{"kubectl failed", func(t *testing.T) reply { return reply{err: exit1(t)} }, ErrKubectlFailed},
		{"kubectl printed a good list then exited 1", func(t *testing.T) reply {
			return reply{data: eps(podRef(newPod, "pod-uid")), err: exit1(t)}
		}, ErrKubectlFailed},
		{"unreadable JSON", func(*testing.T) reply { return reply{data: "{"} }, ErrKubectlFailed},
		{"empty output", func(*testing.T) reply { return reply{} }, ErrKubectlFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := cluster()
			f.on(epKey, tc.reply(t))
			mustFail(t, f, tc.state)
		})
	}
}

// A call that never returns on its own (a slow credential helper) is cut off by
// the budget, which covers the whole loop.
func TestCollectorEndpointsBudgetBoundsASlowCommand(t *testing.T) {
	f := cluster()
	f.on(epKey, reply{block: true})
	start := time.Now()
	mustFail(t, f, ErrKubectlFailed)
	if time.Since(start) > 3*time.Second {
		t.Errorf("took %s, budget was 200ms", time.Since(start))
	}
}

// The same rules hold for EndpointSlice endpoints, where an unset
// conditions.ready means ready.
func TestCollectorEndpointsChecksEndpointSlices(t *testing.T) {
	unrelated := podRef("lookalike", "u2")
	for _, tc := range []struct {
		name, slices string
		state        error
	}{
		{"unset readiness without a pod", sliceList(endpoint("", "")), ErrForeignEndpoint},
		{"unset readiness on an unrelated pod", sliceList(endpoint(podRef(newPod, "pod-uid"), `"ready":true`), endpoint(unrelated, "")), ErrForeignEndpoint},
		{"null readiness on an old pod", sliceList(endpoint(podRef(oldPod, "old"), `"ready":null`)), ErrOldPodListed},
		{"no slices", `{"items":[]}`, ErrNoEndpoints},
		{"nothing ready in the slices", sliceList(endpoint(podRef(newPod, "pod-uid"), `"ready":false`)), ErrNoEndpoints},
		{"unreadable", "{", ErrKubectlFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := cluster()
			f.on(slicesKey, reply{data: tc.slices})
			f.on(podKey("lookalike"), reply{data: objectJSON("u2")})
			mustFail(t, f, tc.state)
		})
	}
}

func TestCollectorEndpointsIgnoresNotReady(t *testing.T) {
	f := cluster()
	f.on(epKey, reply{data: `{"subsets":[{"addresses":[` + addresses([]string{podRef(newPod, "pod-uid")})[0] +
		`],"notReadyAddresses":[` + addresses([]string{podRef(oldPod, "old")})[0] + `]}]}`})
	f.on(slicesKey, reply{data: sliceList(
		endpoint(podRef(oldPod, "old"), `"ready":false`),
		endpoint(podRef(newPod, "pod-uid"), ""),
	)})
	if out, err := runEndpoints(f, time.Second); err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

// Every link of endpoint -> Pod -> ReplicaSet -> Deployment is compared by UID.
func TestCollectorEndpointsFollowsTheUIDChain(t *testing.T) {
	rsOwner := owner("ReplicaSet", newRS, "rs-uid", true)
	depOwner := owner("Deployment", "otel-collector", "dep-uid", true)
	target := func(ref string) func(*testing.T, *fake) {
		return func(_ *testing.T, f *fake) { f.on(epKey, reply{data: eps(ref)}) }
	}
	obj := func(key, data string) func(*testing.T, *fake) {
		return func(_ *testing.T, f *fake) { f.on(key, reply{data: data}) }
	}
	broken := func(key string) func(*testing.T, *fake) {
		return func(t *testing.T, f *fake) { f.on(key, reply{err: exit1(t)}) }
	}
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, *fake)
		state error
	}{
		{"targetRef is not a Pod", target(targetRef("Node", "sandtrap-system", newPod, "pod-uid")), ErrForeignEndpoint},
		{"targetRef in another namespace", target(targetRef("Pod", "default", newPod, "pod-uid")), ErrForeignEndpoint},
		{"targetRef without a uid", target(podRef(newPod, "")), ErrForeignEndpoint},
		{"targetRef name is a flag", target(podRef("--all", "pod-uid")), ErrForeignEndpoint},
		{"a pod of the same name was recreated", target(podRef(newPod, "earlier-uid")), ErrForeignEndpoint},
		{"pod cannot be fetched", broken(podKey(newPod)), ErrKubectlFailed},
		{"pod has no owner", obj(podKey(newPod), objectJSON("pod-uid")), ErrForeignEndpoint},
		{"pod owner is not its controller", obj(podKey(newPod), objectJSON("pod-uid", owner("ReplicaSet", newRS, "rs-uid", false))), ErrForeignEndpoint},
		{"pod has two controllers", obj(podKey(newPod), objectJSON("pod-uid", rsOwner, rsOwner)), ErrForeignEndpoint},
		{"pod is controlled by a StatefulSet", obj(podKey(newPod), objectJSON("pod-uid", owner("StatefulSet", newRS, "rs-uid", true))), ErrForeignEndpoint},
		{"ReplicaSet cannot be fetched", broken(rsKey(newRS)), ErrKubectlFailed},
		{"a ReplicaSet of the same name was recreated", obj(rsKey(newRS), objectJSON("other", depOwner)), ErrForeignEndpoint},
		{"ReplicaSet belongs to the old Deployment", obj(rsKey(newRS), objectJSON("rs-uid", owner("Deployment", "otel-collector-opentelemetry-collector", "old-dep", true))), ErrForeignEndpoint},
		{"ReplicaSet names the Deployment but has another uid", obj(rsKey(newRS), objectJSON("rs-uid", owner("Deployment", "otel-collector", "old-dep", true))), ErrForeignEndpoint},
		{"ReplicaSet owner is not its controller", obj(rsKey(newRS), objectJSON("rs-uid", owner("Deployment", "otel-collector", "dep-uid", false))), ErrForeignEndpoint},
		{"Deployment cannot be fetched", broken(depKey), ErrKubectlFailed},
		{"Deployment has no uid", obj(depKey, objectJSON("")), ErrForeignEndpoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := cluster()
			// Only the Endpoints view is varied; the slices stay healthy.
			tc.setup(t, f)
			mustFail(t, f, tc.state)
		})
	}
}

// kubectl warns on stderr (for example that Endpoints is deprecated).
func TestCollectorEndpointsIgnoresAStderrWarning(t *testing.T) {
	f := cluster()
	f.on(epKey, reply{data: eps(podRef(newPod, "pod-uid")), stderr: "Warning: v1 Endpoints is deprecated\n"})
	out, err := runEndpoints(f, time.Second)
	if err != nil || strings.Contains(out, "deprecated") {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

// Nothing the API supplied is printed, on a pass or a failure.
func TestCollectorEndpointsPrintsNoAPIStrings(t *testing.T) {
	const secret = "otel-collector-opaquevalue"
	for _, ref := range []string{
		podRef(secret, "pod-uid"),
		targetRef("opaquevalue", "opaquevalue", "opaquevalue", "opaquevalue"),
	} {
		f := cluster()
		f.on(epKey, reply{data: eps(ref)})
		f.on(slicesKey, reply{data: sliceList(endpoint(ref, ""))})
		f.on(podKey(secret), reply{data: objectJSON("pod-uid", owner("ReplicaSet", newRS, "rs-uid", true))})
		out, _ := runEndpoints(f, 100*time.Millisecond)
		if strings.Contains(out, "opaquevalue") {
			t.Errorf("API string printed:\n%s", out)
		}
	}
}

// The budget can cut off an attempt. That must not replace what the last
// complete attempt saw.
func TestCollectorEndpointsKeepsTheStateWhenTheBudgetCutsAnAttemptOff(t *testing.T) {
	f := cluster()
	f.on(epKey, reply{data: eps(podRef(oldPod, "old-uid"))}, reply{block: true})
	mustFail(t, f, ErrOldPodListed)
}

// A correct targetRef does not say where traffic goes: every address must be an
// IP of the referenced pod.
func TestCollectorEndpointsChecksTheAddressesAgainstThePod(t *testing.T) {
	ref := podRef(newPod, "pod-uid")
	good := endpoint(ref, `"ready":true`)
	withAddresses := func(list string) string {
		return strings.Replace(good, `"addresses":["10.42.0.9"]`, `"addresses":`+list, 1)
	}
	for _, tc := range []struct{ name, key, data string }{
		{"Endpoints ip is another address", epKey, strings.Replace(eps(ref), "10.42.0.9", "10.42.0.77", 1)},
		{"Endpoints address has no ip", epKey, strings.Replace(eps(ref), `"ip":"10.42.0.9",`, "", 1)},
		{"slice address is another address", slicesKey, sliceList(withAddresses(`["10.42.0.77"]`))},
		{"slice has no address", slicesKey, sliceList(withAddresses(`[]`))},
		{"one slice address of two is foreign", slicesKey, sliceList(withAddresses(`["10.42.0.9","10.42.0.77"]`))},
		{"slice address is not an IP", slicesKey, sliceList(withAddresses(`["collector.example"]`))},
		{"pod reports no IP", podKey(newPod), strings.Split(objectJSON("pod-uid", owner("ReplicaSet", newRS, "rs-uid", true)), `,"status"`)[0] + "}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := cluster()
			f.on(tc.key, reply{data: tc.data})
			mustFail(t, f, ErrForeignEndpoint)
		})
	}
}

// A dual-stack pod has two IPs, and one address can be written in two ways.
func TestCollectorEndpointsAcceptsEveryIPOfThePod(t *testing.T) {
	f := cluster()
	ref := podRef(newPod, "pod-uid")
	f.on(podKey(newPod), reply{data: strings.Replace(objectJSON("pod-uid", owner("ReplicaSet", newRS, "rs-uid", true)),
		`[{"ip":"10.42.0.9"}]`, `[{"ip":"10.42.0.9"},{"ip":"fd00::9"}]`, 1)})
	f.on(slicesKey, reply{data: sliceList(endpoint(ref, ""),
		strings.Replace(endpoint(ref, ""), "10.42.0.9", "fd00:0:0:0:0:0:0:9", 1))})
	if out, err := runEndpoints(f, time.Second); err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
}
