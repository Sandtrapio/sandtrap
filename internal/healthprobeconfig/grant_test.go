package healthprobeconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

type grant struct {
	Src []string `json:"src"`
	Dst []string `json:"dst"`
	IP  []string `json:"ip"`
}

type policyTest struct {
	Src    string   `json:"src"`
	Proto  string   `json:"proto"`
	Accept []string `json:"accept"`
	Deny   []string `json:"deny"`
}

type patch struct {
	TagOwners map[string][]string `json:"tagOwners"`
	Grants    []grant             `json:"grants"`
	Tests     []policyTest        `json:"tests"`
}

func loadPatch(t *testing.T) patch {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "deploy", "tailscale", "health-probe-grant.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p patch
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// allowed reports whether grants permit src (a tag) to reach dst "tag:x:port" over tcp.
func allowed(grants []grant, src, dst string) bool {
	i := strings.LastIndex(dst, ":")
	host, port := dst[:i], dst[i+1:]
	for _, g := range grants {
		if !contains(g.Src, src) || !contains(g.Dst, host) {
			continue
		}
		for _, ip := range g.IP {
			if ip == "*" || ip == "tcp:*" || ip == "tcp:"+port {
				return true
			}
		}
	}
	return false
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// runTests returns failure descriptions.
func runTests(p patch) []string {
	var fails []string
	for _, tc := range p.Tests {
		if tc.Proto != "" && tc.Proto != "tcp" {
			fails = append(fails, "unsupported proto "+tc.Proto)
			continue
		}
		for _, a := range tc.Accept {
			if !allowed(p.Grants, tc.Src, a) {
				fails = append(fails, "accept failed: "+tc.Src+" -> "+a)
			}
		}
		for _, d := range tc.Deny {
			if allowed(p.Grants, tc.Src, d) {
				fails = append(fails, "deny failed: "+tc.Src+" -> "+d)
			}
		}
	}
	return fails
}

func TestGrantShape(t *testing.T) {
	p := loadPatch(t)
	want := []grant{{
		Src: []string{"tag:sandtrap-health-probe"},
		Dst: []string{"tag:sandtrap-health-gateway"},
		IP:  []string{"tcp:8080"},
	}}
	if !reflect.DeepEqual(p.Grants, want) {
		t.Fatalf("grants = %+v", p.Grants)
	}
	for _, g := range p.Grants {
		for _, s := range append(append([]string{}, g.Src...), g.Dst...) {
			if strings.Contains(s, "*") || strings.Contains(s, "autogroup:") {
				t.Errorf("broad grant endpoint %q", s)
			}
		}
	}
	wantOwners := map[string][]string{
		"tag:sandtrap-health-probe":   {"autogroup:admin"},
		"tag:sandtrap-health-gateway": {"tag:k8s-operator"},
	}
	if !reflect.DeepEqual(p.TagOwners, wantOwners) {
		t.Errorf("tagOwners = %v", p.TagOwners)
	}
}

func TestGrantTestsPass(t *testing.T) {
	p := loadPatch(t)
	if fails := runTests(p); len(fails) > 0 {
		t.Fatalf("policy tests fail: %v", fails)
	}
	var accepts, denies []string
	for _, tc := range p.Tests {
		for _, a := range tc.Accept {
			accepts = append(accepts, tc.Src+">"+a)
		}
		for _, d := range tc.Deny {
			denies = append(denies, tc.Src+">"+d)
		}
		for _, e := range append(append([]string{}, tc.Accept...), tc.Deny...) {
			i := strings.LastIndex(e, ":")
			if _, err := strconv.Atoi(e[i+1:]); err != nil {
				t.Errorf("test destination %q needs a numeric port", e)
			}
		}
	}
	wantAccepts := []string{"tag:sandtrap-health-probe>tag:sandtrap-health-gateway:8080"}
	if !reflect.DeepEqual(accepts, wantAccepts) {
		t.Errorf("accepts = %v", accepts)
	}
	wantDenies := []string{
		"tag:sandtrap-health-probe>tag:sandtrap-health-gateway:22",
		"tag:sandtrap-health-probe>tag:sandtrap-health-gateway:80",
		"tag:sandtrap-health-probe>tag:sandtrap-health-gateway:443",
		"tag:sandtrap-health-probe>tag:sandtrap-health-gateway:6443",
		"tag:sandtrap-health-probe>tag:sandtrap-health-gateway:8081",
		"tag:sandtrap-health-probe>tag:k8s-operator:443",
		"tag:sandtrap-health-probe>tag:k8s-operator:6443",
		"tag:k8s-operator>tag:sandtrap-health-gateway:8080",
	}
	if !reflect.DeepEqual(denies, wantDenies) {
		t.Errorf("denies = %v", denies)
	}
}

func TestEvaluatorCatchesWidenedGrant(t *testing.T) {
	for _, ip := range []string{"*", "tcp:*"} {
		p := loadPatch(t)
		p.Grants[0].IP = []string{ip}
		if fails := runTests(p); len(fails) == 0 {
			t.Errorf("widened ip %q not caught", ip)
		}
	}
	p := loadPatch(t)
	p.Grants[0].Src = append(p.Grants[0].Src, "tag:k8s-operator")
	if len(runTests(p)) == 0 {
		t.Error("widened src not caught")
	}
}
