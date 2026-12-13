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
	"time"

	"gopkg.in/yaml.v3"
)

type obj = map[string]any

const (
	gatewayPort   = 9318 // the rate limiting proxy, the Service target
	collectorPort = 9319 // the receiver, loopback only
	lokiPush      = "http://loki-gateway:80/otlp"
	maxBodyBudget = 256 << 10 // bytes per request, proxy and receiver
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
	if endpoint != "127.0.0.1:"+strconv.Itoa(collectorPort) {
		t.Fatalf("http endpoint = %q, want loopback port %d: only the rate limiting proxy may reach the receiver", endpoint, collectorPort)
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

// ratelimitConf returns nginx.conf from the ConfigMap in extraManifests.
func ratelimitConf(t *testing.T) string {
	t.Helper()
	for _, m := range list(values(t)["extraManifests"]) {
		if get(m, "kind") == "ConfigMap" && get(m, "metadata", "name") == "log-ingest-gateway-ratelimit" {
			return str(get(m, "data", "nginx.conf"))
		}
	}
	t.Fatal("ConfigMap log-ingest-gateway-ratelimit not in extraManifests")
	return ""
}

func ratelimitContainer(t *testing.T) obj {
	t.Helper()
	cs := list(values(t)["extraContainers"])
	if len(cs) != 1 {
		t.Fatalf("extraContainers = %d, want exactly the rate limiting proxy", len(cs))
	}
	return cs[0].(obj)
}

func ratelimitImage(t *testing.T) string {
	t.Helper()
	if v := os.Getenv("SANDTRAP_LOGGATEWAY_RATELIMIT_IMAGE"); v != "" {
		return v
	}
	return str(ratelimitContainer(t)["image"])
}

// The sustained budget (SB-164 review, round 2). nginx admits rate=6r/m (one
// per 10 s) with burst=6 nodelay and answers 429. Every request is at most
// 256 KiB, so about 25.6 KiB/s and 14.8 GiB over the 7-day retention, which
// must stay well inside Loki's 40 Gi volume.
func TestSustainedRateLimitIsConfigured(t *testing.T) {
	conf := ratelimitConf(t)
	for _, want := range []string{
		`limit_req_zone "external" zone=external:64k rate=6r/m;`,
		"limit_req_status 429;",
		// nodelay: excess fails at once, it is not queued holding the sender's connection.
		"limit_req zone=external burst=6 nodelay;",
		"client_max_body_size 256k;",
		"listen 9318;",
		"proxy_pass http://127.0.0.1:9319;",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("nginx.conf lacks %q", want)
		}
	}
	// One bucket for everyone: a per-address key would let many senders add up.
	if strings.Contains(conf, "$binary_remote_addr") || strings.Contains(conf, "$remote_addr") {
		t.Error("the zone is keyed by client address; the budget must be one shared bucket")
	}
	// Admitted bytes over the retention must fit the shared volume with room to spare.
	rate := regexp.MustCompile(`rate=(\d+)r/([sm])`).FindStringSubmatch(conf)
	if rate == nil {
		t.Fatal("no rate in nginx.conf")
	}
	perUnit, _ := strconv.Atoi(rate[1])
	perSecond := float64(perUnit)
	if rate[2] == "m" {
		perSecond /= 60
	}
	loki := loadYAML(t, "infra", "values", "loki.yaml")
	retention, err := time.ParseDuration(str(get(loki, "loki", "limits_config", "retention_period")))
	if err != nil {
		t.Fatalf("retention_period: %v", err)
	}
	volume := str(get(loki, "singleBinary", "persistence", "size"))
	if volume == "" {
		volume = str(get(loki, "persistence", "size"))
	}
	gi, err := strconv.Atoi(strings.TrimSuffix(volume, "Gi"))
	if err != nil {
		t.Fatalf("loki volume size %q", volume)
	}
	admitted := perSecond * maxBodyBudget * retention.Seconds() / (1 << 30)
	t.Logf("admitted request bodies over %s: %.2f GiB of %d GiB", retention, admitted, gi)
	if admitted > float64(gi)/2 {
		t.Errorf("admitted %.1f GiB over retention, more than half of the %d GiB volume", admitted, gi)
	}
	if get(loki, "loki", "limits_config", "ingestion_rate_mb") != 4 {
		t.Error("loki ingestion_rate_mb changed; revisit the external budget")
	}
	// The receiver cap equals the proxy cap.
	if size, _ := get(config(t), "receivers", "otlp/external", "protocols", "http", "max_request_body_size").(int); size != maxBodyBudget {
		t.Errorf("max_request_body_size = %d, want %d, the proxy cap", size, maxBodyBudget)
	}
	// One proxied location, and the limit applies to it. Nothing can bypass the limit.
	if n := strings.Count(conf, "proxy_pass"); n != 1 {
		t.Errorf("proxy_pass appears %d times, want 1", n)
	}
	if n := strings.Count(conf, "limit_req zone="); n != 1 {
		t.Errorf("limit_req appears %d times, want 1", n)
	}
}

func TestRateLimitProxyIsTheOnlyListenerOnTheServicePort(t *testing.T) {
	v := values(t)
	c := ratelimitContainer(t)
	image := str(c["image"])
	if !regexp.MustCompile(`^nginxinc/nginx-unprivileged:\d+\.\d+\.\d+-alpine[\d.]+@sha256:[0-9a-f]{64}$`).MatchString(image) {
		t.Errorf("image = %q, want a pinned tag and digest", image)
	}
	sc := get(c, "securityContext")
	if get(sc, "readOnlyRootFilesystem") != true || get(sc, "allowPrivilegeEscalation") != false || get(sc, "runAsNonRoot") != true {
		t.Errorf("proxy securityContext = %v", sc)
	}
	if !reflect.DeepEqual(get(sc, "capabilities", "drop"), []any{"ALL"}) {
		t.Errorf("proxy does not drop all capabilities: %v", get(sc, "capabilities"))
	}
	if get(v, "podSecurityContext", "runAsNonRoot") != true {
		t.Error("pod is not runAsNonRoot")
	}
	// The collector receiver is on loopback; the proxy listens on the Service port.
	conf := ratelimitConf(t)
	for _, l := range regexp.MustCompile(`listen ([^;]+);`).FindAllStringSubmatch(conf, -1) {
		if l[1] != "9318" && l[1] != "8081" {
			t.Errorf("unexpected listener %q", l[1])
		}
	}
	// The proxy has probes, on a port that is neither on the Service nor in the policy.
	for _, probe := range []string{"livenessProbe", "readinessProbe"} {
		if get(c, probe, "httpGet", "port") != 8081 {
			t.Errorf("proxy %s port = %v, want 8081", probe, get(c, probe, "httpGet", "port"))
		}
	}
	// Only /tmp is writable, from a bounded emptyDir.
	var tmp bool
	for _, m := range list(c["volumeMounts"]) {
		if get(m, "mountPath") == "/tmp" {
			tmp = true
		}
	}
	if !tmp {
		t.Error("proxy has no /tmp mount, nginx cannot start on a read-only root filesystem")
	}
	for _, vol := range list(v["extraVolumes"]) {
		if get(vol, "emptyDir") != nil && get(vol, "emptyDir", "sizeLimit") == nil {
			t.Error("emptyDir without sizeLimit")
		}
	}
	// The Service still targets 9318 (the proxy) and the health port stays off the Service.
	if get(v, "ports", "ingest-http", "containerPort") != gatewayPort || get(v, "ports", "ingest-http", "servicePort") != gatewayPort {
		t.Error("ingest-http port is not the proxy port")
	}
	if get(v, "ports", "health-check", "enabled") != false {
		t.Error("health-check port is enabled")
	}
}
