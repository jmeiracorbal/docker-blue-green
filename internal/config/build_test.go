package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildProject(t *testing.T, compose string, files ...string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "deploy", "compose.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		path := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("FROM scratch\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestBuildTargetsAcceptProjectRootAsContext(t *testing.T) {
	root := buildProject(t, "services:\n  web:\n    build:\n      context: ..\n      dockerfile: docker/Dockerfile\n", "docker/Dockerfile")
	targets, err := BuildTargets(root)
	if err != nil {
		t.Fatal(err)
	}
	want := BuildTarget{Service: "web", Context: ".", Dockerfile: "docker/Dockerfile"}
	if len(targets) != 1 || targets[0] != want {
		t.Fatalf("unexpected targets: %+v", targets)
	}
}

func TestBuildTargetsResolveRelativeToDeploymentFile(t *testing.T) {
	root := buildProject(t, `services:
  api:
    build:
      context: ../backend
      target: runtime
  web: {build: ../app/web}
  cache:
    image: redis:7
`, "backend/Dockerfile", "app/web/Dockerfile")
	targets, err := BuildTargets(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 ||
		targets[0] != (BuildTarget{Service: "api", Context: "backend", Dockerfile: "backend/Dockerfile", Target: "runtime"}) ||
		targets[1] != (BuildTarget{Service: "web", Context: "app/web", Dockerfile: "app/web/Dockerfile"}) {
		t.Fatalf("unexpected targets: %+v", targets)
	}
}

func TestBuildTargetsRejectUnsafeOrMissingPaths(t *testing.T) {
	cases := map[string]struct {
		compose string
		files   []string
	}{
		"context outside project":    {"services:\n  web:\n    build: ../..\n", []string{"Dockerfile"}},
		"absolute context":           {"services:\n  web:\n    build: /etc\n", nil},
		"dockerfile outside project": {"services:\n  web:\n    build:\n      context: ..\n      dockerfile: ../../Dockerfile\n", nil},
		"absolute dockerfile":        {"services:\n  web:\n    build:\n      context: ..\n      dockerfile: /etc/passwd\n", nil},
		"missing context":            {"services:\n  web:\n    build: ../missing\n", nil},
		"missing dockerfile":         {"services:\n  web:\n    build: ..\n", nil},
		"no build definitions":       {"services:\n  web:\n    image: nginx:1.27\n", nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := BuildTargets(buildProject(t, tc.compose, tc.files...)); err == nil {
				t.Fatal("unsafe or incomplete build definition accepted")
			}
		})
	}
}

func TestBuildTargetsRejectSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := buildProject(t, "services:\n  web:\n    build: ../link\n")
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skip("symlinks unavailable")
	}
	if _, err := BuildTargets(root); err == nil || !strings.Contains(err.Error(), "escapes project") {
		t.Fatalf("symlink escaping the project was accepted: %v", err)
	}
}

func TestBuildMatrixIsCompactJSON(t *testing.T) {
	root := buildProject(t, "services:\n  web:\n    build: ..\n", "Dockerfile")
	data, err := BuildMatrix(root)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"include":[{"service":"web","context":".","dockerfile":"Dockerfile","target":""}]}`
	if string(data) != want {
		t.Fatalf("got %s", data)
	}
}

func TestInspectBuildsReportsEveryInvalidContext(t *testing.T) {
	root := buildProject(t, "services:\n  a:\n    build: ../missing-a\n  b:\n    build: ../missing-b\n  c:\n    build: ..\n", "Dockerfile")
	data, err := os.ReadFile(filepath.Join(root, "deploy", "compose.yml"))
	if err != nil { t.Fatal(err) }
	items, err := InspectBuilds(root, data)
	if err != nil || len(items) != 3 || items[0].Err == nil || items[1].Err == nil || items[2].Err != nil {
		t.Fatalf("unexpected inspections: %+v, %v", items, err)
	}
	if _, err := BuildTargets(root); err == nil || !strings.Contains(err.Error(), "missing-a") || !strings.Contains(err.Error(), "missing-b") {
		t.Fatalf("publication did not report both errors: %v", err)
	}
}

func TestBuildTargetsRejectRemoteAndInterpolatedPaths(t *testing.T) {
	for _, value := range []string{"https://example.org/app.git", "git@host:org/app.git", "github.com/org/app", "${APP_DIR}", "$APP_DIR"} {
		root := buildProject(t, "services:\n  app:\n    build: "+value+"\n")
		if _, err := BuildTargets(root); err == nil || !strings.Contains(err.Error(), "literal relative local path") {
			t.Errorf("accepted unsupported path %q: %v", value, err)
		}
	}
}
