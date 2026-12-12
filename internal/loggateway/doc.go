// Package loggateway holds tests that guard the shape of the SB-164 log ingest
// gateway: infra/values/otel-log-gateway.yaml, its Argo CD Application and the
// tailnet grant in deploy/tailscale. It contains no runtime code.
//
// The static tests always run. The docker test runs the real collector image
// against a fake Loki and runs only when SANDTRAP_LOGGATEWAY_DOCKER=1.
package loggateway
