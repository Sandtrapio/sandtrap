package telemetrysmoke

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sandtrap/platform/internal/controllerclient"
)

const (
	// pullFailureThreshold is how many consecutive polls must see an image pull
	// failure before the wait stops early. The first ErrImagePull can be
	// transient.
	pullFailureThreshold = 2

	// diagnosticsTimeout bounds the kubectl calls that explain a failure, so a
	// failing run cannot hang on them.
	diagnosticsTimeout = 15 * time.Second
	// podPollTimeout bounds one pod poll while waiting.
	podPollTimeout = 10 * time.Second

	recentEvents  = 5
	maxLineLength = 300

	// fixturePrepareHint names the command that puts the fixture image on the
	// node. Bootstrap does not run it.
	fixturePrepareHint = "run `go run ./cmd/sandtrap-ops fixture prepare` (it builds the fixture image, imports it into K3s and sets its digest on the controller), then run the smoke check again"
)

// pullFailureReasons are the container waiting reasons that mean the image
// cannot be pulled or used. CrashLoopBackOff and the like are not in this set.
var pullFailureReasons = map[string]bool{
	"ImagePullBackOff":  true,
	"ErrImagePull":      true,
	"InvalidImageName":  true,
	"ErrImageNeverPull": true,
}

// rolloutError is the failure of the rollout wait. Diagnostics are extra report
// lines, printed whole rather than squeezed into the one-line setup reason.
type rolloutError struct {
	msg         string
	Diagnostics []string
}

func (e *rolloutError) Error() string { return e.msg }

type podList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Status struct {
			Phase                 string            `json:"phase"`
			InitContainerStatuses []containerStatus `json:"initContainerStatuses"`
			ContainerStatuses     []containerStatus `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

type containerStatus struct {
	Name  string `json:"name"`
	State struct {
		Waiting *struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"waiting"`
	} `json:"state"`
}

