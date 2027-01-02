package edge

import (
 "gopkg.in/yaml.v3"
 "context"
 "errors"
 "fmt"
 "sync"
 "os"
 "path/filepath"
 "strings"
 "testing"

 "github.com/jmeiracorbal/docker-blue-green/internal/testfixture"
)
type fakeRunner struct { calls []string; fail string }
func (f *fakeRunner) Run(_ context.Context,_ string,_ []string,bin string,args ...string)error {
 s:=bin+" "+strings.Join(args," ")
 f.calls=append(f.calls,s)
 if f.fail!=""&&strings.Contains(s,f.fail){return errors.New("simulated failure")}
 return nil
}
func (f *fakeRunner) Output(_ context.Context,dir string,_ []string,_ string,args ...string)(string,error){
    if value,err,handled:=testfixture.HostScopeOutput(dir,args);handled{return value,err}
    return "",errors.New("unexpected host scope query")
}
func testManager(t *testing.T)*Manager{
 t.Helper()
 root:=filepath.Join(t.TempDir(),"edge")
 t.Setenv("DEPLOY_NETWORK","shared-edge-ci")
 t.Setenv("CADDY_IMAGE","caddy:2.10-alpine")
 t.Setenv("CADDY_ACME_EMAIL","test@example.invalid")
 t.Setenv("HTTP_PORT","18080")
 t.Setenv("HTTPS_PORT","18443")
 m:=&Manager{Root:root,Runner:&fakeRunner{}}
 settings:=map[string]string{}
 for _,key:=range settingNames{settings[key]=os.Getenv(key)}
 if err:=m.PrepareHost(context.Background(),settings);err!=nil{t.Fatal(err)}
 return m
}
func TestEnsureIsIdempotentAndCorrective(t *testing.T) {
 m:=testManager(t);ctx:=context.Background()
 if err:=m.Ensure(ctx);err!=nil{t.Fatal(err)}
 if err:=m.Ensure(ctx);err!=nil{t.Fatal(err)}
 b,err:=os.ReadFile(filepath.Join(m.Root,"Caddyfile"))
 if err!=nil{t.Fatal(err)}
 if !strings.Contains(string(b),"/etc/caddy/apps/*.caddy"){t.Fatal(string(b))}
 if err=os.WriteFile(filepath.Join(m.Root,"Caddyfile"),[]byte("broken"),0644);err!=nil{t.Fatal(err)}
 if err=m.Ensure(ctx);err!=nil{t.Fatal(err)}
 b,_=os.ReadFile(filepath.Join(m.Root,"Caddyfile"))
 if string(b)!=(caddyfile){t.Fatal("did not repair Edge base configuration")}
 t.Setenv("DEPLOY_NETWORK","another-network")
 if err=m.Ensure(ctx);err==nil{t.Fatal("adopted incompatible network")}
}
func TestMultiProjectIsolationAndCollision(t *testing.T) {
 m:=testManager(t);ctx:=context.Background()
 if err:=m.Ensure(ctx);err!=nil{t.Fatal(err)}
 if err:=m.Publish(ctx,"first","blue",[]Route{{Host:"api.example.com",Service:"api",Port:8080}});err!=nil{t.Fatal(err)}
 if err:=m.Publish(ctx,"second","blue",[]Route{{Host:"billing.example.com",Service:"api",Port:8080}});err!=nil{t.Fatal(err)}
 before,_:=os.ReadFile(m.RouteFile("second"))
 if err:=m.Publish(ctx,"first","green",[]Route{{Host:"api.example.com",Service:"api",Port:8080}});err!=nil{t.Fatal(err)}
 after,_:=os.ReadFile(m.RouteFile("second"))
 if string(before)!=string(after){t.Fatal("another project's route changed")}
 if err:=m.Publish(ctx,"third","blue",[]Route{{Host:"billing.example.com",Service:"api",Port:8080}});err==nil{t.Fatal("duplicate host accepted")}
 if err:=os.Remove(m.RouteFile("first"));err!=nil{t.Fatal(err)}
 if err:=m.Publish(ctx,"first","green",[]Route{{Host:"api.example.com",Service:"api",Port:8080}});err!=nil{t.Fatal(err)}
}
func TestFailedReloadRestoresOriginal(t *testing.T){
 m:=testManager(t);ctx:=context.Background()
 if err:=m.Ensure(ctx);err!=nil{t.Fatal(err)}
 r:=[]Route{{Host:"app.example.com",Service:"api",Port:80}}
 if err:=m.Publish(ctx,"app","blue",r);err!=nil{t.Fatal(err)}
 f:=m.Runner.(*fakeRunner)
 f.fail="caddy reload"
 if err:=m.Publish(ctx,"app","green",r);err==nil{t.Fatal("expected failure")}
 b,_:=os.ReadFile(m.RouteFile("app"))
 if !strings.Contains(string(b),"app-blue-api:80"){t.Fatal(string(b))}
}

