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
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

var (
	imageIDRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	digestRE  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	dnsNameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	// podImageIDRE is what a pod may report as the running image: a bare image
	// ID or a repository digest. A tag is mutable and proves nothing.
	podImageIDRE = regexp.MustCompile(`^([a-z0-9][a-z0-9._/-]*@)?sha256:[0-9a-f]{64}$`)
	repoRefRE    = regexp.MustCompile(`^[A-Za-z0-9./_-]+$`)
	tagValueRE   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
)

// output runs a command and returns its stdout only: kubectl and crictl write
// warnings to stderr beside good JSON. Stderr is discarded, never printed.
func output(ctx context.Context, r opexec.Runner, name string, args []string) ([]byte, error) {
	var stdout bytes.Buffer
	err := r.Run(ctx, opexec.Spec{Name: name, Args: args, Stdout: &stdout})
	return stdout.Bytes(), err
}

// describe says what kind of failure err is, without printing command text.
func describe(err error) string {
	var ee *exec.ExitError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, exec.ErrWaitDelay):
		return "output incomplete"
	case errors.As(err, &ee) && ee.ExitCode() > 0:
		return fmt.Sprintf("exit status %d", ee.ExitCode())
	}
	return "failed"
}

// name returns n when it is a DNS-1123 name that starts with prefix, else
// "<name>", so an API-supplied string cannot print.
func name(n, prefix string) string {
	if len(n) <= 253 && strings.HasPrefix(n, prefix) && dnsNameRE.MatchString(n) {
		return n
	}
	return "<name>"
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
	Digest  string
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
// image. It checks that the Deployment and every pod reference the tag, that
// each running pod's imageID (a repo digest or a config digest) resolves in the
// node's runtime to the same image ID as the tag, and that the pushed digest
// is an exact entry among the tag's repo digests.
func ControllerImage(ctx context.Context, o ControllerImageOptions) error {
	out := o.Stdout
	if out == nil {
		out = io.Discard
	}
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
	if o.Timeout <= 0 {
		o.Timeout = time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	ref := o.Repository + ":" + o.Tag

	prefix, err := opexec.PrivilegedPrefix(o.Runner, o.EUID)
	if err != nil {
		return invalid(out, "crictl needs root or sudo")
	}
	crictl := func(image string) (id string, digests []string, err error) {
		cmd, args := opexec.Prefixed(prefix, "k3s", "crictl", "inspecti", "-o", "json", image)
		data, runErr := output(ctx, o.Runner, cmd, args)
		if runErr != nil {
			return "", nil, fmt.Errorf("crictl inspecti %s", describe(runErr))
		}
		var img crictlImage
		if json.Unmarshal(data, &img) != nil || img.Status == nil {
			return "", nil, errors.New("crictl inspecti returned no image status")
		}
		if !imageIDRE.MatchString(img.Status.ID) {
			return "", nil, errors.New("crictl inspecti returned a missing or malformed image id")
		}
		return img.Status.ID, img.Status.RepoDigests, nil
	}

	// a. The Deployment references the tag.
	var dep deployment
	if err := getJSON(ctx, o, &dep, "deployment", "sandtrap-controller"); err != nil {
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
	if tagErr == nil {
		found := false
		for _, d := range repoDigests {
			if i := strings.LastIndex(d, "@"); i >= 0 && d[i+1:] == o.Digest {
				found = true
			}
		}
		if found {
			fmt.Fprintf(out, "pushed digest %s is among the repo digests of %s\n", o.Digest, ref)
		} else {
			fail("pushed digest %s is not among the repo digests of the tag on the node", o.Digest)
		}
	}

	// b. Every controller pod uses the tag, and every running one resolves to the tag's image.
	var pods podItems
	if err := getJSON(ctx, o, &pods, "pods", "-l", "app.kubernetes.io/name=sandtrap-controller"); err != nil {
		fail("pods: %v", err)
	} else {
		running := 0
		for _, pod := range pods.Items {
			pn := name(pod.Metadata.Name, "sandtrap-controller-")
			if !usesImage(pod.Spec.Containers, ref) {
				fail("pod %s does not reference the expected tag %s", pn, o.Tag)
				continue
			}
			if pod.Metadata.DeletionTimestamp != "" {
				fail("pod %s is still terminating", pn)
				continue
			}
			if pod.Status.Phase != "Running" {
				continue
			}
			running++
			status, ok := only(pod.Status.ContainerStatuses, statusName)
			if !ok {
				fail("pod %s has no single controller container status, so its image ID is unknown", pn)
				continue
			}
			imageID := strings.TrimPrefix(status.ImageID, "docker-pullable://")
			if imageID == "" || imageID == "null" {
				fail("pod %s reports no image ID", pn)
				continue
			}
			if !podImageIDRE.MatchString(imageID) {
				fail("pod %s reports an image ID that is not a digest or an image ID (a tag is mutable and proves nothing)", pn)
				continue
			}
			gotID, _, err := crictl(imageID)
			switch {
			case err != nil:
				fail("pod %s image ID does not resolve on the node: %v", pn, err)
			case tagErr != nil:
				// The tag's ID is unknown, so nothing can be compared.
			case gotID != wantID:
				fail("pod %s runs image %s, not the tag's image %s", pn, gotID, wantID)
			default:
				fmt.Fprintf(out, "pod %s runs image %s, the same as %s\n", pn, gotID, ref)
			}
		}
		if running == 0 {
			fail("no running controller pod was found, so nothing was proven")
		}
	}

	if len(failures) > 0 {
		return fmt.Errorf("%w: %d check(s) failed", ErrGateFailed, len(failures))
	}
	fmt.Fprintf(out, "PASS: the running controller pods use %s (image %s, digest %s)\n", ref, wantID, o.Digest)
	return nil
}

func invalid(out io.Writer, msg string) error {
	fmt.Fprintf(out, "FAIL: %s\n", msg)
	return fmt.Errorf("%w: %s", ErrGateFailed, msg)
}

// getJSON runs `kubectl -n <ns> get <resource...> -o json` and parses it. A
// non-zero exit or incomplete output is an error, whatever was printed.
func getJSON(ctx context.Context, o ControllerImageOptions, into any, resource ...string) error {
	args := append([]string{"-n", o.Namespace, "get"}, resource...)
	args = append(args, "-o", "json")
	data, err := output(ctx, o.Runner, "kubectl", args)
	if err != nil {
		return fmt.Errorf("kubectl get %s %s", resource[0], describe(err))
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("kubectl get %s returned unreadable JSON", resource[0])
	}
	return nil
}
