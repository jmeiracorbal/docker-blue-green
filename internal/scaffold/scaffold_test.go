package scaffold

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func find(files []File, path string) string {
	for _, f := range files {
		if f.Path == path {
			return string(f.Data)
		}
	}
	return ""
}

func TestInitializeExistingCompose(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "compose.yml")
	doc := `{
 "name":"legacy", "services":{
 "api":{"build":{"context":"./backend"},"image":"legacy-api:dev","ports":[{"target":8000,"published":"8000","protocol":"tcp"}],"depends_on":{"db":{"condition":"service_healthy"}},"env_file":["./backend/.env"],"volumes":[{"type":"bind","source":"./backend/media","target":"/app/media"}]},
 "db":{"image":"postgres:16","networks":["private"],"volumes":["dbdata:/var/lib/postgresql/data"]}
 }, "networks":{"private":{"internal":true}}, "volumes":{"dbdata":{}}
}`
	files, err := Generate(Options{EngineRef: testEngineRef,Root: root, SourcePath: source, ComposeJSON: []byte(doc), AppServices: []string{"api"}, InfrastructureServices: []string{"db"}})
	if err != nil {
		t.Fatal(err)
	}
	app := find(files, "deploy/compose.yml")
	infra := find(files, "deploy/infrastructure/compose.yml")
	if !strings.Contains(app, `"${API_IMAGE}"`) {
		t.Fatal("app image not parameterized", app)
	}
	for _, bad := range []string{"depends_on", "published:", "container_name:"} {
		if strings.Contains(app, bad) {
			t.Errorf("app contains %s", bad)
		}
	}
	for _, expected := range []string{`"8000"`, `"../backend"`, `"../backend/.env"`, `"../backend/media"`, `"${DEPLOY_NETWORK}"`, `"${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api"`} {
		if !strings.Contains(app, expected) {
			t.Errorf("missing in app: %s", expected)
		}
	}
	for _, expected := range []string{"db:", "dbdata:", `"${PROJECT_NAME}-infrastructure"`, `"${DEPLOY_NETWORK}"`, "external: true"} {
		if !strings.Contains(infra, expected) {
			t.Errorf("missing in infra: %s", expected)
		}
	}
	if strings.Contains(infra, "api:") {
		t.Fatal("app leaked into infrastructure")
	}
	env := find(files, ".env.example")
	for _, required := range []string{"PROJECT_NAME=", "DEPLOYMENT_SLOT=", "API_IMAGE=", "DEPLOY_NETWORK=", "CADDY_IMAGE=", "CADDY_ACME_EMAIL=", "HTTP_PORT=", "HTTPS_PORT="} {
		if !strings.Contains(env, required) {
			t.Errorf("missing key %s", required)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(env), "\n") {
		if !strings.HasSuffix(line, "=") {
			t.Errorf("example has a value: %s", line)
		}
	}
	if err := Write(root, files); err != nil {
		t.Fatal(err)
	}
	if err := Write(root, files); err != nil {
		t.Fatalf("not idempotent: %v", err)
	}
}

func TestNoSourceGeneratesBasicScaffold(t *testing.T) {
	files, err := Generate(Options{EngineRef: testEngineRef,})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 6 {
		t.Fatalf("got %d files", len(files))
	}
	if !strings.Contains(find(files, "deploy/compose.yml"), "${APPLICATION_IMAGE}") {
		t.Fatal("missing default app")
	}
	if !strings.Contains(find(files, "deploy/compose.yml"), "ingress: []") { t.Fatal("missing Compose ingress declaration") }
	if strings.Contains(find(files, "deploy/infrastructure/compose.yml"), "caddy:") {
        t.Fatal("project scaffold must not create a Caddy service")
    }
}

