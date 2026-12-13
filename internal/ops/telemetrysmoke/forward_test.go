package telemetrysmoke

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func serverPort(t *testing.T, server *httptest.Server) int {
	t.Helper()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(port)
	return n
}

func TestKubectlForwarderStartsWaitsAndStops(t *testing.T) {
	var ready int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			http.NotFound(w, r)
			return
		}
		ready++
		if ready < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
	}))
	defer server.Close()
	started := make(chan struct{})
	runner := &scriptedRunner{runStarted: started}
	fwd := &KubectlForwarder{
		Runner:        runner,
		FreePort:      func() (int, error) { return serverPort(t, server), nil },
		ReadyTimeout:  2 * time.Second,
		ReadyInterval: 5 * time.Millisecond,
	}
	base, stop, err := fwd.Forward(context.Background(), "ns-1")
	if err != nil {
		t.Fatalf("Forward() = %v", err)
	}
	<-started
	if base != "http://127.0.0.1:"+strconv.Itoa(serverPort(t, server)) {
		t.Errorf("base = %q", base)
	}
	stop()
	want := "kubectl -n ns-1 port-forward --address 127.0.0.1 service/sandtrap-http-fixture " + strconv.Itoa(serverPort(t, server)) + ":80"
	if got := strings.Join(runner.commands[0], " "); got != want {
		t.Errorf("command = %q, want %q", got, want)
	}
}

func TestKubectlForwarderFailures(t *testing.T) {
	t.Run("no port", func(t *testing.T) {
		fwd := &KubectlForwarder{Runner: &scriptedRunner{}, FreePort: func() (int, error) { return 0, errors.New("x") }}
		if _, _, err := fwd.Forward(context.Background(), "ns"); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("process exits", func(t *testing.T) {
		fwd := &KubectlForwarder{
			Runner:        &scriptedRunner{runReturnNow: true, runErr: errors.New("denied")},
			FreePort:      func() (int, error) { return 1, nil },
			ReadyTimeout:  time.Second,
			ReadyInterval: 5 * time.Millisecond,
		}
		_, _, err := fwd.Forward(context.Background(), "ns")
		if err == nil || !strings.Contains(err.Error(), "stopped before") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("never ready", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()
		fwd := &KubectlForwarder{
			Runner:        &scriptedRunner{},
			FreePort:      func() (int, error) { return serverPort(t, server), nil },
			ReadyTimeout:  30 * time.Millisecond,
			ReadyInterval: 5 * time.Millisecond,
		}
		_, _, err := fwd.Forward(context.Background(), "ns")
		if err == nil || !strings.Contains(err.Error(), "not reachable") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("context cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		fwd := &KubectlForwarder{
			Runner:        &scriptedRunner{},
			FreePort:      func() (int, error) { return 1, nil },
			ReadyTimeout:  time.Second,
			ReadyInterval: time.Second,
		}
		if _, _, err := fwd.Forward(ctx, "ns"); err == nil {
			t.Fatal("expected error")
		}
	})
}

func TestKernelFreePort(t *testing.T) {
	port, err := kernelFreePort()
	if err != nil || port <= 0 {
		t.Fatalf("port = %d, err = %v", port, err)
	}
}

func TestReadyRejectsBadURL(t *testing.T) {
	if ready(context.Background(), http.DefaultClient, "http://bad host/") {
		t.Fatal("ready() = true")
	}
}