func TestPersistentInfrastructureIngressDoesNotChangeSlots(t *testing.T) {
    m:=testManager(t)
    ctx:=context.Background()
    if err:=m.Ensure(ctx);err!=nil{t.Fatal(err)}
    routes:=[]Route{{Host:"storage.example.com",Service:"rustfs",Port:9000,Shared:true}}
    if err:=m.Publish(ctx,"demo","blue",routes);err!=nil{t.Fatal(err)}
    first,err:=os.ReadFile(m.RouteFile("demo"))
    if err!=nil{t.Fatal(err)}
    if !strings.Contains(string(first),"demo-infrastructure-rustfs:9000"){t.Fatal(string(first))}
    if err:=m.Publish(ctx,"demo","green",routes);err!=nil{t.Fatal(err)}
    second,err:=os.ReadFile(m.RouteFile("demo"))
    if err!=nil{t.Fatal(err)}
    if string(first)!=string(second){t.Fatal("persistent route changed between slots")}
}

func TestConcurrentProjectPublicationIsSerialized(t *testing.T){
    m:=testManager(t)
    if err:=m.Ensure(context.Background());err!=nil{t.Fatal(err)}
    const projects=8
    errorsByProject:=make([]error,projects)
    var wg sync.WaitGroup
    for i:=0;i<projects;i++ {
        wg.Add(1)
        go func(i int){
            defer wg.Done()
            project:=fmt.Sprintf("project%d",i)
            hostname:=fmt.Sprintf("host%d.example.com",i)
            errorsByProject[i]=m.Publish(context.Background(),project,"blue",
                []Route{{Host:hostname,Service:"api",Port:8080}})
        }(i)
    }
    wg.Wait()
    for i,err:=range errorsByProject{
        if err!=nil{t.Fatalf("project %d publication: %v",i,err)}
        contents,readErr:=os.ReadFile(m.RouteFile(fmt.Sprintf("project%d",i)))
        if readErr!=nil{t.Fatal(readErr)}
        if !strings.Contains(string(contents),fmt.Sprintf("host%d.example.com",i)){
            t.Fatalf("project %d route lost",i)
        }
    }
}


func TestMatchingRouteFileStillRequiresReloadAcknowledgement(t *testing.T) {
    m:=testManager(t)
    ctx:=context.Background()
    if err:=m.Ensure(ctx);err!=nil{t.Fatal(err)}
    routes:=[]Route{{Host:"app.example.com",Service:"api",Port:80}}
    if err:=m.Publish(ctx,"demo","blue",routes);err!=nil{t.Fatal(err)}
    f:=m.Runner.(*fakeRunner)
    f.fail="caddy reload"
    if err:=m.Publish(ctx,"demo","blue",routes);err==nil{t.Fatal("matching file bypassed failed reload")}
    f.fail=""
    before:=len(f.calls)
    if err:=m.Publish(ctx,"demo","blue",routes);err!=nil{t.Fatal(err)}
    if !strings.Contains(strings.Join(f.calls[before:],"\n"),"caddy reload"){t.Fatal("retry did not acknowledge live config")}
    if err:=m.Publish(ctx,"demo","",nil);err!=nil{t.Fatal(err)}
    f.fail="caddy reload"
    if err:=m.Publish(ctx,"demo","",nil);err==nil{t.Fatal("absent file bypassed failed reload")}
}

