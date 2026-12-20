// Package gate holds the runbook's cutover gates as tested code. Each gate
// fails closed: a command that exits non-zero, a missing value or a mismatch is
// a failure, and nothing from a command is printed except values this package
// validated itself.
package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

var (
	// digestRE is the form of a manifest digest and of an image ID.
	digestRE  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	dnsNameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	// podImageIDRE is what a pod may report as the running image: a bare image
	// ID or a repository digest. A tag is mutable and proves nothing.
	podImageIDRE = regexp.MustCompile(`^([a-z0-9][a-z0-9._/-]*@)?sha256:[0-9a-f]{64}$`)
	repoRefRE    = regexp.MustCompile(`^[A-Za-z0-9./_-]+$`)
	tagValueRE   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
)

// bound splits a wall-clock budget so that the whole gate returns inside it.
// Commands are killed at the returned context's deadline. drain is how long a
// command's pipes may then stay open (a credential helper can hold them), and a
// little is left over for process start-up and reaping.
func bound(ctx context.Context, budget time.Duration) (run context.Context, cancel context.CancelFunc, drain time.Duration) {
	drain = min(budget/4, maxDrain)
	spare := min(budget/10, maxSpare)
	run, cancel = context.WithTimeout(ctx, budget-drain-spare)
	return run, cancel, drain
}

const (
	maxDrain = 500 * time.Millisecond
	maxSpare = 200 * time.Millisecond
)

// maxOutput bounds one command's reply, and with it the time spent parsing. The
// gates' objects are a few kilobytes on this single-node platform.
const maxOutput = 4 << 20

var errTooLarge = errors.New("output too large")

// capped keeps at most maxOutput bytes. It has no ReadFrom, so every byte goes
// through Write.
type capped struct {
	buf  bytes.Buffer
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > maxOutput {
		c.over = true
		return 0, errTooLarge
	}
	return c.buf.Write(p)
}

// output runs a command and returns its stdout only: kubectl and crictl write
// warnings to stderr beside good JSON. Stderr goes to the null device, so
// nothing from it is held open or printed. Nothing starts after the deadline,
// and an answer that arrives after it is not accepted.
func output(ctx context.Context, r opexec.Runner, drain time.Duration, name string, args []string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var stdout capped
	err := r.Run(ctx, opexec.Spec{Name: name, Args: args, Stdout: &stdout, WaitDelay: drain})
	switch {
	case stdout.over:
		return nil, errTooLarge
	case ctx.Err() != nil:
		return nil, ctx.Err()
	}
	return stdout.buf.Bytes(), err
}

// describe says what kind of failure err is, without printing command text.
func describe(err error) string {
	var ee *exec.ExitError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, errTooLarge):
		return "output too large"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, exec.ErrWaitDelay):
		return "output incomplete"
	case errors.As(err, &ee) && ee.ExitCode() > 0:
		return fmt.Sprintf("exit status %d", ee.ExitCode())
	}
	return "failed"
}

// ControllerImageOptions configures ControllerImage.
type ControllerImageOptions struct {
	Runner opexec.Runner
	// EUID selects a sudo prefix for crictl when it is not 0.
	EUID       int
	Namespace  string
	Repository string
	Tag        string
	// Digest is the digest `image publish` reported for the push.
	Digest string
	// Timeout is a wall-clock bound on the whole gate. Zero means 1m.
	Timeout time.Duration
	Stdout  io.Writer
}

// ErrGateFailed is returned when a gate does not pass. Each reason has been
// printed on its own line.
var ErrGateFailed = errors.New("gate failed")

// controllerContainer is the name of the controller's container in its chart.
// Sidecars are never read, whatever order the API lists them in.
const controllerContainer = "controller"

type container struct {
	Name  string `json:"name"`
	Image string `json:"image"`
}

type containerStatus struct {
	Name    string `json:"name"`
	ImageID string `json:"imageID"`
	State   struct {
		Running *struct{} `json:"running"`
	} `json:"state"`
}

