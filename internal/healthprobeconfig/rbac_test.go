package healthprobeconfig

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func checkRoleFile(t *testing.T, file, namespace string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "deploy", "health-gateway", "rbac", file))
	if err != nil {
		t.Fatal(err)
	}
	docs := decodeDocs(t, file, b)
	kinds := map[string]bool{}
	for _, d := range docs {
		kinds[str(d["kind"])] = true
		if str(get(d, "metadata", "namespace")) != namespace {
			t.Errorf("%s: %v namespace", file, d["kind"])
		}
	}
	if len(kinds) != 2 || !kinds["Role"] || !kinds["RoleBinding"] {
		t.Errorf("%s: kinds = %v", file, kinds)
	}
	mutating := map[string]bool{"create": true, "patch": true, "update": true, "delete": true, "deletecollection": true, "escalate": true, "bind": true, "impersonate": true}
	for _, r := range list(get(byKind(docs, "Role"), "rules")) {
		rm := r.(obj)
		var resources, verbs []string
		for _, v := range list(rm["resources"]) {
			resources = append(resources, str(v))
		}
		for _, v := range list(rm["verbs"]) {
			verbs = append(verbs, str(v))
		}
		for _, g := range list(rm["apiGroups"]) {
			if str(g) == "*" {
				t.Errorf("%s: wildcard apiGroup", file)
			}
		}
		for _, x := range append(append([]string{}, resources...), verbs...) {
			if x == "*" {
				t.Errorf("%s: wildcard", file)
			}
		}
		for _, x := range resources {
			if strings.Contains(x, "secret") {
				t.Errorf("%s: secrets access", file)
			}
		}
		isMut := false
		for _, v := range verbs {
			if v == "create" {
				t.Errorf("%s: create verb", file)
			}
			if mutating[v] {
				isMut = true
			}
		}
		if isMut {
			if !reflect.DeepEqual(rm["resourceNames"], []any{"sandtrap-health-gateway"}) {
				t.Errorf("%s: mutating rule %v lacks exact resourceNames", file, rm)
			}
		}
	}
}

func TestOperatorApplyRole(t *testing.T) {
	checkRoleFile(t, "operator-apply-role.yaml", "sandtrap-system")
}

func TestTailscaleEvidenceRole(t *testing.T) {
	checkRoleFile(t, "tailscale-evidence-role.yaml", "tailscale")
	b, _ := os.ReadFile(filepath.Join(repoRoot(t), "deploy", "health-gateway", "rbac", "tailscale-evidence-role.yaml"))
	for _, d := range decodeDocs(t, "ev", b) {
		for _, r := range list(get(d, "rules")) {
			for _, v := range list(r.(obj)["verbs"]) {
				if str(v) != "get" && str(v) != "list" {
					t.Errorf("evidence role verb %v", v)
				}
			}
		}
	}
}
