package telemetrysmoke

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/sandtrap/platform/internal/ops/opexec"
)

// KubectlForwarder reaches the fixture Service with kubectl port-forward. It
// starts the process, waits until the fixture answers /readyz, and stops the
// process in the returned stop function.
type KubectlForwarder struct {
	Runner opexec.Runner
	HTTP   *http.Client
	// FreePort picks a local port. Defaults to asking the kernel.
	FreePort func() (int, error)
	// ReadyTimeout and ReadyInterval bound the readiness wait.
	ReadyTimeout  time.Duration
	ReadyInterval time.Duration
}

// Forward implements Forwarder.
func (f *KubectlForwarder) Forward(ctx context.Context, namespace string) (string, func(), error) {
	freePort := f.FreePort
	if freePort == nil {
		freePort = kernelFreePort
	}
	readyTimeout, interval := f.ReadyTimeout, f.ReadyInterval
	if readyTimeout <= 0 {
		readyTimeout = 30 * time.Second
	}
	if interval <= 0 {
		interval = 250 * time.Millisecond
	}
	httpClient := f.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 5 * time.Second}
	}
	port, err := freePort()
	if err != nil {
		return "", nil, fmt.Errorf("no free local port")
	}

	procCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- f.Runner.Run(procCtx, opexec.Spec{
			Name: "kubectl",
			Args: []string{
				"-n", namespace, "port-forward", "--address", "127.0.0.1",
				"service/" + fixtureName, strconv.Itoa(port) + ":" + strconv.Itoa(fixtureServicePort),
			},
			Stdout: io.Discard,
			Stderr: io.Discard,
		})
	}()
	stop := func() {
		cancel()
		select {
		case err := <-done:
			_ = err // the process was cancelled; its exit error carries no information
		case <-time.After(5 * time.Second):
		}
	}

	base := "http://127.0.0.1:" + strconv.Itoa(port)
	deadline := time.Now().Add(readyTimeout)
	for {
		if ready(procCtx, httpClient, base+"/readyz") {
			return base, stop, nil
		}
		select {
		case err := <-done:
			_ = err // reported below without the process output
			cancel()
			return "", nil, fmt.Errorf("kubectl port-forward stopped before the fixture was reachable")
		case <-ctx.Done():
			stop()
			return "", nil, ctx.Err()
		case <-time.After(interval):
		}
		if time.Now().After(deadline) {
			stop()
			return "", nil, fmt.Errorf("fixture was not reachable through port-forward within %s", readyTimeout)
		}
	}
}

func ready(ctx context.Context, client *http.Client, url string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode == http.StatusOK
}

func kernelFreePort() (int, error) {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().(*net.TCPAddr).Port, nil
}
