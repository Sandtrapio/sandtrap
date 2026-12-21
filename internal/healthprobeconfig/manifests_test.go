package healthprobeconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type obj = map[string]any

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate test file")
	}
	return filepath.Join(filepath.Dir(file), "..", "..")
}

func decodeDocs(t *testing.T, name string, data []byte) []obj {
	t.Helper()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var out []obj
	for {
		var d obj
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if d != nil {
			out = append(out, d)
		}
	}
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

func loadKustomized(t *testing.T) []obj {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "deploy", "health-gateway")
	data, err := os.ReadFile(filepath.Join(dir, "kustomization.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var k obj
	if err := yaml.Unmarshal(data, &k); err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, r := range list(k["resources"]) {
		files = append(files, str(r))
	}
	sort.Strings(files)
	want := []string{"deployment.yaml", "networkpolicy.yaml", "service.yaml", "serviceaccount.yaml"}
	if !reflect.DeepEqual(files, want) {
		t.Fatalf("kustomization resources = %v, want %v", files, want)
	}
	var docs []obj
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, decodeDocs(t, f, b)...)
	}
	return docs
}

func byKind(docs []obj, kind string) obj {
	for _, d := range docs {
		if d["kind"] == kind {
			return d
		}
	}
	return nil
}

func assertKindsAndNamespace(t *testing.T, docs []obj, checkNS bool) {
	t.Helper()
	var kinds []string
	for _, d := range docs {
		kinds = append(kinds, str(d["kind"]))
		if checkNS && str(get(d, "metadata", "namespace")) != "sandtrap-system" {
			t.Errorf("%v not in sandtrap-system", d["kind"])
		}
	}
	sort.Strings(kinds)
	want := []string{"Deployment", "NetworkPolicy", "Service", "ServiceAccount"}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
}

func assertNoFunnel(t *testing.T, docs []obj) {
	t.Helper()
	for _, d := range docs {
		b, _ := json.Marshal(d)
		if strings.Contains(strings.ToLower(string(b)), "funnel") {
			t.Errorf("%v mentions funnel", d["kind"])
		}
	}
}

func assertService(t *testing.T, docs []obj) {
	t.Helper()
	svc := byKind(docs, "Service")
	spec := get(svc, "spec").(obj)
	if ty := str(spec["type"]); ty != "" && ty != "ClusterIP" {
		t.Errorf("service type %q", ty)
	}
	for _, k := range []string{"externalIPs", "loadBalancerIP", "loadBalancerClass", "loadBalancerSourceRanges", "externalName", "externalTrafficPolicy"} {
		if _, ok := spec[k]; ok {
			t.Errorf("service has %s", k)
		}
	}
	ports := list(spec["ports"])
	if len(ports) != 1 {
		t.Fatalf("ports = %v", ports)
	}
	p := ports[0].(obj)
	if _, ok := p["nodePort"]; ok {
		t.Error("nodePort set")
	}
	if p["port"] != 8080 || str(p["protocol"]) != "TCP" {
		t.Errorf("port = %v", p)
	}
	ann := get(svc, "metadata", "annotations").(obj)
	want := obj{
		"tailscale.com/expose":   "true",
		"tailscale.com/hostname": "sandtrap-health-gateway",
		"tailscale.com/tags":     "tag:sandtrap-health-gateway",
	}
	if !reflect.DeepEqual(ann, want) {
		t.Errorf("annotations = %v", ann)
	}
}

func assertForbiddenContent(t *testing.T, docs []obj) {
	t.Helper()
	for _, d := range docs {
		b, _ := json.Marshal(d)
		s := string(b)
		for _, bad := range []string{"kubernetes.default", "6443", "secretKeyRef", "secretName", "\"Secret\""} {
			if strings.Contains(s, bad) {
				t.Errorf("%v contains %q", d["kind"], bad)
			}
		}
	}
}

func assertServiceAccount(t *testing.T, docs []obj) {
	t.Helper()
	if byKind(docs, "ServiceAccount")["automountServiceAccountToken"] != false {
		t.Error("SA automount not false")
	}
}

func checkAll(t *testing.T, docs []obj) {
	t.Helper()
	assertKindsAndNamespace(t, docs, true)
	assertNoFunnel(t, docs)
	assertService(t, docs)
	assertForbiddenContent(t, docs)
	assertServiceAccount(t, docs)
	assertDeployment(t, docs)
	assertNetworkPolicy(t, docs)
}

