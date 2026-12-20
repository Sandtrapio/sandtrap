package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type hydroRoundTripper func(*http.Request) (*http.Response, error)

func (f hydroRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestHydroProbeChecksHealthResponse(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		wantError  bool
	}{
		{"healthy", `{"status":"ok"}`, http.StatusOK, false},
		{"unavailable", `{"status":"ok"}`, http.StatusServiceUnavailable, true},
		{"unhealthy", `{"status":"down"}`, http.StatusOK, true},
		{"invalid JSON", `unavailable`, http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: hydroRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodGet || req.URL.String() != hydroHealthURL {
					t.Fatalf("unexpected request: %s %s", req.Method, req.URL)
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			status, err := checkHydroHealth(context.Background(), client)
			if status != tc.status || (err != nil) != tc.wantError {
				t.Fatalf("got status %d and error %v", status, err)
			}
		})
	}
}

func TestHydroProbeDoesNotFollowRedirects(t *testing.T) {
	client, err := newHydroProbeClient("http://egress-proxy:3128")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	client.Transport = hydroRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": {"https://example.com/"}},
			Body:       http.NoBody,
		}, nil
	})
	status, err := checkHydroHealth(context.Background(), client)
	if status != http.StatusFound || err == nil || calls != 1 {
		t.Fatalf("got status %d, error %v and %d requests", status, err, calls)
	}
}

func TestHydroProbeUsesExplicitConnectProxy(t *testing.T) {
	requests := make(chan string, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests <- req.Method + " " + req.Host
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()

	client, err := newHydroProbeClient(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	status, err := checkHydroHealth(context.Background(), client)
	if status != 0 || err == nil {
		t.Fatalf("proxy rejection returned status %d and error %v", status, err)
	}
	select {
	case request := <-requests:
		if want := "CONNECT hydro-image-analyzer-production.up.railway.app:443"; request != want {
			t.Fatalf("got %q, want %q", request, want)
		}
	default:
		t.Fatal("probe did not use the configured proxy")
	}
}

func TestHydroProbeRequiresCredentialFreeHTTPProxy(t *testing.T) {
	for _, address := range []string{"", "http://proxy", "https://proxy:3128", "http://user:password@proxy:3128", "http://proxy:3128/other"} {
		if _, err := newHydroProbeClient(address); err == nil {
			t.Errorf("accepted invalid proxy address %q", address)
		}
	}
}
