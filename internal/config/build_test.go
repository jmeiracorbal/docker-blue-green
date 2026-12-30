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
	items, err := InspectBuilds(root, data, true)
	if err != nil || len(items) != 3 || len(items[0].Issues) == 0 || len(items[1].Issues) == 0 || len(items[2].Issues) != 0 {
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

func TestBuildTargetsRequireEveryApplicationService(t *testing.T) {
	root := buildProject(t, "services:\n  web:\n    build: ..\n  worker:\n    image: worker:latest\n", "Dockerfile")
	if _, err := BuildTargets(root); err == nil || !strings.Contains(err.Error(), "worker") || !strings.Contains(err.Error(), "no build definition") {
		t.Fatalf("publication accepted an incomplete image set: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, "deploy", "compose.yml"))
	if err != nil { t.Fatal(err) }
	// An unfinished scaffold can be adopted before it is publishable.
	if err := ValidateBuildContexts(root, data); err != nil { t.Fatal(err) }
}

func TestBuildTargetsRejectBuildArguments(t *testing.T) {
	for _, args := range []string{"{SITE_URL: x}", "[SITE_URL]", "invalid"} {
		root := buildProject(t, "services:\n  web:\n    build:\n      context: ..\n      args: "+args+"\n", "Dockerfile")
		if _, err := BuildTargets(root); err == nil || !strings.Contains(err.Error(), "build.args") {
			t.Errorf("publication accepted unsupported build args %q: %v", args, err)
		}
		data, err := os.ReadFile(filepath.Join(root, "deploy", "compose.yml"))
		if err != nil { t.Fatal(err) }
		if err := ValidateBuildContexts(root, data); err == nil || !strings.Contains(err.Error(), "build.args") {
			t.Errorf("init accepted unsupported build args %q: %v", args, err)
		}
	}
	for _, args := range []string{"{}", "[]"} {
		root := buildProject(t, "services:\n  web:\n    build:\n      context: ..\n      args: "+args+"\n", "Dockerfile")
		if _, err := BuildTargets(root); err != nil { t.Fatal(err) }
	}
}

func infrastructureProject(t *testing.T, app, infra string, files ...string) string {
	t.Helper()
	root := buildProject(t, app, files...)
	dir := filepath.Join(root, "deploy", "infrastructure")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yml"), []byte(infra), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

const appBuildCompose = "services:\n  api:\n    build: ../backend\n"

func TestBuildTargetsIncludeInfrastructureBuildsRelativeToTheirCompose(t *testing.T) {
	root := infrastructureProject(t, appBuildCompose, `services:
  postgres:
    image: postgres:17-alpine
  migrate:
    image: ${MIGRATE_IMAGE}
    build: ../../database
`, "backend/Dockerfile", "database/Dockerfile")
	targets, err := BuildTargets(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 ||
		targets[0] != (BuildTarget{Service: "api", Context: "backend", Dockerfile: "backend/Dockerfile"}) ||
		targets[1] != (BuildTarget{Service: "migrate", Context: "database", Dockerfile: "database/Dockerfile"}) {
		t.Fatalf("unexpected targets: %+v", targets)
	}
}

func TestInfrastructureServicesWithoutBuildAreNotPublished(t *testing.T) {
	root := infrastructureProject(t, appBuildCompose, "services:\n  postgres:\n    image: postgres:17-alpine\n", "backend/Dockerfile")
	targets, err := BuildTargets(root)
	if err != nil || len(targets) != 1 || targets[0].Service != "api" {
		t.Fatalf("a service that only names an image must not be built: %+v %v", targets, err)
	}
}

func TestInfrastructureBuildContextIsResolvedFromItsOwnDirectory(t *testing.T) {
	root := infrastructureProject(t, appBuildCompose, "services:\n  migrate:\n    build: database\n", "backend/Dockerfile", "database/Dockerfile")
	_, err := BuildTargets(root)
	if err == nil || !strings.Contains(err.Error(), "build context does not exist") {
		t.Fatalf("a context written relative to deploy/ must not resolve for infrastructure: %v", err)
	}
	inspections, inspectErr := InspectInfrastructureBuilds(root, []byte("services:\n  migrate:\n    build: database\n"))
	if inspectErr != nil || len(inspections) != 1 || len(inspections[0].Issues) != 1 ||
		!strings.Contains(inspections[0].Issues[0].Fix, `write "../../database"`) {
		t.Fatalf("the fix must name the path relative to deploy/infrastructure/: %+v %v", inspections, inspectErr)
	}
}

func TestInfrastructureAndApplicationServicesCannotShareAName(t *testing.T) {
	root := infrastructureProject(t, appBuildCompose, "services:\n  api:\n    image: ${API_IMAGE}\n    build: ../../backend\n", "backend/Dockerfile")
	if _, err := BuildTargets(root); err == nil || !strings.Contains(err.Error(), "same name") {
		t.Fatalf("expected a name collision: %v", err)
	}
	if err := (Document{Version: CurrentVersion}).ValidateInfrastructureServices(root); err == nil || !strings.Contains(err.Error(), "same name") {
		t.Fatalf("validation must report the collision: %v", err)
	}
}

func TestInfrastructureBuildMustUseTheReleaseImageVariable(t *testing.T) {
	for _, image := range []string{"", "image: ghcr.io/acme/migrate:1"} {
		root := infrastructureProject(t, appBuildCompose, "services:\n  migrate:\n    build: ../../database\n    "+image+"\n", "backend/Dockerfile", "database/Dockerfile")
		if err := (Document{Version: CurrentVersion}).ValidateInfrastructureServices(root); err == nil || !strings.Contains(err.Error(), "${MIGRATE_IMAGE}") {
			t.Fatalf("image %q: expected the release variable to be required: %v", image, err)
		}
	}
	root := infrastructureProject(t, appBuildCompose, "services:\n  migrate:\n    image: ${MIGRATE_IMAGE}\n    build: ../../database\n", "backend/Dockerfile", "database/Dockerfile")
	if err := (Document{Version: CurrentVersion}).ValidateInfrastructureServices(root); err != nil {
		t.Fatal(err)
	}
}

func TestInfrastructureBuildRejectsBuildArguments(t *testing.T) {
	root := infrastructureProject(t, appBuildCompose, "services:\n  migrate:\n    image: ${MIGRATE_IMAGE}\n    build:\n      context: ../../database\n      args:\n        TOKEN: x\n", "backend/Dockerfile", "database/Dockerfile")
	if _, err := BuildTargets(root); err == nil || !strings.Contains(err.Error(), "build.args") {
		t.Fatalf("expected build.args to be rejected: %v", err)
	}
}

func TestReleaseImagesCoverBuiltInfrastructure(t *testing.T) {
	root := infrastructureProject(t, appBuildCompose, "services:\n  migrate:\n    image: ${MIGRATE_IMAGE}\n    build: ../../database\n", "backend/Dockerfile", "database/Dockerfile")
	cfg := Document{Version: CurrentVersion}
	if err := cfg.ValidateReleaseImages(root, map[string]string{"api": "x"}); err == nil || !strings.Contains(err.Error(), `"migrate"`) {
		t.Fatalf("a release lacking the infrastructure image must be rejected: %v", err)
	}
	if err := cfg.ValidateReleaseImages(root, map[string]string{"api": "x", "migrate": "y"}); err != nil {
		t.Fatal(err)
	}
}
