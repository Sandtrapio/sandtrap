package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

type reply struct {
	data  string
	err   error
	block bool // wait for the context, like a slow credential helper
	// stderr is what the command also wrote to stderr.
	stderr string
}

// fake answers by the command line. Unknown commands fail.
type fake struct {
	mu      sync.Mutex
	replies map[string][]reply // the last reply repeats
	calls   map[string]int
}

func newFake() *fake { return &fake{replies: map[string][]reply{}, calls: map[string]int{}} }

func (f *fake) on(key string, r ...reply) { f.replies[key] = r }

func (f *fake) reply(ctx context.Context, name string, args []string) (reply, error) {
	key := name + " " + strings.Join(args, " ")
	f.mu.Lock()
	rs, ok := f.replies[key]
	n := f.calls[key]
	f.calls[key]++
	f.mu.Unlock()
	if !ok {
		return reply{}, fmt.Errorf("unexpected command %s", key)
	}
	if n >= len(rs) {
		n = len(rs) - 1
	}
	r := rs[n]
	if r.block {
		<-ctx.Done()
		return reply{}, ctx.Err()
	}
	return r, r.err
}

func (f *fake) Output(ctx context.Context, name string, args []string) ([]byte, error) {
	r, err := f.reply(ctx, name, args)
	return []byte(r.stderr + r.data), err
}

func (f *fake) Run(ctx context.Context, spec opexec.Spec) error {
	r, err := f.reply(ctx, spec.Name, spec.Args)
	if spec.Stderr != nil {
		_, _ = io.WriteString(spec.Stderr, r.stderr)
	}
	if spec.Stdout != nil {
		_, _ = io.WriteString(spec.Stdout, r.data)
	}
	return err
}
func (f *fake) LookPath(file string) (string, error) { return "/usr/bin/" + file, nil }

func exit1(t *testing.T) error {
	t.Helper()
	err := exec.CommandContext(context.Background(), "sh", "-c", "exit 1").Run()
	if err == nil {
		t.Fatal("expected an exit error")
	}
	return err
}

const (
	repo   = "ghcr.io/sandtrapio/sandtrap-controller"
	tag    = "0.1.1"
	ref    = repo + ":" + tag
	digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	cfgNew = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	cfgOld = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
)

func crictlKey(image string) string {
	return "k3s crictl inspecti -o json " + image
}

func image(id string, repoDigests ...string) string {
	quoted := make([]string, len(repoDigests))
	for i, d := range repoDigests {
		quoted[i] = fmt.Sprintf("%q", d)
	}
	idField := fmt.Sprintf("%q", id)
	if id == "" {
		idField = "null"
	}
	return fmt.Sprintf(`{"status":{"id":%s,"repoDigests":[%s]}}`, idField, strings.Join(quoted, ","))
}

