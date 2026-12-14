package telemetrysmoke

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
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

	recentEvents = 5
	maxTokenLen  = 63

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

// summaries maps a known Kubernetes reason to a fixed, safe sentence. Free-form
// message fields are never printed: they can carry URLs with tokens in the path,
// bearer values and other text this check cannot vet.
var summaries = map[string]string{
	"ImagePullBackOff":           "image pull was denied or the image does not exist",
	"ErrImagePull":               "image pull was denied or the image does not exist",
	"InvalidImageName":           "image name is invalid",
	"ErrImageNeverPull":          "image is not on the node and the pull policy forbids pulling it",
	"CrashLoopBackOff":           "container is crash-looping",
	"OOMKilled":                  "container was killed for exceeding its memory limit",
	"Unhealthy":                  "readiness probe failing",
	"FailedScheduling":           "pod could not be scheduled",
	"CreateContainerConfigError": "container configuration is invalid",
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

type terminated struct {
	Reason   string `json:"reason"`
	ExitCode int    `json:"exitCode"`
}

type containerStatus struct {
	Name         string `json:"name"`
	RestartCount int    `json:"restartCount"`
	State        struct {
		Waiting *struct {
			Reason string `json:"reason"`
		} `json:"waiting"`
		Terminated *terminated `json:"terminated"`
	} `json:"state"`
	LastState struct {
		Terminated *terminated `json:"terminated"`
	} `json:"lastState"`
}

type eventList struct {
	Items []struct {
		Type           string `json:"type"`
		Reason         string `json:"reason"`
		Count          int    `json:"count"`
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

// observation is one container seen in an image pull failure.
type observation struct {
	Pod       string
	Container string
	Reason    string
}

func (c containerStatus) pullFailure() bool {
	return c.State.Waiting != nil && pullFailureReasons[c.State.Waiting.Reason]
}

func (p *podList) allContainers(each func(pod string, phase string, c containerStatus)) {
	for _, pod := range p.Items {
		all := append(append([]containerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...)
		for _, c := range all {
			each(pod.Metadata.Name, pod.Status.Phase, c)
		}
	}
}

// pullObservations returns the containers currently in an image pull failure.
func pullObservations(p *podList) []observation {
	var seen []observation
	p.allContainers(func(pod, _ string, c containerStatus) {
		if c.pullFailure() {
			seen = append(seen, observation{Pod: token(pod), Container: token(c.Name), Reason: token(c.State.Waiting.Reason)})
		}
	})
	return seen
}

// token reduces a value to characters that cannot carry a secret in any useful
// form: letters, digits and . _ - only, and a bounded length. It is applied to
// every API-supplied name or enum-like word before it is printed.
func token(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		}
		if b.Len() >= maxTokenLen {
			break
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

// classify names the kind of a kubectl failure without printing its text.
func classify(output string, err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	text := strings.ToLower(output)
	if err != nil {
		text += " " + strings.ToLower(err.Error())
	}
	switch {
	case strings.Contains(text, "timed out"), strings.Contains(text, "deadline exceeded"):
		return "timeout"
	case strings.Contains(text, "connection refused"):
		return "connection refused"
	case strings.Contains(text, "forbidden"), strings.Contains(text, "unauthorized"):
		return "forbidden"
	case strings.Contains(text, "notfound"), strings.Contains(text, "not found"):
		return "not found"
	}
	return "other"
}

// getJSON runs `kubectl get <resource> -o json` and parses it. The error never
// carries kubectl's text, only its class.
func getJSON(ctx context.Context, opts Options, timeout time.Duration, namespace, resource string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := opts.Runner.Output(ctx, "kubectl", []string{"-n", namespace, "get", resource, "-o", "json"})
	if err != nil {
		return fmt.Errorf("kubectl get %s failed (%s)", resource, classify(string(data), err))
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("kubectl get %s returned unreadable JSON", resource)
	}
	return nil
}

// waitRollout waits for the fixture Deployment to roll out. While it waits it
// polls the pods, and it stops early when an image pull failure persists. On
// failure it returns a *rolloutError that carries diagnostics.
//
// The decision is deterministic: the result of kubectl rollout status wins
// whenever it finished before the deadline. After any wake-up the watcher is
// checked first, and an in-flight pod poll is cancelled when it finishes.
func waitRollout(ctx context.Context, opts Options, namespace string) error {
	seconds := int(opts.Timeout.Round(time.Second) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	// kubectl enforces --timeout itself. waitCtx is our own deadline, so the
	// wait does not depend on kubectl's clock.
	waitCtx, cancelWait := context.WithTimeout(ctx, opts.Timeout)
	defer cancelWait()
	watchCtx, cancelWatch := context.WithTimeout(ctx, opts.Timeout+10*time.Second)
	defer cancelWatch()

	var out []byte
	var watchErr error
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		out, watchErr = opts.Runner.Output(watchCtx, "kubectl", []string{
			"-n", namespace, "rollout", "status", "deployment/" + fixtureName,
			fmt.Sprintf("--timeout=%ds", seconds),
		})
	}()
	isFinished := func() bool {
		select {
		case <-finished:
			return true
		default:
			return false
		}
	}
	// stop cancels the watcher and joins it. The runner bounds the join.
	stop := func() {
		cancelWatch()
		<-finished
	}

	var trigger []observation // from the polls that triggered an early stop
	consecutive := 0
	for {
		// The watcher's result comes first, whatever else woke us.
		if isFinished() {
			if watchErr == nil {
				return nil
			}
			class := classify(string(out), watchErr)
			return failedRollout(ctx, opts, namespace, rolloutFacts{
				timeout:   class == "timeout", // kubectl's own --timeout expired
				pullEarly: consecutive >= pullFailureThreshold,
				watcher:   "rollout status failed on its own (" + class + ")",
				seen:      trigger,
			})
		}
		select {
		case <-finished:
			continue
		case <-waitCtx.Done():
			stop()
			if watchErr == nil {
				return nil
			}
			return failedRollout(ctx, opts, namespace, rolloutFacts{
				timeout: true,
				watcher: "rollout status ended (" + classify(string(out), watchErr) + ")",
				seen:    trigger,
			})
		case <-time.After(opts.PollInterval):
		}

		// An in-flight poll ends when the watcher finishes or the wait expires.
		pollCtx, cancelPoll := context.WithCancel(waitCtx)
		go func() {
			select {
			case <-finished:
				cancelPoll()
			case <-pollCtx.Done():
			}
		}()
		var pods podList
		err := getJSON(pollCtx, opts, podPollTimeout, namespace, "pods", &pods)
		cancelPoll()
		if isFinished() || waitCtx.Err() != nil {
			continue // decided at the top of the loop, or by the deadline case
		}
		if err != nil {
			consecutive = 0
			trigger = nil
			continue
		}
		if seen := pullObservations(&pods); len(seen) > 0 {
			consecutive++
			trigger = seen
		} else {
			consecutive = 0
			trigger = nil
		}
		if consecutive < pullFailureThreshold {
			continue
		}
		if isFinished() { // finished while we parsed: the top of the loop decides
			continue
		}
		stop()
		if watchErr == nil {
			return nil // it became ready while we were stopping it
		}
		// The watcher had not finished when we stopped it, so its error is ours.
		return failedRollout(ctx, opts, namespace, rolloutFacts{
			pullEarly: true,
			watcher:   "rollout status was cancelled by the smoke check",
			seen:      trigger,
		})
	}
}

// rolloutFacts is what is known when the wait fails.
type rolloutFacts struct {
	timeout   bool // our deadline expired
	pullEarly bool // we stopped on persistent image pull failures
	watcher   string
	// seen is the image pull failure observed on the polls before the failure.
	// It is kept, because the later snapshot can be empty or unavailable.
	seen []observation
}

func failedRollout(ctx context.Context, opts Options, namespace string, f rolloutFacts) error {
	msg := "fixture deployment did not become ready"
	switch {
	case f.pullEarly:
		msg += ": image pull failure (stopped waiting early)"
	case f.timeout:
		msg += fmt.Sprintf(" within %s", opts.Timeout)
	default:
		msg += ": rollout status failed"
	}
	e := &rolloutError{msg: msg}
	e.Diagnostics = append(e.Diagnostics, f.watcher)
	e.Diagnostics = append(e.Diagnostics, fixtureDiagnostics(ctx, opts, namespace, f.seen)...)
	return e
}

// fixtureDiagnostics explains why the fixture is not ready, from structured
// fields only. It never fails the caller: when it cannot gather something it
// says so.
func fixtureDiagnostics(ctx context.Context, opts Options, namespace string, seen []observation) []string {
	ctx, cancel := context.WithTimeout(ctx, diagnosticsTimeout)
	defer cancel()
	var lines []string
	reasons := map[string]bool{}
	pullFailure := len(seen) > 0

	if len(seen) > 0 {
		lines = append(lines, "image pull failure observed while waiting (kept from the polls, not from the later snapshot):")
		for _, o := range seen {
			lines = append(lines, fmt.Sprintf("  pod %s container %s: waiting reason=%s", o.Pod, o.Container, o.Reason))
			reasons[o.Reason] = true
		}
	}

	var pods podList
	if err := getJSON(ctx, opts, diagnosticsTimeout, namespace, "pods", &pods); err != nil {
		lines = append(lines, "later pod snapshot unavailable: "+err.Error())
	} else if len(pods.Items) == 0 {
		lines = append(lines, "later pod snapshot: no pods in namespace "+token(namespace))
	}
	for _, pod := range pods.Items {
		lines = append(lines, fmt.Sprintf("pod %s: phase=%s", token(pod.Metadata.Name), token(pod.Status.Phase)))
	}
	pods.allContainers(func(pod, _ string, c containerStatus) {
		line := fmt.Sprintf("  pod %s container %s: restarts=%d", token(pod), token(c.Name), c.RestartCount)
		switch {
		case c.State.Waiting != nil:
			line += " waiting reason=" + token(c.State.Waiting.Reason)
			reasons[c.State.Waiting.Reason] = true
		case c.State.Terminated != nil:
			line += fmt.Sprintf(" terminated reason=%s exit=%d", token(c.State.Terminated.Reason), c.State.Terminated.ExitCode)
			reasons[c.State.Terminated.Reason] = true
		}
		if t := c.LastState.Terminated; t != nil {
			line += fmt.Sprintf(" last terminated reason=%s exit=%d", token(t.Reason), t.ExitCode)
			reasons[t.Reason] = true
		}
		lines = append(lines, line)
		if c.pullFailure() {
			pullFailure = true
		}
	})

	var events eventList
	if err := getJSON(ctx, opts, diagnosticsTimeout, namespace, "events", &events); err != nil {
		lines = append(lines, "events unavailable: "+err.Error())
	} else {
		evLines, evReasons := recentEventLines(&events)
		lines = append(lines, evLines...)
		for r := range evReasons {
			reasons[r] = true
		}
	}

	lines = append(lines, summaryLines(reasons, namespace)...)
	if pullFailure {
		lines = append(lines, "hint: the node cannot pull the fixture image; "+fixturePrepareHint)
	}
	return lines
}

// summaryLines turns recognised reasons into fixed sentences. When none is
// recognised it points at kubectl instead of guessing.
func summaryLines(reasons map[string]bool, namespace string) []string {
	var found []string
	seen := map[string]bool{}
	var keys []string
	for r := range reasons {
		keys = append(keys, r)
	}
	sort.Strings(keys)
	for _, r := range keys {
		if s, ok := summaries[r]; ok && !seen[s] {
			seen[s] = true
			found = append(found, "summary: "+s)
		}
	}
	if len(found) == 0 {
		found = append(found, "summary: cause not recognised; see `kubectl -n "+token(namespace)+" describe pods`")
	}
	return found
}

// recentEventLines prints the latest events by structured fields only. The
// event message is never printed.
func recentEventLines(events *eventList) ([]string, map[string]bool) {
	items := events.Items
	reasons := map[string]bool{}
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
		return []string{"no events in namespace"}, reasons
	}
	lines := []string{fmt.Sprintf("last %d events (type reason object count):", len(order))}
	for _, i := range order {
		e := items[i]
		count := e.Count
		if count < 1 {
			count = 1
		}
		lines = append(lines, fmt.Sprintf("  %s %s %s/%s x%d", token(e.Type), token(e.Reason),
			token(e.InvolvedObject.Kind), token(e.InvolvedObject.Name), count))
		reasons[e.Reason] = true
	}
	return lines, reasons
}

// rolloutDiagnostics returns the diagnostics carried by err, if any.
func rolloutDiagnostics(err error) []string {
	var re *rolloutError
	if errors.As(err, &re) {
		return re.Diagnostics
	}
	return nil
}