type deployment struct {
	Spec struct {
		Template struct {
			Spec struct {
				Containers []container `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

type podItems struct {
	Items []struct {
		Metadata struct {
			Name              string `json:"name"`
			DeletionTimestamp string `json:"deletionTimestamp"`
		} `json:"metadata"`
		Spec struct {
			Containers []container `json:"containers"`
		} `json:"spec"`
		Status struct {
			Phase             string            `json:"phase"`
			ContainerStatuses []containerStatus `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

// only returns the one item called controllerContainer. None, or more than one,
// is not an answer.
func only[T any](items []T, name func(T) string) (T, bool) {
	var found T
	n := 0
	for _, item := range items {
		if name(item) == controllerContainer {
			found, n = item, n+1
		}
	}
	return found, n == 1
}

func containerName(c container) string    { return c.Name }
func statusName(s containerStatus) string { return s.Name }

func usesImage(containers []container, ref string) bool {
	c, ok := only(containers, containerName)
	return ok && c.Image == ref
}

type crictlImage struct {
	Status *struct {
		ID          string   `json:"id"`
		RepoDigests []string `json:"repoDigests"`
	} `json:"status"`
}

// ControllerImage proves that the running controller pods use the pushed
// image. It passes when the Deployment and every pod reference the tag, and the
// controller container's imageID (a repo digest or an image ID) of every running
// pod resolves in the node's runtime to the tag's image, whose repo digests
// include <repository>@<pushed digest>. The imageID itself need not be the
// pushed digest.
func ControllerImage(ctx context.Context, o ControllerImageOptions) error {
	out := o.Stdout
	if out == nil {
		out = io.Discard
	}
	if o.Timeout <= 0 {
		o.Timeout = time.Minute
	}
	ctx, cancel, drain := bound(ctx, o.Timeout)
	defer cancel()
	r := newReport(out)
	err := within(o.Timeout, r, func() error { return controllerImage(ctx, o, drain, r) },
		func(out io.Writer, _ error) error {
			return invalid(out, "the time limit passed before the check finished")
		})
	if errors.Is(err, ErrNotWritten) {
		return fmt.Errorf("%w: %w", ErrGateFailed, err)
	}
	return err
}

// controllerImage is the work of ControllerImage.
func controllerImage(ctx context.Context, o ControllerImageOptions, drain time.Duration, out *report) error {
	var failures []string
	fail := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		failures = append(failures, msg)
		fmt.Fprintf(out, "FAIL: %s\n", msg)
	}
	if !digestRE.MatchString(o.Digest) {
		return invalid(out, "the expected digest must be sha256:<64 lowercase hex characters>")
	}
	if !tagValueRE.MatchString(o.Tag) || !repoRefRE.MatchString(o.Repository) {
		return invalid(out, "the repository or tag is not valid")
	}
	ref := o.Repository + ":" + o.Tag

	prefix, err := opexec.PrivilegedPrefix(o.Runner, o.EUID)
	if err != nil {
		return invalid(out, "crictl needs root or sudo")
	}
	crictl := func(image string) (id string, digests []string, err error) {
		cmd, args := opexec.Prefixed(prefix, "k3s", "crictl", "inspecti", "-o", "json", image)
		data, runErr := output(ctx, o.Runner, drain, cmd, args)
		if runErr != nil {
			return "", nil, fmt.Errorf("crictl inspecti %s", describe(runErr))
		}
		var img crictlImage
		if json.Unmarshal(data, &img) != nil || img.Status == nil {
			return "", nil, errors.New("crictl inspecti returned no image status")
		}
		if !digestRE.MatchString(img.Status.ID) {
			return "", nil, errors.New("crictl inspecti returned a missing or malformed image id")
		}
		return img.Status.ID, img.Status.RepoDigests, nil
	}

	// a. The Deployment references the tag.
	var dep deployment
	if err := getJSON(ctx, o, drain, &dep, "deployment", "sandtrap-controller"); err != nil {
		fail("deployment: %v", err)
	} else if !usesImage(dep.Spec.Template.Spec.Containers, ref) {
		fail("deployment sandtrap-controller does not reference the expected tag %s", o.Tag)
	} else {
		fmt.Fprintf(out, "deployment references %s\n", ref)
	}

	// The tag's image on the node.
	wantID, repoDigests, tagErr := crictl(ref)
	if tagErr != nil {
		fail("tag %s on the node: %v", o.Tag, tagErr)
	}
	// The pushed content, named for the expected repository.
	pushed := o.Repository + "@" + o.Digest
	if tagErr == nil {
		if slices.Contains(repoDigests, pushed) {
			fmt.Fprintf(out, "pushed digest %s is among the repo digests of %s\n", o.Digest, ref)
		} else {
			fail("pushed digest %s is not among the repo digests of the tag on the node", o.Digest)
		}
	}

	// b. Every controller pod uses the tag, and every running one resolves to the tag's image.
	var pods podItems
	if err := getJSON(ctx, o, drain, &pods, "pods", "-l", "app.kubernetes.io/name=sandtrap-controller"); err != nil {
		fail("pods: %v", err)
	} else {
		running := 0
		for i, pod := range pods.Items {
			if ctx.Err() != nil {
				fail("the time limit passed before every pod was checked")
				break
			}
			// Pods are never named: no part of an API-supplied name prints.
			pn := fmt.Sprintf("pod#%d", i+1)
			// A finished pod runs nothing, whatever it referenced.
			if pod.Status.Phase == "Failed" || pod.Status.Phase == "Succeeded" {
				continue
			}
			if !usesImage(pod.Spec.Containers, ref) {
				fail("%s does not reference the expected tag %s", pn, o.Tag)
				continue
			}
			if pod.Metadata.DeletionTimestamp != "" {
				fail("%s is still terminating", pn)
				continue
			}
			// Fail closed: a phase that is neither finished nor Running
			// (Pending, Unknown, missing, new) does not say what is running.
			if pod.Status.Phase != "Running" {
				fail("%s is neither Running nor finished, so what it runs is not proven", pn)
				continue
			}
			running++
			status, ok := only(pod.Status.ContainerStatuses, statusName)
			if !ok {
				fail("%s has no single controller container status, so its image ID is unknown", pn)
				continue
			}
			if status.State.Running == nil {
				fail("%s has a controller container that is not running", pn)
				continue
			}
			imageID := strings.TrimPrefix(status.ImageID, "docker-pullable://")
			if imageID == "" || imageID == "null" {
				fail("%s reports no image ID", pn)
				continue
			}
			if !podImageIDRE.MatchString(imageID) {
				fail("%s reports an image ID that is not a digest or an image ID (a tag is mutable and proves nothing)", pn)
				continue
			}
			gotID, gotDigests, err := crictl(imageID)
			switch {
			case err != nil:
				fail("%s image ID does not resolve on the node: %v", pn, err)
			case tagErr != nil:
				// The tag's ID is unknown, so nothing can be compared.
			case gotID != wantID:
				fail("%s runs image %s, not the tag's image %s", pn, gotID, wantID)
			case !slices.Contains(gotDigests, pushed):
				// The pass condition. imageID need not be the pushed digest: a
				// node can list several repo digests for one image.
				fail("%s runs an image whose repo digests do not include the pushed digest", pn)
			default:
				fmt.Fprintf(out, "%s runs image %s, the same as %s\n", pn, gotID, ref)
			}
		}
		if running == 0 {
			fail("no running controller pod was found, so nothing was proven")
		}
	}

	// Reading and parsing count against the limit too.
	if len(failures) == 0 {
		if out.pass(ctx, "PASS: the running controller pods use %s (image %s, digest %s)\n", ref, wantID, o.Digest) {
			return nil
		}
		fail("the time limit passed before the check finished")
	}
	return fmt.Errorf("%w: %d check(s) failed", ErrGateFailed, len(failures))
}

func invalid(out io.Writer, msg string) error {
	fmt.Fprintf(out, "FAIL: %s\n", msg)
	return fmt.Errorf("%w: %s", ErrGateFailed, msg)
}

// getJSON runs `kubectl -n <ns> get <resource...> -o json` and parses it. A
// non-zero exit or incomplete output is an error, whatever was printed.
func getJSON(ctx context.Context, o ControllerImageOptions, drain time.Duration, into any, resource ...string) error {
	args := append([]string{"-n", o.Namespace, "get"}, resource...)
	args = append(args, "-o", "json")
	data, err := output(ctx, o.Runner, drain, "kubectl", args)
	if err != nil {
		return fmt.Errorf("kubectl get %s %s", resource[0], describe(err))
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("kubectl get %s returned unreadable JSON", resource[0])
	}
	return nil
}