func pod(name, imageRef, phase, imageID string) string {
	status := fmt.Sprintf(`"containerStatuses":[{"name":"controller","state":{"running":{}},"imageID":%q}]`, imageID)
	return fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"containers":[{"name":"controller","image":%q}]},"status":{"phase":%q,%s}}`, name, imageRef, phase, status)
}

func pods(items ...string) string { return `{"items":[` + strings.Join(items, ",") + `]}` }

const deploymentOK = `{"spec":{"template":{"spec":{"containers":[{"name":"controller","image":"` + ref + `"}]}}}}`

// healthy sets up a passing cluster: two pods, one reporting a repo digest and
// one a config digest, both the tag's image.
const podsKey = "kubectl -n sandtrap-system get pods -l app.kubernetes.io/name=sandtrap-controller -o json"

func healthy() *fake {
	f := newFake()
	f.on("kubectl -n sandtrap-system get deployment sandtrap-controller -o json", reply{data: deploymentOK})
	f.on("kubectl -n sandtrap-system get pods -l app.kubernetes.io/name=sandtrap-controller -o json", reply{data: pods(
		pod("sandtrap-controller-aaa", ref, "Running", repo+"@"+digest),
		pod("sandtrap-controller-bbb", ref, "Running", cfgNew),
	)})
	f.on(crictlKey(ref), reply{data: image(cfgNew, repo+"@"+digest)})
	f.on(crictlKey(repo+"@"+digest), reply{data: image(cfgNew, repo+"@"+digest)})
	f.on(crictlKey(cfgNew), reply{data: image(cfgNew, repo+"@"+digest)})
	return f
}

func runImage(f *fake, mutate func(*ControllerImageOptions)) (string, error) {
	var out bytes.Buffer
	o := ControllerImageOptions{Runner: f, Namespace: "sandtrap-system", Repository: repo, Tag: tag, Digest: digest, Timeout: 5 * time.Second, Stdout: &out}
	if mutate != nil {
		mutate(&o)
	}
	err := ControllerImage(context.Background(), o)
	return out.String(), err
}

func TestControllerImagePassesForRepoDigestAndConfigDigestImageIDs(t *testing.T) {
	out, err := runImage(healthy(), nil)
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	t.Logf("sample pass output (fake runner):\n%s", out)
	for _, want := range []string{"PASS:", "pod#1 runs image " + cfgNew, "pod#2 runs image " + cfgNew, "pushed digest " + digest} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestControllerImageFailsClosed(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(t *testing.T, f *fake)
		mutate func(*ControllerImageOptions)
		want   string
	}{
		{"partial pod list then exit 1", func(t *testing.T, f *fake) {
			f.on(podsKey, reply{data: pods(pod("sandtrap-controller-aaa", ref, "Running", cfgNew)), err: exit1(t)})
		}, nil, "pods: kubectl get pods exit status 1"},
		{"no pods", func(t *testing.T, f *fake) { f.on(podsKey, reply{data: pods()}) }, nil, "no running controller pod"},
		{"only a pending pod", func(t *testing.T, f *fake) {
			f.on(podsKey, reply{data: pods(pod("sandtrap-controller-aaa", ref, "Pending", cfgNew))})
		}, nil, "no running controller pod"},
		{"pod on an old tag", func(t *testing.T, f *fake) {
			f.on(podsKey, reply{data: pods(pod("sandtrap-controller-aaa", ref, "Running", cfgNew), pod("sandtrap-controller-old", repo+":0.1.0", "Running", cfgOld))})
		}, nil, "pod#2 does not reference the expected tag"},
		{"terminating pod", func(t *testing.T, f *fake) {
			p := strings.Replace(pod("sandtrap-controller-aaa", ref, "Running", cfgNew), `"metadata":{`, `"metadata":{"deletionTimestamp":"2026-12-12T10:00:00Z",`, 1)
			f.on(podsKey, reply{data: pods(p)})
		}, nil, "still terminating"},
		{"pod image ID empty", func(t *testing.T, f *fake) {
			f.on(podsKey, reply{data: pods(pod("sandtrap-controller-aaa", ref, "Running", ""))})
		}, nil, "reports no image ID"},
		{"pod image ID null", func(t *testing.T, f *fake) {
			f.on(podsKey, reply{data: pods(pod("sandtrap-controller-aaa", ref, "Running", "null"))})
		}, nil, "reports no image ID"},
		{"pod has no container status", func(t *testing.T, f *fake) {
			f.on(podsKey, reply{data: pods(strings.Replace(pod("sandtrap-controller-aaa", ref, "Running", "x"), `"containerStatuses":[{"name":"controller","state":{"running":{}},"imageID":"x"}]`, `"containerStatuses":[]`, 1))})
		}, nil, "no single controller container status"},
		{"both IDs missing", func(t *testing.T, f *fake) {
			f.on(podsKey, reply{data: pods(pod("sandtrap-controller-aaa", ref, "Running", repo+"@"+digest))})
			f.on(crictlKey(ref), reply{data: image("", repo+"@"+digest)})
			f.on(crictlKey(repo+"@"+digest), reply{data: image("", repo+"@"+digest)})
		}, nil, "missing or malformed image id"},
		{"image ID mismatch", func(t *testing.T, f *fake) {
			f.on(podsKey, reply{data: pods(pod("sandtrap-controller-aaa", ref, "Running", cfgOld))})
			f.on(crictlKey(cfgOld), reply{data: image(cfgOld, repo+"@sha256:"+strings.Repeat("9", 64))})
		}, nil, "runs image " + cfgOld + ", not the tag's image " + cfgNew},
		{"pushed digest not among the tag's repo digests", func(t *testing.T, f *fake) {
			f.on(crictlKey(ref), reply{data: image(cfgNew, repo+"@sha256:"+strings.Repeat("9", 64))})
		}, nil, "pushed digest " + digest + " is not among the repo digests"},
		{"digest is only a prefix of a node digest", func(t *testing.T, f *fake) {
			f.on(crictlKey(ref), reply{data: image(cfgNew, repo+"@"+digest+"ab")})
		}, nil, "is not among the repo digests"},
		{"empty expected digest", nil, func(o *ControllerImageOptions) { o.Digest = "" }, "expected digest must be sha256"},
		{"short expected digest", nil, func(o *ControllerImageOptions) { o.Digest = "sha256:abc" }, "expected digest must be sha256"},
		{"crictl fails for the tag", func(t *testing.T, f *fake) {
			f.on(crictlKey(ref), reply{err: exit1(t)})
		}, nil, "crictl inspecti exit status 1"},
		{"deployment on another tag", func(t *testing.T, f *fake) {
			f.on("kubectl -n sandtrap-system get deployment sandtrap-controller -o json", reply{data: strings.Replace(deploymentOK, tag, "0.1.0", 1)})
		}, nil, "deployment sandtrap-controller does not reference"},
		{"deployment lookup fails", func(t *testing.T, f *fake) {
			f.on("kubectl -n sandtrap-system get deployment sandtrap-controller -o json", reply{err: exit1(t)})
		}, nil, "deployment: kubectl get deployment exit status 1"},
		{"truncated output", func(t *testing.T, f *fake) {
			f.on(podsKey, reply{data: pods(pod("sandtrap-controller-aaa", ref, "Running", cfgNew)), err: exec.ErrWaitDelay})
		}, nil, "output incomplete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := healthy()
			if tc.setup != nil {
				tc.setup(t, f)
			}
			out, err := runImage(f, tc.mutate)
			if !errors.Is(err, ErrGateFailed) {
				t.Fatalf("err = %v, want ErrGateFailed\n%s", err, out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("output lacks %q:\n%s", tc.want, out)
			}
			if strings.Contains(out, "PASS") {
				t.Errorf("a failed gate printed PASS:\n%s", out)
			}
		})
	}
}

func TestControllerImageSampleFailureOutput(t *testing.T) {
	f := healthy()
	f.on("kubectl -n sandtrap-system get pods -l app.kubernetes.io/name=sandtrap-controller -o json",
		reply{data: pods(pod("sandtrap-controller-aaa", ref, "Running", cfgOld))})
	f.on(crictlKey(cfgOld), reply{data: image(cfgOld)})
	out, err := runImage(f, nil)
	if err == nil {
		t.Fatal("expected failure")
	}
	t.Logf("sample fail output (fake runner):\n%s", out)
}

// SB-212 defect 1: a sidecar listed first reports the fresh image while the
// controller container still runs the stale one.
func TestControllerImageReadsTheControllerContainerByName(t *testing.T) {
	p := `{"metadata":{"name":"sandtrap-controller-aaa"},` +
		`"spec":{"containers":[{"name":"controller","image":"` + ref + `"},{"name":"a-sidecar","image":"example.com/sidecar:1"}]},` +
		`"status":{"phase":"Running","containerStatuses":[` +
		`{"name":"a-sidecar","state":{"running":{}},"imageID":"` + cfgNew + `"},` +
		`{"name":"controller","state":{"running":{}},"imageID":"` + cfgOld + `"}]}}`
	f := healthy()
	f.on(podsKey, reply{data: pods(p)})
	f.on(crictlKey(cfgOld), reply{data: image(cfgOld)})
	out, err := runImage(f, nil)
	if !errors.Is(err, ErrGateFailed) || strings.Contains(out, "PASS") {
		t.Fatalf("a stale controller passed: err = %v\n%s", err, out)
	}
}

// SB-212 defect 2: a tag says nothing about which content is running, even when
// the node resolves it to the right image.
func TestControllerImageRejectsAMutableImageID(t *testing.T) {
	for _, id := range []string{ref, repo + ":latest", "docker-pullable://" + ref, repo, "sha256:2222", "2222222222222222222222222222222222222222222222222222222222222222", ref + "@" + digest} {
		f := healthy()
		f.on(podsKey, reply{data: pods(pod("sandtrap-controller-aaa", ref, "Running", id))})
		f.on(crictlKey(strings.TrimPrefix(id, "docker-pullable://")), reply{data: image(cfgNew, repo+"@"+digest)})
		out, err := runImage(f, nil)
		if !errors.Is(err, ErrGateFailed) || strings.Contains(out, "PASS") {
			t.Errorf("image ID %q passed: err = %v\n%s", id, err, out)
		}
	}
}

// SB-212 defect 3: crictl warns on stderr about its config and still exits 0
// with good JSON on stdout.
func TestControllerImageIgnoresAStderrWarning(t *testing.T) {
	const warning = `time="2026-12-13T10:00:00Z" level=warning msg="Config \"/etc/crictl.yaml\" does not exist, secretwarningtext"` + "\n"
	f := healthy()
	for key, rs := range f.replies {
		if strings.HasPrefix(key, "k3s crictl") {
			r := rs[0]
			r.stderr = warning
			f.on(key, r)
		}
	}
	out, err := runImage(f, nil)
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if strings.Contains(out, "secretwarningtext") {
		t.Errorf("stderr printed:\n%s", out)
	}
}

// Names and IDs from the API are printed only when they have a known shape.
func TestControllerImageDoesNotPrintFreeFormValues(t *testing.T) {
	f := healthy()
	secret := "tok.opaque.bearer.9f8e7d"
	f.on("kubectl -n sandtrap-system get pods -l app.kubernetes.io/name=sandtrap-controller -o json",
		reply{data: pods(pod(secret, repo+":"+secret, "Running", secret))})
	out, _ := runImage(f, nil)
	if strings.Contains(out, "opaque") {
		t.Errorf("API string printed:\n%s", out)
	}
}

func TestControllerImageUsesSudoWhenNotRoot(t *testing.T) {
	f := newFake()
	// Only the sudo form exists, so a missing prefix would fail.
	for k, v := range healthy().replies {
		if strings.HasPrefix(k, "k3s ") {
			k = "sudo " + k
		}
		f.replies[k] = v
	}
	out, err := runImage(f, func(o *ControllerImageOptions) { o.EUID = 1000 })
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

// A permitted prefix does not make a name safe: no part of a pod name prints.
func TestControllerImagePrintsNoPodNames(t *testing.T) {
	f := healthy()
	f.on(podsKey, reply{data: pods(
		pod("sandtrap-controller-opaquevalue", ref, "Running", cfgNew),
		pod("sandtrap-controller-opaquevalue2", repo+":0.1.0", "Running", cfgOld),
	)})
	out, _ := runImage(f, nil)
	if strings.Contains(out, "opaquevalue") {
		t.Errorf("API string printed:\n%s", out)
	}
	for _, want := range []string{"pod#1 runs image", "pod#2 does not reference"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// Seen on the K3s node on 2026-12-13: the pod reports one repository digest, a
// different one was pushed, and the node lists both against one local image.
func twoDigestNode(repoDigests ...string) *fake {
	reported := repo + "@sha256:" + strings.Repeat("7", 64)
	f := healthy()
	f.on(podsKey, reply{data: pods(pod("sandtrap-controller-aaa", ref, "Running", reported))})
	node := reply{data: image(cfgNew, append([]string{reported}, repoDigests...)...)}
	f.on(crictlKey(ref), node)
	f.on(crictlKey(reported), node)
	return f
}

func TestControllerImagePassesWhenTheNodeListsBothDigests(t *testing.T) {
	out, err := runImage(twoDigestNode(repo+"@"+digest), nil)
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

func TestControllerImageFailsWithoutThePushedDigestForTheRepository(t *testing.T) {
	for name, others := range map[string][]string{
		"absent":                   nil,
		"under another repository": {"ghcr.io/sandtrapio/something-else@" + digest},
		"repository is a suffix":   {"mirror.example/" + repo + "@" + digest},
	} {
		out, err := runImage(twoDigestNode(others...), nil)
		if !errors.Is(err, ErrGateFailed) || strings.Contains(out, "PASS") {
			t.Errorf("%s: err = %v\n%s", name, err, out)
		}
	}
}

// A crash-looping container keeps its imageID but runs nothing.
func TestControllerImageRequiresARunningControllerContainer(t *testing.T) {
	for _, state := range []string{`{"waiting":{"reason":"CrashLoopBackOff"}}`, `{"terminated":{"exitCode":1}}`, `{}`} {
		f := healthy()
		p := strings.Replace(pod("sandtrap-controller-aaa", ref, "Running", cfgNew), `"state":{"running":{}}`, `"state":`+state, 1)
		f.on(podsKey, reply{data: pods(p)})
		out, err := runImage(f, nil)
		if !errors.Is(err, ErrGateFailed) || strings.Contains(out, "PASS") {
			t.Errorf("state %s passed: err = %v\n%s", state, err, out)
		}
	}
}

// An evicted or completed pod of an earlier ReplicaSet stays listed for a long
// time. It runs nothing, so it says nothing about the running pods.
func TestControllerImageIgnoresFinishedPods(t *testing.T) {
	for _, phase := range []string{"Failed", "Succeeded"} {
		f := healthy()
		f.on(podsKey, reply{data: pods(
			pod("sandtrap-controller-aaa", ref, "Running", cfgNew),
			pod("sandtrap-controller-old", repo+":0.1.0", phase, ""),
		)})
		if out, err := runImage(f, nil); err != nil {
			t.Errorf("%s: err = %v\n%s", phase, err, out)
		}
	}
}

// Only a finished pod may be ignored. Any other phase, known or not, could hide
// a stale controller beside a good one.
func TestControllerImageCountsEveryUnfinishedPod(t *testing.T) {
	for _, phase := range []string{"Unknown", "", "Pending", "failed", "SomethingNew"} {
		f := healthy()
		f.on(podsKey, reply{data: pods(
			pod("sandtrap-controller-aaa", ref, "Running", cfgNew),
			pod("sandtrap-controller-bbb", ref, phase, cfgOld),
		)})
		f.on(crictlKey(cfgOld), reply{data: image(cfgOld)})
		out, err := runImage(f, nil)
		if !errors.Is(err, ErrGateFailed) || strings.Contains(out, "PASS") {
			t.Errorf("phase %q passed: err = %v\n%s", phase, err, out)
		}
		if phase == "SomethingNew" && strings.Contains(out, phase) {
			t.Errorf("phase string printed:\n%s", out)
		}
	}
}

// An image ID from the runtime prints only when it is exactly sha256:<64 hex>.
// Anything else is withheld, whether it is the tag's ID or a pod's.
func TestControllerImagePrintsOnlyShapeCheckedImageIDs(t *testing.T) {
	for _, id := range []string{
		"opaquesentinel",
		"sha256:opaquesentinel",
		cfgOld + "opaquesentinel",
		"opaquesentinel" + cfgOld,
		cfgOld + "\nopaquesentinel",
		cfgOld + "\n",
		"sha256:" + strings.Repeat("F", 64),
		"sha256:" + strings.Repeat("3", 63),
	} {
		for _, key := range []string{crictlKey(ref), crictlKey(repo + "@" + digest)} {
			f := healthy()
			f.on(key, reply{data: image(id, repo+"@"+digest)})
			out, err := runImage(f, nil)
			if !errors.Is(err, ErrGateFailed) || strings.Contains(out, "PASS") {
				t.Errorf("id %q passed: err = %v\n%s", id, err, out)
			}
			for _, leak := range []string{"opaquesentinel", strings.Repeat("F", 64), strings.Repeat("3", 63)} {
				if strings.Contains(out, leak) {
					t.Errorf("malformed id %q printed:\n%s", id, out)
				}
			}
		}
	}
}
