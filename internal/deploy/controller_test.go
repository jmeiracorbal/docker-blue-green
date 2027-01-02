package deploy

import (
	"context"
	"crypto/sha256"
	"fmt"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/distribution/reference"
	"gopkg.in/yaml.v3"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
    "github.com/jmeiracorbal/docker-blue-green/internal/testfixture"
    "github.com/jmeiracorbal/docker-blue-green/internal/edge"
)

type fakeRunner struct {
	calls     []string
	failOn    string
	unhealthy bool
	badIdentity bool
	infrastructureImages map[string]string
}

func (f *fakeRunner) Run(_ context.Context, _ string, _ []string, bin string, args ...string) error {
	c := bin + " " + strings.Join(args, " ")
	f.calls = append(f.calls, c)
	if f.failOn != "" && strings.Contains(c, f.failOn) {
		return errors.New("simulated command failure")
	}
	if strings.Contains(c,"/infrastructure/compose.yml")&&strings.Contains(c," up -d "){
		images,err:=fakeImageLock(args)
		if err!=nil{return err}
		f.infrastructureImages=images
	}
	return nil
}
func (f *fakeRunner) Output(_ context.Context, dir string, env []string, bin string, args ...string) (string, error) {
	if value,err,handled:=testfixture.HostScopeOutput(dir,args);handled{return value,err}
	c := bin + " " + strings.Join(args, " ")
	f.calls = append(f.calls, c)
	if f.failOn != "" && strings.Contains(c, f.failOn) {
		return "", errors.New("simulated command failure")
	}
	values := make(map[string]string)
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if ok { values[key] = value }
	}
	if strings.HasSuffix(c,"config --format json")||strings.HasSuffix(c,"config --resolve-image-digests --format json") {
		return fakeResolvedCompose(args,values)
	}
	if len(args)>0&&args[0]=="ps"{
        var project,service string
        for _,arg:=range args{
            if v,ok:=strings.CutPrefix(arg,"label=com.docker.compose.project=");ok{project=v}
            if v,ok:=strings.CutPrefix(arg,"label=com.docker.compose.service=");ok{service=v}
        }
        if project!=""&&service!=""{
            prefix:="fake-container-"
            if strings.HasSuffix(project,"-infrastructure"){prefix="fake-infrastructure-"}
            return prefix+service,nil
        }
    }
	if len(args) >= 2 && args[0] == "image" && args[1] == "ls" {
		return "", nil
	}
	if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
		_, id, ok := strings.Cut(args[len(args)-1], "@")
		if !ok { return "", errors.New("image not digest pinned") }
		return id,nil
	}
	if strings.Contains(c, "inspect --format") {
		service := strings.TrimPrefix(args[len(args)-1], "fake-container-")
		project:=values["PROJECT_NAME"]+"-"+values["DEPLOYMENT_SLOT"]
		image:=""
		if strings.HasPrefix(service,"fake-infrastructure-"){
			service=strings.TrimPrefix(service,"fake-infrastructure-")
			project=values["PROJECT_NAME"]+"-infrastructure"
			image=f.infrastructureImages[service]
		}
		if image==""{image=values[strings.ToUpper(strings.ReplaceAll(service, "-", "_"))+"_IMAGE"]}
		_, id, ok := strings.Cut(image, "@")
		if !ok { return "", errors.New("missing image environment") }
		if f.badIdentity { id = "sha256:"+strings.Repeat("f",64) }
		health := "healthy"
		if f.unhealthy { health = "unhealthy" }
		return strings.Join([]string{id,project,service,"true",health},"\t"),nil
	}
	return "", nil
}
// fakeImageLock interprets the real native Compose image override in tests.
func fakeImageLock(args []string)(map[string]string,error){
    for i,arg:=range args{
        if arg!="-f"||i+1>=len(args)||filepath.Base(args[i+1])!=infrastructureImageLockName{continue}
        raw,err:=os.ReadFile(args[i+1])
        if err!=nil{return nil,err}
        var lock struct{Services map[string]struct{Image string `json:"image"`} `json:"services"`}
        if err:=json.Unmarshal(raw,&lock);err!=nil{return nil,err}
        refs:=map[string]string{}
        for service,image:=range lock.Services{refs[service]=image.Image}
        return refs,nil
    }
    return nil,nil
}

