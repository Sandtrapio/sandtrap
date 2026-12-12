package loggateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type obj = map[string]any

const (
	gatewayPort   = 9318
	lokiPush      = "http://loki-gateway:80/otlp"
	maxBodyBudget = 1 << 20
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	return filepath.Join(filepath.Dir(file), "..", "..")
}

func readFile(t *testing.T, rel ...string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{repoRoot(t)}, rel...)...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func loadYAML(t *testing.T, rel ...string) obj {
	t.Helper()
	var m obj
	if err := yaml.Unmarshal(readFile(t, rel...), &m); err != nil {
		t.Fatalf("%v: %v", rel, err)
	}
	return m
}

func get(v any, path ...string) any {
	for _, p := range path {
		m, ok := v.(obj)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

func list(v any) []any { l, _ := v.([]any); return l }
func str(v any) string { s, _ := v.(string); return s }

func keys(v any) []string {
	m, _ := v.(obj)
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func values(t *testing.T) obj {
	t.Helper()
	return loadYAML(t, "infra", "values", "otel-log-gateway.yaml")
}

func config(t *testing.T) obj {
	t.Helper()
	c, ok := values(t)["alternateConfig"].(obj)
	if !ok {
		t.Fatal("alternateConfig missing")
	}
	return c
}

func TestOnlyLogsPipelineAndOTLPHTTPReceiver(t *testing.T) {
	c := config(t)
	pipelines := get(c, "service", "pipelines")
	if got := keys(pipelines); !reflect.DeepEqual(got, []string{"logs/external"}) {
		t.Fatalf("pipelines = %v, want only logs/external", got)
	}
	if got := keys(c["receivers"]); !reflect.DeepEqual(got, []string{"otlp/external"}) {
		t.Fatalf("receivers = %v", got)
	}
	protocols := get(c, "receivers", "otlp/external", "protocols")
	if got := keys(protocols); !reflect.DeepEqual(got, []string{"http"}) {
		t.Fatalf("protocols = %v, want only http (no grpc)", got)
	}
	endpoint := str(get(protocols, "http", "endpoint"))
	if !strings.HasSuffix(endpoint, ":"+strconv.Itoa(gatewayPort)) {
		t.Fatalf("http endpoint = %q, want port %d", endpoint, gatewayPort)
	}
	if got := keys(c["extensions"]); !reflect.DeepEqual(got, []string{"health_check"}) {
		t.Fatalf("extensions = %v", got)
	}
	p := get(pipelines, "logs/external")
	if got := list(get(p, "receivers")); len(got) != 1 || got[0] != "otlp/external" {
		t.Fatalf("pipeline receivers = %v", got)
	}
	if got := list(get(p, "exporters")); len(got) != 1 || got[0] != "otlphttp/loki" {
		t.Fatalf("pipeline exporters = %v", got)
	}
	var procs []string
	for _, x := range list(get(p, "processors")) {
		procs = append(procs, str(x))
	}
	want := []string{"memory_limiter", "transform/external", "batch"}
	if !reflect.DeepEqual(procs, want) {
		t.Fatalf("processors = %v, want %v (memory_limiter first, transform before batch)", procs, want)
	}
}

func TestExporterIsLokiOTLPPushOnly(t *testing.T) {
	c := config(t)
	if got := keys(c["exporters"]); !reflect.DeepEqual(got, []string{"otlphttp/loki"}) {
		t.Fatalf("exporters = %v", got)
	}
	if got := str(get(c, "exporters", "otlphttp/loki", "endpoint")); got != lokiPush {
		t.Fatalf("endpoint = %q, want %q", got, lokiPush)
	}
}

func TestRequestSizeAndMemoryLimits(t *testing.T) {
	c := config(t)
	size, _ := get(c, "receivers", "otlp/external", "protocols", "http", "max_request_body_size").(int)
	if size <= 0 || size > maxBodyBudget {
		t.Fatalf("max_request_body_size = %d, want 1..%d", size, maxBodyBudget)
	}
	mem, _ := get(c, "processors", "memory_limiter", "limit_mib").(int)
	if mem <= 0 {
		t.Fatalf("memory_limiter.limit_mib = %v", get(c, "processors", "memory_limiter", "limit_mib"))
	}
	limit := str(get(values(t), "resources", "limits", "memory"))
	if limit == "" || !strings.HasSuffix(limit, "Mi") {
		t.Fatalf("container memory limit = %q", limit)
	}
	mi, err := strconv.Atoi(strings.TrimSuffix(limit, "Mi"))
	if err != nil || mem >= mi {
		t.Fatalf("memory_limiter %d MiB must be below the container limit %q", mem, limit)
	}
}

func TestTransformOverwritesOriginAndStripsTenancyAtEveryLevel(t *testing.T) {
	c := config(t)
	tr := get(c, "processors", "transform/external")
	if str(get(tr, "error_mode")) != "propagate" {
		t.Fatalf("error_mode = %v, want propagate so a failed statement cannot let data through", get(tr, "error_mode"))
	}
	for _, sig := range []string{"trace_statements", "metric_statements"} {
		if _, ok := tr.(obj)[sig]; ok {
			t.Fatalf("transform/external has %s, the gateway is logs only", sig)
		}
	}
	byContext := map[string][]string{}
	for _, b := range list(get(tr, "log_statements")) {
		ctx := str(get(b, "context"))
		for _, s := range list(get(b, "statements")) {
			byContext[ctx] = append(byContext[ctx], str(s))
		}
	}
	for _, ctx := range []string{"resource", "scope", "log"} {
		stmts := byContext[ctx]
		if len(stmts) == 0 {
			t.Fatalf("no statements for context %s", ctx)
		}
		joined := strings.Join(stmts, "\n")
		if !strings.Contains(joined, `delete_matching_keys(attributes, "^(sandbox|platform)[._].*")`) {
			t.Errorf("context %s does not delete sandbox.* and platform.* attributes", ctx)
		}
		if !strings.Contains(joined, `delete_matching_keys(attributes, "^telemetry[._]origin$")`) {
			t.Errorf("context %s does not delete telemetry.origin", ctx)
		}
	}
	res := byContext["resource"]
	if res[len(res)-1] != `set(attributes["telemetry.origin"], "external")` {
		t.Errorf("last resource statement = %q, want the set of telemetry.origin=external after the deletes", res[len(res)-1])
	}
	// The deletes must catch the attributes the runbook names, in both spellings.
	re := regexp.MustCompile(`^(sandbox|platform)[._].*`)
	for _, k := range []string{"sandbox.id", "sandbox_id", "sandbox.owner.id", "sandbox_owner_id", "platform.resource.id", "platform_resource_id"} {
		if !re.MatchString(k) {
			t.Errorf("pattern does not match %s", k)
		}
	}
	all := strings.Join(res, "\n")
	if strings.Contains(all, `"sandbox"`) || strings.Contains(all, `"platform"`) {
		t.Errorf("a statement sets an origin other than external: %s", all)
	}
}

func TestGatewayPortIsOutsideTheSandboxEgressAllowList(t *testing.T) {
	src := string(readFile(t, "internal", "kubernetes", "adapter.go"))
	i := strings.Index(src, "func egressResource(")
	if i < 0 {
		t.Fatal("egressResource not found in adapter.go")
	}
	body := src[i:]
	if j := strings.Index(body[1:], "\nfunc "); j >= 0 {
		body = body[:j+1]
	}
	var allowed []int
	for _, m := range regexp.MustCompile(`"port":\s*(\d+)`).FindAllStringSubmatch(body, -1) {
		n, _ := strconv.Atoi(m[1])
		allowed = append(allowed, n)
	}
	sort.Ints(allowed)
	if !reflect.DeepEqual(allowed, []int{53, 53, 4317, 4318}) {
		t.Fatalf("sandbox egress ports = %v, want 53, 53, 4317, 4318 (policy changed? SB-164 requires it unchanged)", allowed)
	}
	v := values(t)
	for name, p := range v["ports"].(obj) {
		if enabled, _ := get(p, "enabled").(bool); !enabled {
			continue
		}
		for _, f := range []string{"containerPort", "servicePort"} {
			n, _ := get(p, f).(int)
			for _, a := range allowed {
				if n == a {
					t.Errorf("port %s %s=%d is in the sandbox egress allow-list", name, f, n)
				}
			}
		}
	}
	rx := string(readFile(t, "infra", "values", "otel-log-gateway.yaml"))
	for _, bad := range []string{"4317", "4318"} {
		for _, line := range strings.Split(rx, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if strings.Contains(line, bad) {
				t.Errorf("gateway values mention %s outside a comment: %q", bad, line)
			}
		}
	}
}

func TestOnlyTheIngestPortIsEnabled(t *testing.T) {
	v := values(t)
	var enabled []string
	for name, p := range v["ports"].(obj) {
		if e, _ := get(p, "enabled").(bool); e {
			enabled = append(enabled, name)
			if n, _ := get(p, "containerPort").(int); n != gatewayPort {
				t.Errorf("port %s containerPort = %v, want %d", name, get(p, "containerPort"), gatewayPort)
			}
		}
	}
	if !reflect.DeepEqual(enabled, []string{"ingest-http"}) {
		t.Fatalf("enabled ports = %v, want only ingest-http", enabled)
	}
	if v["fullnameOverride"] != "log-ingest-gateway" {
		t.Fatalf("fullnameOverride = %v", v["fullnameOverride"])
	}
}

func TestNetworkPolicyShape(t *testing.T) {
	np := get(values(t), "networkPolicy")
	if e, _ := get(np, "enabled").(bool); !e {
		t.Fatal("networkPolicy is not enabled")
	}
	from := list(get(np, "allowIngressFrom"))
	if len(from) != 1 {
		t.Fatalf("allowIngressFrom = %v, want one peer", from)
	}
	if got := get(from[0], "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name"); got != "tailscale" {
		t.Fatalf("ingress peer namespace = %v, want tailscale", got)
	}
	if _, ok := from[0].(obj)["ipBlock"]; ok {
		t.Fatal("ingress allows an ipBlock")
	}
	if _, ok := from[0].(obj)["podSelector"]; ok {
		t.Fatal("ingress peer narrows by pod, the operator proxy pod labels are not known here")
	}
	if len(list(get(np, "extraIngressRules"))) != 0 {
		t.Fatal("extraIngressRules must be empty")
	}
	eg := list(get(np, "egressRules"))
	if len(eg) != 2 {
		t.Fatalf("egress rules = %d, want 2 (Loki gateway, DNS)", len(eg))
	}
	loki, dns := eg[0], eg[1]
	to := list(get(loki, "to"))
	if len(to) != 1 {
		t.Fatalf("loki egress peers = %v", to)
	}
	labels := get(to[0], "podSelector", "matchLabels")
	if !reflect.DeepEqual(labels, obj{"app.kubernetes.io/name": "loki", "app.kubernetes.io/component": "gateway"}) {
		t.Fatalf("loki egress selector = %v", labels)
	}
	if _, ok := to[0].(obj)["namespaceSelector"]; ok {
		t.Fatal("loki egress selects a namespace, which would admit other namespaces' Loki-labelled pods")
	}
	if p := list(get(loki, "ports")); len(p) != 1 || get(p[0], "port") != 8080 || get(p[0], "protocol") != "TCP" {
		t.Fatalf("loki egress ports = %v, want TCP 8080 only", p)
	}
	dto := list(get(dns, "to"))
	if len(dto) != 1 || get(dto[0], "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name") != "kube-system" ||
		get(dto[0], "podSelector", "matchLabels", "k8s-app") != "kube-dns" {
		t.Fatalf("dns egress = %v", dto)
	}
	for _, p := range list(get(dns, "ports")) {
		if get(p, "port") != 53 {
			t.Fatalf("dns egress port = %v", get(p, "port"))
		}
	}
}

func TestTailnetExposureOnlyOnTheGatewayService(t *testing.T) {
	a := get(values(t), "service", "annotations")
	want := obj{
		"tailscale.com/expose":   "true",
		"tailscale.com/hostname": "sandtrap-log-gateway",
		"tailscale.com/tags":     "tag:sandtrap-log-gateway",
	}
	if !reflect.DeepEqual(a, want) {
		t.Fatalf("service annotations = %v, want %v", a, want)
	}
	if str(get(values(t), "service", "type")) != "ClusterIP" {
		t.Fatal("gateway Service must be ClusterIP")
	}
	// No other values file or chart may expose a Service to the tailnet, and nothing may enable funnel.
	var found []string
	for _, root := range []string{"infra", "deploy"} {
		err := filepath.Walk(filepath.Join(repoRoot(t), root), func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(repoRoot(t), p)
			s := string(b)
			if strings.Contains(s, `tailscale.com/expose: "true"`) {
				found = append(found, filepath.ToSlash(rel))
			}
			for _, line := range strings.Split(s, "\n") {
				l := strings.TrimSpace(line)
				if strings.HasPrefix(l, "tailscale.com/funnel") {
					t.Errorf("%s enables funnel: %q", rel, l)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(found)
	wantFiles := []string{"deploy/health-gateway/service.yaml", "infra/values/otel-log-gateway.yaml"}
	if !reflect.DeepEqual(found, wantFiles) {
		t.Fatalf("files that expose to the tailnet = %v, want %v", found, wantFiles)
	}
}

func TestArgoApplicationUsesPinnedChartAndOwnRelease(t *testing.T) {
	app := loadYAML(t, "deploy", "argocd", "apps", "observability-otel-log-gateway.yaml")
	if get(app, "metadata", "name") != "observability-otel-log-gateway" {
		t.Fatalf("name = %v", get(app, "metadata", "name"))
	}
	src := list(get(app, "spec", "sources"))
	if len(src) != 2 {
		t.Fatalf("sources = %d", len(src))
	}
	if get(src[0], "chart") != "opentelemetry-collector" || get(src[0], "targetRevision") != "0.170.0" {
		t.Fatalf("chart source = %v", src[0])
	}
	if get(src[0], "helm", "releaseName") != "log-ingest-gateway" {
		t.Fatalf("releaseName = %v", get(src[0], "helm", "releaseName"))
	}
	if vf := list(get(src[0], "helm", "valueFiles")); len(vf) != 1 || vf[0] != "$values/infra/values/otel-log-gateway.yaml" {
		t.Fatalf("valueFiles = %v", vf)
	}
	shared := loadYAML(t, "deploy", "argocd", "apps", "observability-otel-collector.yaml")
	if get(list(get(shared, "spec", "sources"))[0], "targetRevision") != "0.170.0" {
		t.Fatal("shared collector chart revision moved, update the gateway on purpose")
	}
}

func TestGrantAllowsSenderTagToGatewayPortOnly(t *testing.T) {
	var p struct {
		TagOwners map[string][]string `json:"tagOwners"`
		Grants    []struct {
			Src []string `json:"src"`
			Dst []string `json:"dst"`
			IP  []string `json:"ip"`
		} `json:"grants"`
		Tests []struct {
			Src    string   `json:"src"`
			Accept []string `json:"accept"`
			Deny   []string `json:"deny"`
		} `json:"tests"`
	}
	if err := json.Unmarshal(readFile(t, "deploy", "tailscale", "log-sender-grant.json"), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Grants) != 1 {
		t.Fatalf("grants = %d, want 1", len(p.Grants))
	}
	g := p.Grants[0]
	if !reflect.DeepEqual(g.Src, []string{"tag:sandtrap-log-sender"}) ||
		!reflect.DeepEqual(g.Dst, []string{"tag:sandtrap-log-gateway"}) ||
		!reflect.DeepEqual(g.IP, []string{"tcp:" + strconv.Itoa(gatewayPort)}) {
		t.Fatalf("grant = %+v", g)
	}
	if !reflect.DeepEqual(p.TagOwners["tag:sandtrap-log-gateway"], []string{"tag:k8s-operator"}) {
		t.Fatalf("gateway tag owner = %v", p.TagOwners["tag:sandtrap-log-gateway"])
	}
	if _, ok := p.TagOwners["tag:sandtrap-log-sender"]; !ok {
		t.Fatal("sender tag has no owner")
	}
	var accept, deny bool
	for _, tc := range p.Tests {
		for _, a := range tc.Accept {
			accept = accept || (tc.Src == "tag:sandtrap-log-sender" && a == "tag:sandtrap-log-gateway:"+strconv.Itoa(gatewayPort))
		}
		for _, d := range tc.Deny {
			if d == "tag:sandtrap-log-gateway:"+strconv.Itoa(gatewayPort) {
				deny = true
			}
		}
	}
	if !accept || !deny {
		t.Fatalf("tests need an accept for the sender and a deny for another source (accept=%v deny=%v)", accept, deny)
	}
	// The Service tag in the values must be the grant's destination tag.
	if get(values(t), "service", "annotations", "tailscale.com/tags") != g.Dst[0] {
		t.Fatal("service tag differs from the grant destination")
	}
}

func TestNoSecretValuesInGatewayFiles(t *testing.T) {
	for _, rel := range [][]string{
		{"infra", "values", "otel-log-gateway.yaml"},
		{"deploy", "tailscale", "log-sender-grant.json"},
		{"deploy", "tailscale", "README.md"},
		{"deploy", "argocd", "apps", "observability-otel-log-gateway.yaml"},
	} {
		s := string(readFile(t, rel...))
		for _, bad := range []string{"tskey-", "BEGIN PRIVATE KEY", "secretKeyRef", "bearertokenauth"} {
			if strings.Contains(s, bad) {
				t.Errorf("%v contains %q", rel, bad)
			}
		}
	}
}

func TestSharedCollectorValuesAreNotTheGatewaysValues(t *testing.T) {
	shared := loadYAML(t, "infra", "values", "otel-collector.yaml")
	for _, k := range []string{"logs/sandbox", "logs/platform", "traces/sandbox"} {
		if get(shared, "alternateConfig", "service", "pipelines", k) == nil {
			t.Fatalf("shared collector lost pipeline %s", k)
		}
	}
	if get(shared, "alternateConfig", "service", "pipelines", "logs/external") != nil {
		t.Fatal("shared collector carries the external pipeline")
	}
}