func TestClassificationRequiresAllServices(t *testing.T) {
	_, err := Generate(Options{EngineRef: testEngineRef,ComposeJSON: []byte(`{"services":{"api":{},"db":{}}}`), AppServices: []string{"api"}, Input: strings.NewReader("")})
	if err == nil || !strings.Contains(err.Error(), "db") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestInteractiveClassification(t *testing.T) {
	var prompts bytes.Buffer
	classes, err := classify([]string{"api", "db"}, nil, nil, strings.NewReader("a\ni\n"), &prompts)
	if err != nil {
		t.Fatal(err)
	}
	if classes["api"] != "app" || classes["db"] != "infra" {
		t.Fatal(classes)
	}
	if !strings.Contains(prompts.String(), "Service api") {
		t.Fatal("missing prompt")
	}
}

func TestSharedVolumeRejected(t *testing.T) {
	doc := []byte(`{"services":{"api":{"volumes":["data:/app"]},"db":{"volumes":["data:/data"]}},"volumes":{"data":{}}}`)
	_, err := Generate(Options{EngineRef: testEngineRef,ComposeJSON: doc, AppServices: []string{"api"}, InfrastructureServices: []string{"db"}})
	if err == nil || !strings.Contains(err.Error(), "volume") {
		t.Fatalf("expected shared volume error, got %v", err)
	}
}

func TestNoOverwrite(t *testing.T) {
	root := t.TempDir()
	files := emptyScaffold()
	if err := os.MkdirAll(filepath.Join(root, "deploy"), 0755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "deploy", "compose.yml")
	if err := os.WriteFile(target, []byte("custom"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Write(root, files); err == nil {
		t.Fatal("must reject divergent file")
	}
	if _, err := os.Stat(filepath.Join(root, ".env.example")); !os.IsNotExist(err) {
		t.Fatal("partial write occurred")
	}
}

func TestDefaultsRejected(t *testing.T) {
	doc := []byte(`{"services":{"api":{"image":"${IMAGE:-latest}"}}}`)
	_, err := Generate(Options{EngineRef: testEngineRef,ComposeJSON: doc, AppServices: []string{"api"}})
	if err == nil || !strings.Contains(err.Error(), "interpolation") {
		t.Fatalf("expected default detection, got %v", err)
	}
}

func TestHostNetworkRejected(t *testing.T) {
	doc := []byte(`{"services":{"api":{"network_mode":"host"}}}`)
	_, err := Generate(Options{EngineRef: testEngineRef,ComposeJSON: doc, AppServices: []string{"api"}})
	if err == nil || !strings.Contains(err.Error(), "network_mode") {
		t.Fatalf("expected network error, got %v", err)
	}
}

func TestFindSourceAmbiguity(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"compose.yml", "docker-compose.yml"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("services: {}"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := FindSource(root, ""); err == nil {
		t.Fatal("expected ambiguity error")
	}
}

func TestPublishedWorkflowUsesProjectContract(t *testing.T) {
    files,err:=Generate(Options{EngineRef: testEngineRef,})
    if err!=nil{t.Fatal(err)}
    workflow:=find(files,".github/workflows/release.yml")
    for _,expected:=range []string{
        "on:", "types: [published]",
        "secrets.GITHUB_TOKEN","secrets.SERVER_SSH_PRIVATE_KEY",
        "secrets.OCI_REGISTRY_PULL_TOKEN","secrets.OCI_REGISTRY_PULL_USERNAME",
        "github.event.release.tag_name",
        "uses: ./.github/workflows/blue-green.yml",
        "secrets: inherit",
        "docker-blue-green/.github/workflows/publish-images.yml@",
        "docker-blue-green/.github/workflows/deploy-remote.yml@",
        "engine_ref:",
    } {
        if !strings.Contains(workflow,expected){t.Errorf("missing %q in workflow",expected)}
    }
    for _,obsolete:=range []string{
        "vars.","oci_registry_host:","oci_registry_repository:","oci_registry_username:",
        "deploy_host:","deploy_user:","deploy_port:","deploy_ssh_known_hosts:",
        "DEPLOY_ENV","DEPLOY_SSH_PRIVATE_KEY",
    } {
        if strings.Contains(workflow,obsolete){t.Errorf("workflow still duplicates %q",obsolete)}
    }
    if strings.Contains(workflow,"@main"){t.Fatal("reusable workflows must use immutable commits")}
    engine:=regexp.MustCompile(`engine_ref: ([0-9a-f]{40})`)
    refs:=engine.FindAllStringSubmatch(workflow,-1)
    if len(refs)!=2 || refs[0][1]!=refs[1][1] {
        t.Fatalf("publishing and deployment must use the same immutable engine: %v",refs)
    }
    pinned:=strings.Count(workflow,"@"+refs[0][1])
    if pinned!=2{t.Fatalf("reusable workflows must use the same pinned engine; got %d",pinned)}
    if !strings.Contains(workflow,"  publish:\n    needs: validate") {
        t.Fatal("release publication must require successful Blue-Green validation")
    }
}

func TestGeneratedRequiredBlueGreenWorkflowAndCIEnv(t *testing.T) {
    files,err:=Generate(Options{EngineRef: testEngineRef,})
    if err!=nil{t.Fatal(err)}
    workflow:=find(files,".github/workflows/blue-green.yml")
    for _,expected:=range []string{
        "name: blue-green",
        "  pull_request:",
        "  push:",
        "  merge_group:",
        "    needs: [validate, repository-secrets]",
        "    if: ${{ always() }}",
        "    name: blue-green",
        "    name: repository-secrets",
        "HAS_SERVER_SSH_PRIVATE_KEY: ${{ secrets.SERVER_SSH_PRIVATE_KEY != '' }}",
        "validate-consumer.yml@",
        "engine_ref:",
    } {
        if !strings.Contains(workflow,expected){t.Errorf("generated workflow lacks %q",expected)}
    }
    if strings.Contains(workflow,"@main"){t.Fatal("workflow must pin a revision")}
    env:=find(files,".github/blue-green.env")
    for _,expected:=range []string{"PROJECT_NAME=bluegreen-ci","DEPLOY_NETWORK=bluegreen-ci-edge","APPLICATION_IMAGE=ghcr.io/example/bluegreen-ci:validation","APPLICATION_PORT=8080"}{
        if !strings.Contains(env,expected){t.Errorf("missing CI-only config %s",expected)}
    }
    if strings.Contains(env,"SECRET_KEY="){t.Fatal("CI environment must not include credential values")}
    root:=t.TempDir()
    if err:=Write(root,files);err!=nil{t.Fatal(err)}
    if err:=Write(root,files);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(root,".github","workflows","blue-green.yml"),[]byte("changed"),0644);err!=nil{t.Fatal(err)}
    if err:=Write(root,files);err==nil{t.Fatal("generated workflow unexpectedly overwritten")}
}

func TestOCIReusableWorkflowAllowsPackagePublication(t *testing.T){
    content,err:=os.ReadFile(filepath.Join("..","..",".github","workflows","publish-images.yml"))
    if err!=nil{t.Fatal(err)}
    if !strings.Contains(string(content),"  publish:\n    needs: discover\n    permissions:\n      contents: read\n      packages: write\n"){
        t.Fatal("reusable publisher must request packages: write for GITHUB_TOKEN")
    }
}

func TestOCIReusableWorkflowDelegatesBuildValidationToCLI(t *testing.T){
    content,err:=os.ReadFile(filepath.Join("..","..",".github","workflows","publish-images.yml"))
    if err!=nil{t.Fatal(err)}
    workflow:=string(content)
    if !strings.Contains(workflow,"config build-matrix --dir ."){
        t.Fatal("build targets must come from the CLI")
    }
    for _,forbidden:=range []string{"realpath","GITHUB_WORKSPACE","deploy/${{ matrix.context }}"}{
        if strings.Contains(workflow,forbidden){
            t.Fatalf("path validation must not be reimplemented in the workflow: %s",forbidden)
        }
    }
}

func TestGeneratedRepositorySecretCheckDoesNotReceiveValues(t *testing.T) {
    files,err:=Generate(Options{EngineRef: testEngineRef,})
    if err!=nil{t.Fatal(err)}
    workflow:=find(files,".github/workflows/blue-green.yml")
    for _,name:=range []string{"SERVER_SSH_PRIVATE_KEY","OCI_REGISTRY_PULL_USERNAME","OCI_REGISTRY_PULL_TOKEN"}{
        check:="secrets."+name+" != ''"
        if !strings.Contains(workflow,check){t.Fatalf("required secret presence expression absent: %s",name)}
        if strings.Contains(workflow,"${{ secrets."+name+" }}"){t.Fatalf("secret value passed to runner: %s",name)}
    }
    if !strings.Contains(workflow,"needs: [validate, repository-secrets]")||
        !strings.Contains(workflow,"REPOSITORY_SECRETS_RESULT"){
        t.Fatal("secret validation does not affect the mandatory check")
    }
    release:=find(files,".github/workflows/release.yml")
    if !strings.Contains(release,"uses: ./.github/workflows/blue-green.yml")||
        !strings.Contains(release,"needs: validate") {
        t.Fatal("releases do not reuse the mandatory repository-secret gate")
    }
}

func TestRebasePathsRewritesBareBuildContexts(t *testing.T) {
	doc := map[string]any{"services": map[string]any{
		"bare":    map[string]any{"build": map[string]any{"context": "backend"}},
		"short":   map[string]any{"build": "backend"},
		"dotted":  map[string]any{"build": map[string]any{"context": "./web"}},
		"root":    map[string]any{"build": map[string]any{"context": "."}},
		"default": map[string]any{"build": map[string]any{"dockerfile": "docker/Dockerfile"}},
		"volumes": map[string]any{"volumes": []any{"data:/var/lib/data", "./conf:/etc/conf"}},
	}}
	if err := rebasePaths(doc, "/project/compose.yml", "/project/deploy"); err != nil { t.Fatal(err) }
	services := doc["services"].(map[string]any)
	context := func(name string) any {
		if build, ok := services[name].(map[string]any)["build"].(map[string]any); ok {
			return build["context"]
		}
		return services[name].(map[string]any)["build"]
	}
	for name, want := range map[string]string{
		"bare": "../backend", "short": "../backend", "dotted": "../web", "root": "..",
		"default": "..",
	} {
		if got := context(name); got != want {
			t.Errorf("%s: context = %v, want %s", name, got, want)
		}
	}
	volumes := services["volumes"].(map[string]any)["volumes"].([]any)
	if volumes[0] != "data:/var/lib/data" || volumes[1] != "../conf:/etc/conf" {
		t.Errorf("a named volume must stay a name and a bind source must be rebased: %v", volumes)
	}
}

func TestRebaseRejectsUnsupportedBuildContexts(t *testing.T) {
	for _, path := range []string{"https://example.org/app.git", "git@host:org/app.git", "github.com/org/app", "${APP_DIR}", "$APP_DIR", "/tmp/app"} {
		doc := map[string]any{"services": map[string]any{"app": map[string]any{"build": path}}}
		if err := rebasePaths(doc, "/project/compose.yml", "/project/deploy"); err == nil {
			t.Errorf("accepted unsupported build context %q", path)
		}
	}
}

func TestInfrastructureBuildGetsTheReleaseImageAndKeepsItsContext(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "compose.yml")
	doc := `{
 "name":"legacy", "services":{
 "api":{"build":{"context":"./backend"},"ports":[{"target":8000,"published":"8000","protocol":"tcp"}]},
 "schema":{"build":{"context":"./database","target":"schema"},"image":"legacy-schema:dev"},
 "db":{"image":"postgres:16"}
 }
}`
	files, err := Generate(Options{EngineRef: testEngineRef, Root: root, SourcePath: source, ComposeJSON: []byte(doc),
		AppServices: []string{"api"}, InfrastructureServices: []string{"db", "schema"}})
	if err != nil {
		t.Fatal(err)
	}
	infra := find(files, "deploy/infrastructure/compose.yml")
	for _, expected := range []string{`"${SCHEMA_IMAGE}"`, `"../../database"`, `target: "schema"`, "postgres:16"} {
		if !strings.Contains(infra, expected) {
			t.Errorf("missing in infrastructure: %s\n%s", expected, infra)
		}
	}
	if strings.Contains(infra, "legacy-schema:dev") || strings.Contains(infra, "${DB_IMAGE}") {
		t.Fatalf("only built services take the release image:\n%s", infra)
	}
}