// The test registry assigns deterministic immutable digests to tags.
// Production resolves them using Compose against a real OCI registry.
func fakeRegistryImage(raw string)(string,error){
    if canonical,_,err:=parseImageReference(raw);err==nil{return canonical,nil}
    named,err:=reference.ParseNormalizedNamed(raw)
    if err!=nil{return "",err}
    canonical,_,err:=parseImageReference(fmt.Sprintf("%s@sha256:%x",reference.TrimNamed(named).String(),sha256.Sum256([]byte(raw))))
    return canonical,err
}

// fakeResolvedCompose models the image and project fields returned by
// Compose in unit tests. Real normalization is exercised by Docker CI.
func fakeResolvedCompose(args []string,values map[string]string)(string,error){
    var path string
    for i,arg:=range args {
        if arg=="-f"&&i+1<len(args){path=args[i+1];break}
    }
    raw,err:=os.ReadFile(path)
    if err!=nil{return "",err}
    var declared struct{
        Name string `yaml:"name"`
        Services map[string]struct{
            Image string `yaml:"image"`
            Healthcheck *struct{
                Disable bool `yaml:"disable"`
                Test yaml.Node `yaml:"test"`
            } `yaml:"healthcheck"`
        } `yaml:"services"`
    }
    if err:=yaml.Unmarshal(raw,&declared);err!=nil{return "",err}
    expand:=func(value string)string{
        return os.Expand(value,func(key string)string{
            name,_,_:=strings.Cut(key,":")
            return values[name]
        })
    }
    model:=resolvedCompose{Name:expand(declared.Name),Services:map[string]resolvedService{}}
    locked,err:=fakeImageLock(args)
    if err!=nil{return "",err}
    resolve:=false
    for _,arg:=range args{if arg=="--resolve-image-digests"{resolve=true}}
    for name,svc:=range declared.Services{
        resolved:=resolvedService{Image:expand(svc.Image)}
        if image,ok:=locked[name];ok{resolved.Image=image}
        if resolve{
            resolved.Image,err=fakeRegistryImage(resolved.Image)
            if err!=nil{return "",err}
        }
        if svc.Healthcheck!=nil{
            h:=&resolvedHealthcheck{Disable:svc.Healthcheck.Disable}
            switch svc.Healthcheck.Test.Kind{
            case yaml.SequenceNode:
                if err:=svc.Healthcheck.Test.Decode(&h.Test);err!=nil{return "",err}
            case yaml.ScalarNode:
                h.Test=[]string{svc.Healthcheck.Test.Value}
            }
            resolved.Healthcheck=h
        }
        model.Services[name]=resolved
    }
    out,err:=json.Marshal(model)
    return string(out),err
}

func testRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
    t.Setenv("DEPLOY_NETWORK","bluegreen-test-edge")
    t.Setenv("CADDY_IMAGE","caddy:2.10-alpine")
    t.Setenv("CADDY_ACME_EMAIL","test@example.invalid")
    t.Setenv("HTTP_PORT","18080")
    t.Setenv("HTTPS_PORT","18443")
    prepareTestEdge(t,root,&fakeRunner{})
	for _, p := range []string{"deploy/compose.yml", "deploy/infrastructure/compose.yml", "deploy/infrastructure/caddy/Caddyfile"} {
		target := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			t.Fatal(err)
		}
        content := "services: {}\n"
        if p == "deploy/compose.yml" { content = "name: \"${PROJECT_NAME}-${DEPLOYMENT_SLOT}\"\nservices:\n  api:\n    image: \"${API_IMAGE}\"\n    healthcheck:\n      test: [\"CMD\", \"true\"]\n    networks:\n      edge:\n        aliases: [\"${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api\"]\nnetworks:\n  edge:\n    external: true\n    name: \"${DEPLOY_NETWORK}\"\nx-bluegreen:\n  ingress:\n    - host: api.example.com\n      service: api\n      port: 8000\n" }
        if err := os.WriteFile(target, []byte(content), 0644); err != nil {
            t.Fatal(err)
        }
	}
    cfg := config.Document{Version:config.CurrentVersion,Project:"demo",Routes:[]config.Route{{Host:"api.example.com",Service:"api",Port:8000}}}
    if err := testfixture.WriteDocument(root,cfg); err != nil {t.Fatal(err)}
	return root
}
func release(version string) Release {
	return Release{
		Project: "demo", Version: version,
		Images: map[string]string{"api": "ghcr.io/example/api@sha256:" + strings.Repeat("a", 64)},
		Routes: []Route{{Host: "api.example.com", Service: "api", Port: 8000}},
	}
}
func TestDeployAndRollback(t *testing.T) {
	root := testRoot(t)
	runner := &fakeRunner{}
	c := Controller{Root: root, Runner: runner}
	ctx := context.Background()
	if err := c.Deploy(ctx, release("v1")); err != nil {
		t.Fatal(err)
	}
	s, err := readState(filepath.Join(root, ".bluegreen"))
	if err != nil {
		t.Fatal(err)
	}
	if s.ActiveSlot != "blue" || s.ActiveVersion != "v1" || s.PreviousSlot != "" {
		t.Fatalf("first state: %+v", s)
	}
	contents, err := os.ReadFile(routeFile(root, "demo"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "demo-blue-api:8000") {
		t.Fatal(string(contents))
	}
	count := len(runner.calls)
	if err := c.Deploy(ctx, release("v1")); err != nil {
		t.Fatal(err)
	}
	for _,call:=range runner.calls[count:] {
        if strings.Contains(call,filepath.Join(root,"deploy","compose.yml")) {
            t.Fatal("re-deployed the unchanged application release")
        }
    }
	second := release("v2")
	second.Images["api"] = "ghcr.io/example/api@sha256:" + strings.Repeat("b", 64)
	if err := c.Deploy(ctx, second); err != nil {
		t.Fatal(err)
	}
	s, err = readState(filepath.Join(root, ".bluegreen"))
	if err != nil {
		t.Fatal(err)
	}
	if s.ActiveSlot != "green" || s.PreviousVersion != "v1" || s.PreviousImages["api"] != release("v1").Images["api"] {
		t.Fatalf("second state: %+v", s)
	}
	if err := c.Rollback(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
	contents, err = os.ReadFile(routeFile(root, "demo"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "demo-blue-api:8000") {
		t.Fatal(string(contents))
	}
	s, err = readState(filepath.Join(root, ".bluegreen"))
	if err != nil {
		t.Fatal(err)
	}
	if s.ActiveVersion != "v1" || s.PreviousVersion != "v2" {
		t.Fatalf("rollback state: %+v", s)
	}
}
func TestUnhealthyDoesNotSwitch(t *testing.T) {
	root := testRoot(t)
	runner := &fakeRunner{}
	c := Controller{Root: root, Runner: runner}
	if err := c.Deploy(context.Background(), release("v1")); err != nil {
		t.Fatal(err)
	}
	runner.unhealthy = true
	if err := c.Deploy(context.Background(), release("v2")); err == nil || !strings.Contains(err.Error(), "not healthy") {
		t.Fatalf("error: %v", err)
	}
	b, err := os.ReadFile(routeFile(root, "demo"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "demo-blue-api") {
		t.Fatal(string(b))
	}
	runner.unhealthy = false
	if err := c.Deploy(context.Background(), release("v2")); err != nil {
		t.Fatal(err)
	}
	s, err := readState(filepath.Join(root, ".bluegreen"))
	if err != nil {
		t.Fatal(err)
	}
	if s.ActiveVersion != "v2" || s.Phase != "" {
		t.Fatalf("recovery failed: %+v", s)
	}
}
func TestCaddyReloadFailureRestoresRoute(t *testing.T) {
	root := testRoot(t)
	runner := &fakeRunner{}
	c := Controller{Root: root, Runner: runner}
	if err := c.Deploy(context.Background(), release("v1")); err != nil {
		t.Fatal(err)
	}
	runner.failOn = "caddy reload"
	if err := c.Deploy(context.Background(), release("v2")); err == nil {
		t.Fatal("expected failure")
	}
	b, err := os.ReadFile(routeFile(root, "demo"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "demo-blue-api") {
		t.Fatal(string(b))
	}
	runner.failOn = ""
	if err := c.Deploy(context.Background(), release("v2")); err != nil {
		t.Fatal(err)
	}
}
func TestInvalidManifest(t *testing.T) {
	for _, r := range []Release{
		{Project: "UPPER", Version: "v1", Images: release("v1").Images, Routes: release("v1").Routes},
		{Project: "demo", Version: "v1", Images: map[string]string{"api": "foo:latest"}, Routes: release("v1").Routes},
		{Project: "demo", Version: "v1", Images: release("v1").Images, Routes: []Route{{Host: "foo {invalid}", Service: "api", Port: 80}}},
	} {
		if err := Validate(r); err == nil {
			t.Fatalf("expected invalid release: %+v", r)
		}
	}
}
func TestReadManifestTrailingData(t *testing.T) {
	p := filepath.Join(t.TempDir(), "release.json")
	if err := os.WriteFile(p, []byte(`{"project":"demo","version":"v1"} {}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseRelease(p); err == nil {
		t.Fatal("accepted trailing data")
	}
}

func TestDeployRejectsReleaseConfigurationDrift(t *testing.T) {
    root:=testRoot(t)
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    wrongProject:=release("v1")
    wrongProject.Project="different"
    if err:=c.Deploy(context.Background(),wrongProject);err==nil{t.Fatal("accepted wrong project identity")}
    wrongRoute:=release("v1")
    wrongRoute.Routes[0].Host="other.example.com"
    if err:=c.Deploy(context.Background(),wrongRoute);err==nil{t.Fatal("accepted route drift")}
    if len(runner.calls)!=0{t.Fatal("Docker was called for mismatched configuration")}
}

func TestReleaseSharedIngressIsNotAnApplicationImage(t *testing.T){
 r:=release("v1")
 r.Routes=append(r.Routes,Route{Host:"storage.example.com",Service:"rustfs",Port:9000,Shared:true})
 if err:=Validate(r);err!=nil{t.Fatal(err)}
 r.Routes[1].Shared=false
 if err:=Validate(r);err==nil{t.Fatal("accepted unversioned route as an app")}
}

func TestSharedIngressMayTargetAnInfrastructureServiceBuiltFromTheRepository(t *testing.T){
 r:=release("v1")
 r.Images["gateway"]="ghcr.io/example/gateway@sha256:"+strings.Repeat("c",64)
 r.Routes=append(r.Routes,Route{Host:"gateway.example.com",Service:"gateway",Port:4000,Shared:true})
 if err:=Validate(r);err!=nil{t.Fatal(err)}
}

func TestTwoProjectsShareOneEdgeAndPreserveIndependentRoutes(t *testing.T){
    parent:=t.TempDir()
    t.Setenv("DEPLOY_NETWORK","shared-test-edge")
    t.Setenv("CADDY_IMAGE","caddy:2.10-alpine")
    t.Setenv("CADDY_ACME_EMAIL","ci@example.invalid")
    t.Setenv("HTTP_PORT","18080")
    t.Setenv("HTTPS_PORT","18443")
    prepareTestEdge(t,filepath.Join(parent,"first"),&fakeRunner{})
    create:=func(project,host string)(Controller,Release){
        root:=filepath.Join(parent,project)
        if err:=os.MkdirAll(filepath.Join(root,"deploy"),0755);err!=nil{t.Fatal(err)}
        cfg:=config.Document{Version:config.CurrentVersion,Project:project}
        if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
        doc:="name: \"${PROJECT_NAME}-${DEPLOYMENT_SLOT}\"\nservices:\n  api:\n    image: ${API_IMAGE}\n    healthcheck:\n      test: [\"CMD\", \"true\"]\n    networks:\n      edge:\n        aliases: [\"${PROJECT_NAME}-${DEPLOYMENT_SLOT}-api\"]\nnetworks:\n  edge:\n    external: true\n    name: ${DEPLOY_NETWORK}\n"
        path:=filepath.Join(root,"deploy","compose.yml")
        if err:=os.WriteFile(path,[]byte(doc),0644);err!=nil{t.Fatal(err)}
        routes:=[]config.Route{{Host:host,Service:"api",Port:8080}}
        if err:=testfixture.SetIngress(root,routes);err!=nil{t.Fatal(err)}
        r:=Release{Project:project,Version:"v1",Images:map[string]string{"api":"ghcr.io/example/api@sha256:"+strings.Repeat("a",64)},Routes:[]Route{{Host:host,Service:"api",Port:8080}}}
        return Controller{Root:root,Runner:&fakeRunner{}},r
    }
    c1,r1:=create("first","first.example.com")
    c2,r2:=create("second","second.example.com")
    ctx:=context.Background()
    if err:=c1.Deploy(ctx,r1);err!=nil{t.Fatal(err)}
    if err:=c2.Deploy(ctx,r2);err!=nil{t.Fatal(err)}
    edgeRoot:=filepath.Join(parent,"edge")
    a,b:=filepath.Join(edgeRoot,"apps","first.caddy"),filepath.Join(edgeRoot,"apps","second.caddy")
    prior,err:=os.ReadFile(b);if err!=nil{t.Fatal(err)}
    if _,err:=os.Stat(filepath.Join(edgeRoot,"compose.yml"));err!=nil{t.Fatal(err)}
    r1.Version="v2"
    r1.Images["api"]="ghcr.io/example/api@sha256:"+strings.Repeat("b",64)
    if err:=c1.Deploy(ctx,r1);err!=nil{t.Fatal(err)}
    contents,err:=os.ReadFile(a);if err!=nil{t.Fatal(err)}
    if !strings.Contains(string(contents),"first-green-api"){t.Fatal(string(contents))}
    after,err:=os.ReadFile(b);if err!=nil{t.Fatal(err)}
    if string(prior)!=string(after){t.Fatal("unrelated project route mutated")}
    if err:=c1.Rollback(ctx,"first");err!=nil{t.Fatal(err)}
    restored,err:=os.ReadFile(a);if err!=nil{t.Fatal(err)}
    if !strings.Contains(string(restored),"first-blue-api"){t.Fatal(string(restored))}
    after,err=os.ReadFile(b);if err!=nil{t.Fatal(err)}
    if string(prior)!=string(after){t.Fatal("rollback of first project affected second")}
}

// registerTestProject registers root as a project the way the server does, so
// its environment names the project's private ingress network.
func registerTestProject(t *testing.T,root string){
    t.Helper()
    if err:=(edge.Manager{Root:edge.Root(root)}).PrepareProject(filepath.Join(root,".env"));err!=nil{t.Fatal(err)}
}
func prepareTestEdge(t *testing.T,root string,runner edge.Runner){
    t.Helper()
    settings:=map[string]string{}
    for _,key:=range []string{"DEPLOY_NETWORK","CADDY_IMAGE","CADDY_ACME_EMAIL","HTTP_PORT","HTTPS_PORT"}{settings[key]=os.Getenv(key)}
    if err:=(edge.Manager{Root:edge.Root(root),Runner:runner}).PrepareHost(context.Background(),settings);err!=nil{t.Fatal(err)}
}
