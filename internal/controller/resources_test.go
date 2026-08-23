package controller

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sandtrap/platform/internal/catalog"
	"github.com/sandtrap/platform/internal/lifecycle"
)

type catalogFake struct {
	entry catalog.Entry
	err   error
}

func (f catalogFake) Entry(string) (catalog.Entry, error) {
	if f.err != nil {
		return catalog.Entry{}, f.err
	}
	return f.entry, nil
}

type workloadFake struct {
	calls []string
	err   error
}

func (f *workloadFake) EnsureCatalogWorkload(_ context.Context, sandbox lifecycle.Sandbox, entry catalog.Entry, imageRef string) error {
	f.calls = append(f.calls, sandbox.ID+":"+entry.Kind+":"+imageRef)
	return f.err
}

func TestProvisionResourceAdmitsDigestAndRecordsMetadata(t *testing.T) {
	digest := "sha256:" + strings.Repeat("c", 64)
	repository := newSandboxRepositoryFake()
	namespaces := &namespaceManagerFake{}
	workloads := &workloadFake{}
	service := testSandboxService(repository, namespaces)
	service.Workloads = workloads
	service.Catalog = catalogFake{entry: catalog.Entry{
		Kind:    "http_api_fixture",
		Version: "0.1.0",
		Image:   catalog.Image{Repository: "sandtrap/http-api-fixture", Tag: "0.1.0", Digest: digest},
		Limits:  catalog.Limits{CPURequest: "25m", CPULimit: "100m", MemoryRequest: "32Mi", MemoryLimit: "96Mi", Replicas: 1},
		Telemetry: catalog.Telemetry{
			Origin:             "sandbox",
			ResourceAttributes: []string{"fixture.kind"},
			Spans:              []string{"fixture.work"},
			Metrics:            []string{"sandtrap.fixture.requests"},
			Logs:               []string{"fixture request completed"},
		},
		Lifecycle: catalog.Lifecycle{Provisioner: "controller", Teardown: "namespace_delete", Ownership: "platform"},
		Admission: catalog.Admission{RequireDigest: true},
	}}

	if _, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "create-1"); err != nil {
		t.Fatal(err)
	}
	view, created, err := service.ProvisionResource(context.Background(), "owner-1", "sbx-1", "http_api_fixture", "res-1")
	if err != nil {
		t.Fatal(err)
	}
	if !created || len(view.Resources) != 1 || view.Resources[0].Kind != "http_api_fixture" {
		t.Fatalf("ProvisionResource() created=%v view=%#v", created, view)
	}
	if len(workloads.calls) != 1 || !strings.Contains(workloads.calls[0], "@"+digest) {
		t.Fatalf("workload calls = %#v", workloads.calls)
	}
	if repository.sandboxes["sbx-1"].State != "running" {
		t.Fatalf("sandbox state changed to %s", repository.sandboxes["sbx-1"].State)
	}

	_, createdAgain, err := service.ProvisionResource(context.Background(), "owner-1", "sbx-1", "http_api_fixture", "res-2")
	if err != nil {
		t.Fatal(err)
	}
	if createdAgain || len(workloads.calls) != 1 {
		t.Fatalf("idempotent kind re-provision created=%v calls=%d", createdAgain, len(workloads.calls))
	}
}

func TestProvisionResourceRejectsMissingDigest(t *testing.T) {
	repository := newSandboxRepositoryFake()
	namespaces := &namespaceManagerFake{}
	service := testSandboxService(repository, namespaces)
	service.Workloads = &workloadFake{}
	service.Catalog = catalogFake{entry: catalog.Entry{
		Kind:      "http_api_fixture",
		Version:   "0.1.0",
		Image:     catalog.Image{Repository: "sandtrap/http-api-fixture", Tag: "0.1.0"},
		Limits:    catalog.Limits{CPURequest: "25m", CPULimit: "100m", MemoryRequest: "32Mi", MemoryLimit: "96Mi", Replicas: 1},
		Telemetry: catalog.Telemetry{Origin: "sandbox", ResourceAttributes: []string{"fixture.kind"}, Spans: []string{"fixture.work"}, Metrics: []string{"sandtrap.fixture.requests"}, Logs: []string{"log"}},
		Lifecycle: catalog.Lifecycle{Provisioner: "controller", Teardown: "namespace_delete", Ownership: "platform"},
		Admission: catalog.Admission{RequireDigest: true},
	}}
	if _, _, err := service.Create(context.Background(), "owner-1", "sbx-1", "", "create-1"); err != nil {
		t.Fatal(err)
	}
	_, _, err := service.ProvisionResource(context.Background(), "owner-1", "sbx-1", "http_api_fixture", "res-1")
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("ProvisionResource() error = %v, want ErrInvalid", err)
	}
}