type eventList struct {
	Items []struct {
		Type           string `json:"type"`
		Reason         string `json:"reason"`
		Message        string `json:"message"`
		LastTimestamp  string `json:"lastTimestamp"`
		EventTime      string `json:"eventTime"`
		InvolvedObject struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"involvedObject"`
		Metadata struct {
			CreationTimestamp string `json:"creationTimestamp"`
		} `json:"metadata"`
	} `json:"items"`
}

func (c containerStatus) pullFailure() bool {
	return c.State.Waiting != nil && pullFailureReasons[c.State.Waiting.Reason]
}

func getJSON(ctx context.Context, opts Options, timeout time.Duration, namespace, resource string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := opts.Runner.Output(ctx, "kubectl", []string{"-n", namespace, "get", resource, "-o", "json"})
	if err != nil {
		return fmt.Errorf("kubectl get %s: %s", resource, sanitizeShort(string(data), err))
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("kubectl get %s: unreadable JSON", resource)
	}
	return nil
}

// sanitizeShort joins command output and the error into one redacted line.
func sanitizeShort(output string, err error) string {
	text := output
	if strings.TrimSpace(text) == "" {
		text = err.Error()
	}
	return redactLine(text)
}

// redactLine collapses whitespace, strips URL credentials and truncates.
func redactLine(text string) string {
	text = strings.Join(strings.Fields(controllerclient.RedactURLs(text)), " ")
	if len(text) > maxLineLength {
		text = text[:maxLineLength] + "..."
	}
	return text
}

// pullFailing returns the pull failure reasons currently seen, or nil.
func pullFailing(pods *podList) []string {
	var reasons []string
	for _, pod := range pods.Items {
		for _, c := range append(append([]containerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...) {
			if c.pullFailure() {
				reasons = append(reasons, c.State.Waiting.Reason)
			}
		}
	}
	return reasons
}

// waitRollout waits for the fixture Deployment to roll out. While it waits it
// polls the pods, and it stops early when an image pull failure persists. On
// failure it returns a *rolloutError that carries diagnostics.
func waitRollout(ctx context.Context, opts Options, namespace string) error {
	seconds := int(opts.Timeout.Round(time.Second) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	// kubectl enforces --timeout itself. The context is the backstop, and the
	// timer below makes the wait independent of kubectl's clock.
	rolloutCtx, cancel := context.WithTimeout(ctx, opts.Timeout+10*time.Second)
	defer cancel()
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := opts.Runner.Output(rolloutCtx, "kubectl", []string{
			"-n", namespace, "rollout", "status", "deployment/" + fixtureName,
			fmt.Sprintf("--timeout=%ds", seconds),
		})
		done <- result{out, err}
	}()

	deadline := time.NewTimer(opts.Timeout)
	defer deadline.Stop()
	consecutive := 0
	for {
		select {
		case r := <-done:
			if r.err == nil {
				return nil
			}
			return failedRollout(ctx, opts, namespace, false, string(r.out), r.err)
		case <-deadline.C:
			cancel()
			r := <-done
			return failedRollout(ctx, opts, namespace, false, string(r.out), r.err)
		case <-ctx.Done():
			cancel()
			<-done
			return failedRollout(ctx, opts, namespace, false, "", ctx.Err())
		case <-time.After(opts.PollInterval):
		}
		var pods podList
		if err := getJSON(ctx, opts, podPollTimeout, namespace, "pods", &pods); err != nil {
			consecutive = 0
			continue
		}
		if reasons := pullFailing(&pods); len(reasons) > 0 {
			consecutive++
		} else {
			consecutive = 0
		}
		if consecutive >= pullFailureThreshold {
			cancel()
			r := <-done
			if r.err == nil {
				// It became ready while we were stopping it.
				return nil
			}
			return failedRollout(ctx, opts, namespace, true, "", r.err)
		}
	}
}

// failedRollout builds the error for a rollout that did not finish. pullFailure
// is true when we stopped the wait ourselves because of an image pull failure.
func failedRollout(ctx context.Context, opts Options, namespace string, pullFailure bool, rolloutOutput string, cause error) error {
	msg := fmt.Sprintf("fixture deployment did not become ready within %s", opts.Timeout)
	if pullFailure {
		msg = "fixture deployment did not become ready: image pull failure (stopped waiting early)"
	}
	e := &rolloutError{msg: msg}
	detail := rolloutOutput
	if strings.TrimSpace(detail) == "" && cause != nil {
		detail = cause.Error()
	}
	// The output of a rollout we cancelled ourselves says nothing useful.
	if !pullFailure && strings.TrimSpace(detail) != "" {
		e.Diagnostics = append(e.Diagnostics, "kubectl rollout status: "+redactLine(detail))
	}
	e.Diagnostics = append(e.Diagnostics, fixtureDiagnostics(ctx, opts, namespace)...)
	return e
}

// fixtureDiagnostics explains why the fixture is not ready. It never fails the
// caller: when it cannot gather something it says so.
func fixtureDiagnostics(ctx context.Context, opts Options, namespace string) []string {
	ctx, cancel := context.WithTimeout(ctx, diagnosticsTimeout)
	defer cancel()
	var lines []string
	pullFailure := false

	var pods podList
	if err := getJSON(ctx, opts, diagnosticsTimeout, namespace, "pods", &pods); err != nil {
		lines = append(lines, "could not read pod state: "+redactLine(err.Error()))
	} else if len(pods.Items) == 0 {
		lines = append(lines, "no pods found in namespace "+namespace)
	}
	for _, pod := range pods.Items {
		lines = append(lines, fmt.Sprintf("pod %s: phase=%s", redactLine(pod.Metadata.Name), redactLine(pod.Status.Phase)))
		for _, c := range append(append([]containerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...) {
			if c.State.Waiting == nil {
				continue
			}
			w := c.State.Waiting
			line := fmt.Sprintf("  container %s: waiting reason=%s", redactLine(c.Name), redactLine(w.Reason))
			if w.Message != "" {
				line += " message=" + redactLine(w.Message)
			}
			lines = append(lines, line)
			if c.pullFailure() {
				pullFailure = true
			}
		}
	}

	var events eventList
	if err := getJSON(ctx, opts, diagnosticsTimeout, namespace, "events", &events); err != nil {
		lines = append(lines, "could not read events: "+redactLine(err.Error()))
	} else {
		lines = append(lines, recentEventLines(&events)...)
	}

	if pullFailure {
		lines = append(lines, "hint: the node cannot pull the fixture image; "+fixturePrepareHint)
	}
	return lines
}

func recentEventLines(events *eventList) []string {
	items := events.Items
	stamp := func(i int) string {
		e := items[i]
		for _, s := range []string{e.LastTimestamp, e.EventTime, e.Metadata.CreationTimestamp} {
			if s != "" {
				return s
			}
		}
		return ""
	}
	order := make([]int, len(items))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return stamp(order[a]) < stamp(order[b]) })
	if len(order) > recentEvents {
		order = order[len(order)-recentEvents:]
	}
	if len(order) == 0 {
		return []string{"no events in namespace"}
	}
	lines := []string{fmt.Sprintf("last %d events:", len(order))}
	for _, i := range order {
		e := items[i]
		lines = append(lines, fmt.Sprintf("  %s %s %s/%s: %s", redactLine(e.Type), redactLine(e.Reason),
			redactLine(e.InvolvedObject.Kind), redactLine(e.InvolvedObject.Name), redactLine(e.Message)))
	}
	return lines
}

// rolloutDiagnostics returns the diagnostics carried by err, if any.
func rolloutDiagnostics(err error) []string {
	var re *rolloutError
	if errors.As(err, &re) {
		return re.Diagnostics
	}
	return nil
}