func TestRawFilesPrivateOnly(t *testing.T) { checkAll(t, loadKustomized(t)) }

func TestKustomizationHasNoTransformers(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot(t), "deploy", "health-gateway", "kustomization.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var k obj
	if err := yaml.Unmarshal(data, &k); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"apiVersion": true, "kind": true, "namespace": true, "resources": true, "images": true}
	for key := range k {
		if !allowed[key] {
			t.Errorf("unexpected kustomization key %q (patches, components, generators, replacements, helmCharts etc. are forbidden)", key)
		}
	}
	for _, im := range list(k["images"]) {
		if str(get(im, "name")) != "ghcr.io/sandtrapio/sandtrap-controller" {
			t.Errorf("image override for %v", im)
		}
	}
}

func assertDeployment(t *testing.T, docs []obj) {
	t.Helper()
	dep := byKind(docs, "Deployment")
	pod := get(dep, "spec", "template", "spec").(obj)
	for _, k := range []string{"hostNetwork", "hostPID", "hostIPC"} {
		if pod[k] == true {
			t.Errorf("%s true", k)
		}
	}
	if pod["automountServiceAccountToken"] != false {
		t.Error("pod automount not false")
	}
	if pod["serviceAccountName"] != "sandtrap-health-gateway" {
		t.Error("service account")
	}
	if get(pod, "securityContext", "runAsNonRoot") != true {
		t.Error("pod runAsNonRoot")
	}
	// Dockerfile uses a non-numeric USER, so kubelet needs numeric ids to verify non-root.
	if get(pod, "securityContext", "runAsUser") != 65532 || get(pod, "securityContext", "runAsGroup") != 65532 {
		t.Error("pod runAsUser/runAsGroup must be 65532")
	}
	cs := list(pod["containers"])
	if len(cs) != 1 {
		t.Fatalf("containers = %d", len(cs))
	}
	c := cs[0].(obj)
	if !reflect.DeepEqual(c["args"], []any{"health-gateway"}) {
		t.Errorf("args = %v", c["args"])
	}
	if !strings.HasPrefix(str(c["image"]), "ghcr.io/sandtrapio/sandtrap-controller") {
		t.Errorf("image = %v", c["image"])
	}
	env := map[string]string{}
	for _, e := range list(c["env"]) {
		m := e.(obj)
		if _, ok := m["valueFrom"]; ok {
			t.Error("env valueFrom")
		}
		env[str(m["name"])] = str(m["value"])
	}
	if env["HEALTH_GATEWAY_UPSTREAM_URL"] != "http://sandtrap-controller.sandtrap-system.svc.cluster.local:8080" {
		t.Errorf("upstream = %q", env["HEALTH_GATEWAY_UPSTREAM_URL"])
	}
	if env["HEALTH_GATEWAY_LISTEN_ADDR"] != ":8080" {
		t.Errorf("listen = %q", env["HEALTH_GATEWAY_LISTEN_ADDR"])
	}
	sc := c["securityContext"].(obj)
	if sc["allowPrivilegeEscalation"] != false || sc["readOnlyRootFilesystem"] != true || sc["runAsNonRoot"] != true {
		t.Errorf("securityContext = %v", sc)
	}
	if !reflect.DeepEqual(get(sc, "capabilities", "drop"), []any{"ALL"}) {
		t.Error("caps not dropped")
	}
	if get(sc, "seccompProfile", "type") != "RuntimeDefault" {
		t.Error("seccomp")
	}
	if sc["privileged"] == true {
		t.Error("privileged")
	}
	ports := list(c["ports"])
	if len(ports) != 1 {
		t.Fatalf("ports = %v", ports)
	}
	p := ports[0].(obj)
	if p["containerPort"] != 8080 {
		t.Errorf("port = %v", p)
	}
	if _, ok := p["hostPort"]; ok {
		t.Error("hostPort")
	}
	for _, probe := range []string{"livenessProbe", "readinessProbe"} {
		pr, _ := c[probe].(obj)
		if pr == nil || pr["tcpSocket"] == nil || pr["httpGet"] != nil || pr["exec"] != nil {
			t.Errorf("%s not tcpSocket", probe)
		}
	}
	if c["resources"] == nil {
		t.Error("no resources")
	}
}

