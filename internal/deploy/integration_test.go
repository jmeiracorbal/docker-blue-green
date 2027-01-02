package deploy

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

    "github.com/jmeiracorbal/docker-blue-green/internal/hostscope"
    "github.com/jmeiracorbal/docker-blue-green/internal/openbao"
)

// TestLiveBlueGreen runs on a Docker-enabled CI runner. It uses isolated networks,
// temporary volumes and public test images; it needs no real deployment secrets.
func TestLiveBlueGreen(t *testing.T) {
	if os.Getenv("BLUEGREEN_DOCKER_INTEGRATION") != "1" {
		t.Skip("Docker integration not requested")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "docker", "info").CombinedOutput(); err != nil {
		t.Fatalf("Docker unavailable: %s: %v", out, err)
	}
	for _, img := range []string{"nginx:1.27-alpine", "caddy:2.10-alpine"} {
		if out, err := exec.CommandContext(ctx, "docker", "pull", img).CombinedOutput(); err != nil {
			t.Fatalf("pull %s: %s: %v", img, out, err)
		}
	}
	dig, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{index .RepoDigests 0}}", "nginx:1.27-alpine").Output()
	if err != nil {
		t.Fatal(err)
	}
	appImage := strings.TrimSpace(string(dig))
	if _,_,err:=parseImageReference(appImage);err!=nil {
		t.Fatalf("expected a pinned image digest: %s", appImage)
	}
	root := t.TempDir()
	id := strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(filepath.Base(root), "TestLiveBlueGreen"), "-", ""))
	if len(id) > 8 {
		id = id[:8]
	}
	name := "it" + id
	listen, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpsPort := listen.Addr().(*net.TCPAddr).Port
	listen.Close()
	listen, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpPort := listen.Addr().(*net.TCPAddr).Port
	listen.Close()
	root = filepath.Join(root, name)
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEPLOY_NETWORK", name+"-edge")
	t.Setenv("CADDY_IMAGE", "caddy:2.10-alpine")
	t.Setenv("CADDY_ACME_EMAIL", "test@example.invalid")
	t.Setenv("HTTP_PORT", fmt.Sprint(httpPort))
	t.Setenv("HTTPS_PORT", fmt.Sprint(httpsPort))
	t.Setenv("APPLICATION_PORT", "80")
	paths := map[string]string{
		"deploy/compose.yml": `name: "${PROJECT_NAME}-${DEPLOYMENT_SLOT}"
services:
  app:
    image: "${APP_IMAGE}"
    healthcheck:
      test: ["CMD-SHELL", "wget -q -O /dev/null http://127.0.0.1:80/"]
      interval: 2s
      retries: 15
      start_period: 5s
    networks:
      edge:
        aliases:
          - "${PROJECT_NAME}-${DEPLOYMENT_SLOT}-app"
networks:
  edge:
    external: true
    name: "${DEPLOY_NETWORK}"

x-bluegreen:
  ingress:
    - host: app.localhost
      service: app
      port: 80
`,
	}
	for p, s := range paths {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(s), 0644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PROJECT_NAME", name)
    configYAML:=fmt.Sprintf("version: 2\nproject: %s\nopenbao:\n  binding: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n  mount: kv\n  secrets:\n    - service: app\n      name: database_password\n      path: db\n      field: password\n",name)
    // Exercise both lifecycle phases against a real, digest-pinned application
    // container. nginx -v and nginx -t are harmless framework-neutral probes.
    configYAML += "lifecycle:\n  before_start:\n    - service: app\n      entrypoint: nginx\n      args: [-v]\n      timeout_seconds: 30\n  before_switch:\n    - service: app\n      entrypoint: nginx\n      args: [-t]\n      timeout_seconds: 30\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","bluegreen.yml"),[]byte(configYAML),0644);err!=nil{t.Fatal(err)}
	secretVersion := 1
	c := Controller{Root: root, EnvFile: filepath.Join(root, ".env"), WaitTimeout: 90 * time.Second}
	c.SecretResolver = func(_ context.Context, _ string, m openbao.Manifest) ([]openbao.Resolved,error) {
		return []openbao.Resolved{{Reference:m.Secrets[0], Version:secretVersion, Data:[]byte(fmt.Sprintf("password-v%d",secretVersion))}},nil
	}
	release := Release{Project: name, Version: "v1", Images: map[string]string{"app": appImage}, Routes: []Route{{Host: "app.localhost", Service: "app", Port: 80}}}
	t.Cleanup(func() {
        // Never tear down a foreign Edge if provisioning was rejected.
        if _,err:=hostscope.Verify(context.Background(),filepath.Dir(root),ExecRunner{});err!=nil{return}
        defer removeTestHostBinding(t,root)
		for _, slot := range []string{"blue", "green"} {
			env := c.environment(release, slot)
			_ = ExecRunner{}.Run(context.Background(), root, env, "docker", "compose", "--env-file", c.EnvFile, "-f", filepath.Join(root, "deploy/compose.yml"), "down", "--remove-orphans")
		}
		_ = ExecRunner{}.Run(context.Background(), root, c.environment(release, "blue"), "docker", "compose", "--env-file", filepath.Join(filepath.Dir(root), "edge", ".env"), "-f", filepath.Join(filepath.Dir(root), "edge", "compose.yml"), "down", "--volumes", "--remove-orphans")
	})
    prepareTestEdge(t,root,ExecRunner{})
    registerTestProject(t,root)
	if err := c.Deploy(ctx, release); err != nil {
		t.Fatalf("deploy v1: %v", err)
	}
	probe := func() {
		t.Helper()
		client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{ServerName: "app.localhost", InsecureSkipVerify: true}}}
		defer client.CloseIdleConnections()
		url := fmt.Sprintf("https://127.0.0.1:%d/", httpsPort)
		deadline := time.Now().Add(30 * time.Second)
		var lastErr error
		for time.Now().Before(deadline) {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			req.Host = "app.localhost"
			response, err := client.Do(req)
			if err == nil {
				response.Body.Close()
				if response.StatusCode == 200 {
					return
				}
				lastErr = fmt.Errorf("status %d", response.StatusCode)
			} else {
				lastErr = err
			}
			time.Sleep(700 * time.Millisecond)
		}
		t.Fatalf("HTTPS route never became ready: %v", lastErr)
	}
	probe()
	checkSlotSecret := func(slot, want string) {
		t.Helper()
		result, err := exec.CommandContext(ctx, "docker", "ps", "-q",
			"--filter", "label=com.docker.compose.project="+name+"-"+slot,
			"--filter", "label=com.docker.compose.service=app").Output()
		if err != nil { t.Fatal(err) }
		id := strings.TrimSpace(string(result))
		if id == "" { t.Fatalf("missing %s container", slot) }
		value, err := exec.CommandContext(ctx, "docker", "exec", id, "cat", "/run/secrets/database_password").Output()
		if err != nil || string(value)!=want { t.Fatalf("%s mounted secret: %q: %v", slot, value, err) }
	}
	checkSlotSecret("blue", "password-v1")
	secretVersion=2
	release.Version = "v2"
	if err := c.Deploy(ctx, release); err != nil {
		t.Fatalf("deploy v2: %v", err)
	}
	probe()
	checkSlotSecret("green", "password-v2")

	// Model a host upgraded from the pre-bundle engine: the old state
	// recorded the release and secret revision hashes, but no bundle IDs.
	// Export exact, independently held archives before removing those bundles.
	stateDir := filepath.Join(root, ".bluegreen")
	historical, err := readState(stateDir)
	if err != nil { t.Fatal(err) }
	activeRoot, err := bundleDirectory(root, historical.ActiveBundle)
	if err != nil { t.Fatal(err) }
	previousRoot, err := bundleDirectory(root, historical.PreviousBundle)
	if err != nil { t.Fatal(err) }
	migration := Migration{
		Project: name,
		Active: archiveForMigration(t, activeRoot, historical.ActiveVersion),
		Previous: archiveForMigration(t, previousRoot, historical.PreviousVersion),
	}
	historical.ActiveHash = releaseHashForRevision(Release{Project:name, Version:historical.ActiveVersion, Images:historical.ActiveImages, Routes:historical.ActiveRoutes}, historical.ActiveSecretRevision)
	historical.PreviousHash = releaseHashForRevision(Release{Project:name, Version:historical.PreviousVersion, Images:historical.PreviousImages, Routes:historical.PreviousRoutes}, historical.PreviousSecretRevision)
	historical.ActiveBundle, historical.PreviousBundle = "", ""
	historical.ActiveImageEvidenceVersion,historical.PreviousImageEvidenceVersion=historicalImageEvidenceVersion,historicalImageEvidenceVersion
	historical.ActiveExternalImages,historical.PreviousExternalImages=nil,nil
	historical.ImageInventory=nil
	if err := saveState(stateDir, historical); err != nil { t.Fatal(err) }
	if err := removePreparedBundle(filepath.Join(stateDir, "bundles")); err != nil { t.Fatal(err) }
	containerIDs := func() string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "docker", "ps", "-q", "--filter", "label=com.docker.compose.service=app").Output()
		if err != nil { t.Fatal(err) }
		return string(out)
	}
	beforeIDs := containerIDs()
	beforeRoute, err := os.ReadFile(routeFile(root, name))
	if err != nil { t.Fatal(err) }
	if err := c.Migrate(ctx, migration); err != nil { t.Fatalf("migrate live legacy slots: %v", err) }
	if err := c.Migrate(ctx, migration); err != nil { t.Fatalf("retry live migration: %v", err) }
	if beforeIDs != containerIDs() { t.Fatal("migration recreated running containers") }
	afterRoute, err := os.ReadFile(routeFile(root, name))
	if err != nil || string(beforeRoute) != string(afterRoute) { t.Fatal("migration changed Edge routing") }
	probe()
	checkSlotSecret("blue", "password-v1")
	checkSlotSecret("green", "password-v2")
	secretVersion=3
	if err:=c.ReconcileSecrets(ctx,name);err==nil||!strings.Contains(err.Error(),"historical release requires a new deployment"){
		t.Fatalf("historical contract was executed during secret reconciliation: %v",err)
	}
	checkSlotSecret("green","password-v2")
	// Publish a current release before permitting automatic execution.
	secretVersion=2
	release.Version="v3"
	if err:=c.Deploy(ctx,release);err!=nil{t.Fatalf("deploy current contract: %v",err)}
	// Reusing blue with the same application image must mount v2, not
	// the original v1 snapshot. Check before automatic rotation as well.
	checkSlotSecret("blue","password-v2")
	secretVersion=3
	if err := c.ReconcileSecrets(ctx, name); err != nil {
		t.Fatalf("reconcile changed credentials: %v", err)
	}
	probe()
	checkSlotSecret("green", "password-v3")
	if err := c.Rollback(ctx, name); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	probe()
	checkSlotSecret("blue", "password-v2")

	// Simulate a process interrupted after a real rollback reload but before
	// state confirmation. Also model a restored file whose content already
	// matches the committed route while the running Caddy config is stale.
	committed, err := readState(stateDir)
	if err != nil { t.Fatal(err) }
	originalRoute, err := os.ReadFile(routeFile(root, name))
	if err != nil { t.Fatal(err) }
	interrupted := committed
	interrupted.Phase = phaseSwitching
	interrupted.Pending = &transition{Operation:operationRollback, Target:committed.previous(name)}
	if err := saveState(stateDir, interrupted); err != nil { t.Fatal(err) }
	target := interrupted.Pending.Target
	if err := c.defaults().setRoutes(ctx, root, target.Release, target.Slot, target.Release.Routes); err != nil { t.Fatal(err) }
	assertLiveRoute := func(slot string) {
		t.Helper()
		edgeRoot := filepath.Join(filepath.Dir(root), "edge")
		out, err := exec.CommandContext(ctx, "docker", "compose", "--env-file", filepath.Join(edgeRoot, ".env"), "-f", filepath.Join(edgeRoot, "compose.yml"),
			"exec", "-T", "caddy", "wget", "-q", "-O", "-", "http://127.0.0.1:2019/config/").CombinedOutput()
		if err != nil || !strings.Contains(string(out), name+"-"+slot+"-app:80") {
			t.Fatalf("live Caddy configuration does not target %s: %v",slot,err)
		}
	}
	assertLiveRoute(committed.PreviousSlot)
	if err := os.WriteFile(routeFile(root,name),originalRoute,0644); err != nil { t.Fatal(err) }
	assertLiveRoute(committed.PreviousSlot)
	if err := c.Recover(ctx,name); err != nil { t.Fatalf("recover live interrupted rollback: %v",err) }
	assertLiveRoute(committed.ActiveSlot)
	stable,err:=readState(stateDir)
	if err!=nil || stable.Pending!=nil || stable.ActiveHash!=committed.ActiveHash || stable.PreviousHash!=committed.PreviousHash {
		t.Fatalf("recovery changed retained history: %+v %v",stable,err)
	}
	probe()

	// Reuse the inactive slot for a new immutable release and fail its
	// final hook after real Compose startup. The old rollback must no
	// longer be advertised; explicit recovery removes only that slot.
	badConfig:=strings.Replace(configYAML,"entrypoint: nginx\n      args: [-t]","entrypoint: /bin/false\n      args: []",1)
	if badConfig==configYAML { t.Fatal("missing lifecycle hook fixture") }
	if err:=os.WriteFile(filepath.Join(root,"deploy","bluegreen.yml"),[]byte(badConfig),0644);err!=nil{t.Fatal(err)}
	release.Version="v4"
	if err:=c.Deploy(ctx,release);err==nil || !strings.Contains(err.Error(),"before_switch") { t.Fatalf("expected failed final lifecycle hook: %v",err) }
	failed,err:=readState(stateDir)
	if err!=nil || failed.Pending==nil || failed.PreviousVersion!="" || failed.ActiveHash!=committed.ActiveHash {t.Fatalf("invalid failed preparation state: %+v %v",failed,err)}
	if err:=c.Recover(ctx,name);err!=nil {t.Fatalf("recover real abandoned slot: %v",err)}
	assertLiveRoute(committed.ActiveSlot)
	probe()
	checkSlotSecret(committed.ActiveSlot,"password-v2")
	remaining,err:=exec.CommandContext(ctx,"docker","ps","-aq","--filter","label=com.docker.compose.project="+name+"-"+committed.PreviousSlot).Output()
	if err!=nil || strings.TrimSpace(string(remaining))!="" {t.Fatalf("abandoned application containers remain: %s %v",remaining,err)}
	if err:=c.Rollback(ctx,name);err==nil || !strings.Contains(err.Error(),"no previous release"){t.Fatalf("unsafe rollback after failed replacement: %v",err)}
}

// removeTestHostBinding removes only the verified disposable fixture's
// daemon metadata, after its Compose resources have been removed.
func removeTestHostBinding(t *testing.T,root string){
    t.Helper()
    runner:=ExecRunner{}
    if _,err:=hostscope.Verify(context.Background(),filepath.Dir(root),runner);err!=nil{
        t.Errorf("verify fixture scope before cleanup: %v",err)
        return
    }
    if err:=runner.Run(context.Background(),root,os.Environ(),"docker","volume","rm",hostscope.VolumeName);err!=nil{
        t.Errorf("remove fixture scope: %v",err)
    }
}