func TestEnsureRejectsUnconfiguredHost(t *testing.T){
    root:=filepath.Join(t.TempDir(),"edge")
    runner:=&fakeRunner{}
    m:=Manager{Root:root,Runner:runner}
    if err:=m.Ensure(context.Background());err==nil||!strings.Contains(err.Error(),"configure the server first"){t.Fatalf("unconfigured Edge accepted: %v",err)}
    if len(runner.calls)!=0{t.Fatal("deployment provisioned Edge")}
    if _,err:=os.Stat(root);!errors.Is(err,os.ErrNotExist){t.Fatal("deployment created host state")}
}

func registerProject(t *testing.T, m *Manager, name string) string {
 t.Helper()
 dir:=filepath.Join(filepath.Dir(m.Root),name)
 if err:=os.Mkdir(dir,0700);err!=nil{t.Fatal(err)}
 path:=filepath.Join(dir,".env")
 if err:=m.PrepareProject(path);err!=nil{t.Fatal(err)}
 return path
}
func TestCaddyJoinsOnlyRegisteredProjectNetworks(t *testing.T) {
 m:=testManager(t);ctx:=context.Background()
 if err:=m.Ensure(ctx);err!=nil{t.Fatal(err)}
 before,_:=os.ReadFile(filepath.Join(m.Root,"compose.yml"))
 if strings.Contains(string(before),"-ingress-"){t.Fatal("network created before any project exists")}
 registerProject(t,m,"first")
 registerProject(t,m,"second")
 if err:=m.Ensure(ctx);err!=nil{t.Fatal(err)}
 b,err:=os.ReadFile(filepath.Join(m.Root,"compose.yml"))
 if err!=nil{t.Fatal(err)}
 var document struct{
  Services map[string]struct{Networks []string `yaml:"networks"`} `yaml:"services"`
  Networks map[string]struct{Name string `yaml:"name"`} `yaml:"networks"`
 }
 if err=yaml.Unmarshal(b,&document);err!=nil{t.Fatal(err)}
 attached:=document.Services["caddy"].Networks
 want:=map[string]string{
  "project_first":"${DEPLOY_NETWORK:?}-ingress-first",
  "project_second":"${DEPLOY_NETWORK:?}-ingress-second",
 }
 for key,name:=range want{
  if document.Networks[key].Name!=name{t.Fatalf("%s: %q",key,document.Networks[key].Name)}
  found:=false
  for _,item:=range attached{found=found||item==key}
  if !found{t.Fatalf("Caddy is not attached to %s: %v",key,attached)}
 }
 if len(attached)!=3{t.Fatalf("unexpected Caddy networks: %v",attached)}
 if err:=m.Ensure(ctx);err!=nil{t.Fatal(err)}
 again,_:=os.ReadFile(filepath.Join(m.Root,"compose.yml"))
 if string(again)!=string(b){t.Fatal("managed Compose is not stable")}
}
func TestProjectCannotUseAnotherProjectsNetwork(t *testing.T) {
 m:=testManager(t);ctx:=context.Background()
 first:=registerProject(t,m,"first")
 second:=registerProject(t,m,"second")
 raw,err:=os.ReadFile(first)
 if err!=nil{t.Fatal(err)}
 if err=os.WriteFile(second,raw,0600);err!=nil{t.Fatal(err)}
 project:=&Manager{Root:m.Root,ProjectEnvFile:second,Runner:m.Runner}
 if err=project.Ensure(ctx);err==nil{t.Fatal("project joined another project's ingress network")}
 project.ProjectEnvFile=first
 if err=project.Ensure(ctx);err!=nil{t.Fatal(err)}
}

func TestValidateHostPorts(t *testing.T) {
	for _, tc := range []struct {
		http, https string
		ok          bool
	}{
		{"", "", true}, {"18080", "18443", true}, {"80", "", true}, {"", "443", true},
		{"127.0.0.1:18080", "18443", true},
		{"443", "", false}, {"", "80", false}, {"8443", "8443", false},
		{"0", "", false}, {"70000", "", false}, {"web", "", false}, {"", "x:443", false},
	} {
		err := ValidateHostPorts(tc.http, tc.https)
		if (err == nil) != tc.ok {
			t.Errorf("ValidateHostPorts(%q, %q) = %v, want ok=%v", tc.http, tc.https, err, tc.ok)
		}
	}
}
