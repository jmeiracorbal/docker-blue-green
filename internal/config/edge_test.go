package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func edgeProject(t *testing.T, compose string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "deploy", "compose.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func composeOf(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "deploy", "compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// routable reports whether the real route validation accepts the service.
func routable(t *testing.T, root, service string) error {
	t.Helper()
	cfg := Document{Version: CurrentVersion, Routes: []Route{{Host: "app.example.org", Service: service, Port: 8000}}}
	return cfg.ValidateApplicationServices(root)
}

const edgeBase = `name: "${PROJECT_NAME}-${DEPLOYMENT_SLOT}"
# keep this comment
services:
    api:
        image: "${API_IMAGE}"
        expose:
            - "8000"
    worker:
        image: "${WORKER_IMAGE}"
`

func TestAttachEdgeServiceWiresAServiceWithImplicitNetworks(t *testing.T) {
	root := edgeProject(t, edgeBase)
	if err := routable(t, root, "api"); err == nil {
		t.Fatal("the service must not be routable before it is attached")
	}
	if err := attachTestEdge(root, "api"); err != nil {
		t.Fatal(err)
	}
	if err := routable(t, root, "api"); err != nil {
		t.Fatalf("not routable after attach: %v\n%s", err, composeOf(t, root))
	}
	got := composeOf(t, root)
	for _, want := range []string{"# keep this comment", "default: null", "bluegreen:", "${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api", "${DEPLOY_NETWORK}", "external: true"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "infrastructure") {
		t.Fatalf("infrastructure network must not appear unless declared:\n%s", got)
	}
	if !strings.Contains(got, "worker:\n        image") {
		t.Fatalf("other services must stay untouched:\n%s", got)
	}
}

func TestAttachEdgeServiceKeepsInfrastructureAccess(t *testing.T) {
	root := edgeProject(t, edgeBase+`networks:
    infrastructure:
        external: true
        name: "${PROJECT_NAME}-infrastructure_default"
`)
	if err := attachTestEdge(root, "api"); err != nil {
		t.Fatal(err)
	}
	got := composeOf(t, root)
	if !strings.Contains(got, "infrastructure: null") {
		t.Fatalf("a service on the implicit network must keep reaching infrastructure:\n%s", got)
	}
	if err := routable(t, root, "api"); err != nil {
		t.Fatal(err)
	}
}

func TestAttachEdgeServiceConvertsNetworkLists(t *testing.T) {
	root := edgeProject(t, `services:
    api:
        image: "${API_IMAGE}"
        networks: [backend, cache]
networks:
    backend: {}
    cache: {}
`)
	if err := attachTestEdge(root, "api"); err != nil {
		t.Fatal(err)
	}
	got := composeOf(t, root)
	for _, want := range []string{"backend: null", "cache: null", "bluegreen:"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if err := routable(t, root, "api"); err != nil {
		t.Fatal(err)
	}
}

func TestAttachEdgeServiceAddsAliasToAnExistingEdgeEntry(t *testing.T) {
	root := edgeProject(t, `services:
    api:
        image: "${API_IMAGE}"
        networks:
            bluegreen:
                aliases:
                    - custom
networks:
    bluegreen:
        external: true
        name: "${DEPLOY_NETWORK}"
`)
	if err := attachTestEdge(root, "api"); err != nil {
		t.Fatal(err)
	}
	got := composeOf(t, root)
	if !strings.Contains(got, "custom") || !strings.Contains(got, "${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api") {
		t.Fatalf("both aliases are required:\n%s", got)
	}
	if err := routable(t, root, "api"); err != nil {
		t.Fatal(err)
	}
}

func TestAttachEdgeServiceIsIdempotent(t *testing.T) {
	root := edgeProject(t, edgeBase)
	if err := attachTestEdge(root, "api"); err != nil {
		t.Fatal(err)
	}
	first := composeOf(t, root)
	if err := attachTestEdge(root, "api"); err != nil {
		t.Fatal(err)
	}
	if composeOf(t, root) != first {
		t.Fatalf("a second attach changed the file:\n%s", composeOf(t, root))
	}
}

func TestAttachEdgeServiceRefusesWithoutChangingTheFile(t *testing.T) {
	cases := map[string]struct{ compose, service string }{
		"unknown service": {edgeBase, "missing"},
		"network_mode":    {"services:\n    api:\n        image: x\n        network_mode: host\n", "api"},
		"no services":     {"name: x\n", "api"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := edgeProject(t, tc.compose)
			if err := attachTestEdge(root, tc.service); err == nil {
				t.Fatal("expected an error")
			}
			if composeOf(t, root) != tc.compose {
				t.Fatalf("the file must stay untouched:\n%s", composeOf(t, root))
			}
		})
	}
}

func attachTestEdge(root, service string) error {
	edit, err := ReadComposeEdit(root)
	if err != nil { return err }
	if err := edit.AttachEdgeService(service); err != nil { return err }
	prepared, err := PrepareFileUpdates(root, edit.Updates())
	if err != nil { return err }
	defer prepared.Close()
	return prepared.Commit()
}
