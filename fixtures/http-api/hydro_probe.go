package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const hydroHealthURL = "https://hydro-image-analyzer-production.up.railway.app/healthz"

type hydroProbeResult struct {
	CheckedAt  time.Time `json:"checked_at"`
	Target     string    `json:"target"`
	HTTPStatus int       `json:"http_status,omitempty"`
	Healthy    bool      `json:"healthy"`
}

func runHydroHealthProbe(ctx context.Context, args []string, output io.Writer) error {
	flags := flag.NewFlagSet("probe-hydro-health", flag.ContinueOnError)
	proxy := flags.String("proxy", "", "approved HTTP CONNECT proxy URL")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("probe-hydro-health accepts only --proxy")
	}
	client, err := newHydroProbeClient(*proxy)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()

	status, probeErr := checkHydroHealth(ctx, client)
	result := hydroProbeResult{
		CheckedAt:  time.Now().UTC(),
		Target:     hydroHealthURL,
		HTTPStatus: status,
		Healthy:    probeErr == nil,
	}
	return errors.Join(probeErr, json.NewEncoder(output).Encode(result))
}

func newHydroProbeClient(address string) (*http.Client, error) {
	proxy, err := url.Parse(address)
	if err != nil || proxy.Scheme != "http" || proxy.Hostname() == "" || proxy.Port() == "" ||
		proxy.User != nil || proxy.RawQuery != "" || proxy.ForceQuery || proxy.Fragment != "" ||
		(proxy.Path != "" && proxy.Path != "/") {
		return nil, errors.New("--proxy requires an http://host:port URL without credentials, a path, or query parameters")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(proxy)
	return &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func checkHydroHealth(ctx context.Context, client *http.Client) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, hydroHealthURL, nil)
	if err != nil {
		return 0, err
	}
	response, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return response.StatusCode, fmt.Errorf("Hydro health returned HTTP %d", response.StatusCode)
	}
	var health struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&health); err != nil || health.Status != "ok" {
		return response.StatusCode, errors.New("Hydro health response did not report status ok")
	}
	return response.StatusCode, nil
}