func assertNetworkPolicy(t *testing.T, docs []obj) {
	t.Helper()
	np := byKind(docs, "NetworkPolicy")
	spec := get(np, "spec").(obj)
	if !reflect.DeepEqual(spec["policyTypes"], []any{"Ingress", "Egress"}) {
		t.Errorf("policyTypes = %v", spec["policyTypes"])
	}
	if !reflect.DeepEqual(get(spec, "podSelector", "matchLabels"), obj{"app.kubernetes.io/name": "sandtrap-health-gateway"}) {
		t.Error("podSelector")
	}
	b, _ := json.Marshal(spec)
	if strings.Contains(string(b), "ipBlock") {
		t.Error("ipBlock")
	}
	checkRules := func(rules []any, dir string) {
		for _, r := range rules {
			rm := r.(obj)
			peers := list(rm[dir])
			if len(peers) == 0 || len(list(rm["ports"])) == 0 {
				t.Errorf("%s rule without peers or ports: %v", dir, rm)
			}
			for _, p := range peers {
				if len(p.(obj)) == 0 {
					t.Errorf("empty peer in %s", dir)
				}
			}
		}
	}
	ing := list(spec["ingress"])
	if len(ing) != 1 {
		t.Fatalf("ingress = %v", ing)
	}
	checkRules(ing, "from")
	rule := ing[0].(obj)
	peers := list(rule["from"])
	if len(peers) != 1 || !reflect.DeepEqual(get(peers[0], "namespaceSelector", "matchLabels"), obj{"kubernetes.io/metadata.name": "tailscale"}) || get(peers[0], "podSelector") != nil {
		t.Errorf("ingress peers = %v", peers)
	}
	ports := list(rule["ports"])
	if len(ports) != 1 || !reflect.DeepEqual(ports[0], obj{"protocol": "TCP", "port": 8080}) {
		t.Errorf("ingress ports = %v", ports)
	}

	eg := list(spec["egress"])
	if len(eg) != 2 {
		t.Fatalf("egress = %v", eg)
	}
	checkRules(eg, "to")
	ctrl := eg[0].(obj)
	cp := list(ctrl["to"])
	if len(cp) != 1 || !reflect.DeepEqual(get(cp[0], "podSelector", "matchLabels"), obj{"app.kubernetes.io/name": "sandtrap-controller"}) || get(cp[0], "namespaceSelector") != nil {
		t.Errorf("controller peer = %v", cp)
	}
	if !reflect.DeepEqual(ctrl["ports"], []any{obj{"protocol": "TCP", "port": 8080}}) {
		t.Errorf("controller ports = %v", ctrl["ports"])
	}
	dns := eg[1].(obj)
	dp := list(dns["to"])
	if len(dp) != 1 || !reflect.DeepEqual(get(dp[0], "namespaceSelector", "matchLabels"), obj{"kubernetes.io/metadata.name": "kube-system"}) ||
		!reflect.DeepEqual(get(dp[0], "podSelector", "matchLabels"), obj{"k8s-app": "kube-dns"}) {
		t.Errorf("dns peer = %v", dp)
	}
	if !reflect.DeepEqual(dns["ports"], []any{obj{"protocol": "UDP", "port": 53}, obj{"protocol": "TCP", "port": 53}}) {
		t.Errorf("dns ports = %v", dns["ports"])
	}
}

func TestRenderedWithKubectl(t *testing.T) {
	if _, err := exec.LookPath("kubectl"); err != nil {
		t.Skip("kubectl not on PATH")
	}
	cmd := exec.CommandContext(t.Context(), "kubectl", "kustomize", filepath.Join(repoRoot(t), "deploy", "health-gateway"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("kubectl kustomize: %v\n%s", err, stderr.String())
	}
	docs := decodeDocs(t, "rendered", stdout.Bytes())
	checkAll(t, docs)
	dep := byKind(docs, "Deployment")
	img := str(get(list(get(dep, "spec", "template", "spec", "containers"))[0], "image"))
	if !strings.HasPrefix(img, "ghcr.io/sandtrapio/sandtrap-controller") {
		t.Errorf("rendered image = %q", img)
	}
}
