package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type remoteTestRunner struct {
	fakeRunner
	model string
	failExternal bool
}
func (r *remoteTestRunner) Output(ctx context.Context, dir string, env []string, bin string, args ...string) (string,error) {
	command := strings.Join(args," ")
	switch {
	case command=="info --format {{json .SecurityOptions}}":
		return "[]",nil
	case command == "compose version --short":
		return "2.30.0",nil
	case strings.HasSuffix(command,"config --format json"):
		if r.model != "" { return r.model,nil }
		return r.fakeRunner.Output(ctx,dir,env,bin,args...)
	case strings.HasPrefix(command,"network inspect --format {{.Name}} -- ") || strings.HasPrefix(command,"volume inspect --format {{.Name}} -- "):
		r.calls = append(r.calls,command)
		if r.failExternal { return "",errors.New("SYNTHETIC_SECRET_MUST_NOT_LEAK") }
		return "resource",nil
	}
	return r.fakeRunner.Output(ctx,dir,env,bin,args...)
}

func TestRemotePreflightResourcesAndPermissions(t *testing.T) {
	root:=t.TempDir()
	file:=filepath.Join(root,"private")
	if err:=os.WriteFile(file,[]byte("synthetic"),0600);err!=nil{t.Fatal(err)}
	info,err:=os.Stat(file)
	if err!=nil{t.Fatal(err)}
	uid:="65532"
	if os.Getuid()==65532{uid="65533"}
	model:=resolvedCompose{
		Services:map[string]resolvedService{"api":{}},
		Networks:map[string]resolvedResource{"edge":{Name:"managed-edge",External:true}},
		Volumes:map[string]resolvedResource{"new":{Name:"new-volume",External:false}},
	}
	runner:=&remoteTestRunner{}
	c:=Controller{Root:root,Runner:runner}
	p:=remotePrerequisites{ingressNetwork:"managed-edge",comparableUIDs:true}
	run:=func()error{
		raw,err:=json.Marshal(model)
		if err!=nil{t.Fatal(err)}
		runner.model=string(raw)
		resolved, err := c.resolveComposeModel(context.Background(),root,filepath.Join(root,"compose.yml"),release("v1"),"blue","preflight")
		if err != nil { return err }
		return c.checkResolvedCompose(context.Background(),root,root,filepath.Join(root,"compose.yml"),release("v1"),"blue",p,resolved,nil)
	}
	if err:=run();err!=nil{t.Fatal(err)}
	if len(runner.calls)!=0{t.Fatal("preflight required first-deployment resources")}
	model.Volumes["external"]=resolvedResource{Name:"required-volume",External:true}
	runner.failExternal=true
	err=run()
	var failure *Failure
	if !errors.As(err,&failure)||failure.Kind!="volume"||strings.Contains(err.Error(),"SYNTHETIC_SECRET"){t.Fatalf("unsafe or missing resource error: %v",err)}
	delete(model.Volumes,"external")
	runner.failExternal=false
	model.Services["api"]=resolvedService{User:uid,Volumes:[]resolvedMount{{Type:"bind",Source:file,ReadOnly:true}}}
	err=run()
	if !certainlyUnreadable(info,uid){t.Fatal("test identity could read private file")}
	if !errors.As(err,&failure)||failure.Kind!="permissions"||failure.Service!="api"{t.Fatalf("missing permission error: %v",err)}
	if err:=os.Chmod(file,0644);err!=nil{t.Fatal(err)}
	if err:=run();err!=nil{t.Fatal(err)}
}

func TestRemotePreflightFailureLeavesDeploymentStateUntouched(t *testing.T) {
	source:=testRoot(t)
	root:=filepath.Join(t.TempDir(),"demo")
	if err:=os.Mkdir(root,0700);err!=nil{t.Fatal(err)}
	prepareTestEdge(t,root,&fakeRunner{})
	registerTestProject(t,root)
	archive:=filepath.Join(root,"bundle.tgz")
	id,err:=PackBundle(source,archive)
	if err!=nil{t.Fatal(err)}
	runner:=&remoteTestRunner{model:"invalid JSON SYNTHETIC_SECRET"}
	c:=Controller{Root:root,EnvFile:filepath.Join(root,".env"),Runner:runner}
	err=c.DeployArchive(context.Background(),release("v1"),archive,id)
	var failure *Failure
	if !errors.As(err,&failure)||failure.Phase!="preflight"||strings.Contains(err.Error(),"SYNTHETIC_SECRET"){t.Fatalf("unsafe or missing preflight error: %v",err)}
	if len(runner.calls)!=0{t.Fatalf("performed Docker mutations: %v",runner.calls)}
	if _,err:=os.Stat(filepath.Join(root,".bluegreen","state.json"));!os.IsNotExist(err){t.Fatal("preflight wrote release state")}
	entries,err:=os.ReadDir(filepath.Join(root,".bluegreen","bundles"))
	if err!=nil||len(entries)!=0{t.Fatalf("preflight left artifacts: %v %v",entries,err)}
}

func TestMissingBindRequiresExplicitCreation(t *testing.T) {
	root, source := t.TempDir(), t.TempDir()
	compose := filepath.Join(source, "compose.yml")
	mount := resolvedMount{Type:"bind", Source:filepath.Join(root,"missing"), Target:"/data"}
	mount.Bind.CreateHostPath = true
	model := resolvedCompose{Services:map[string]resolvedService{"db":{Volumes:[]resolvedMount{mount}}}}
	c := Controller{Root:root, Runner:&remoteTestRunner{}}
	check := func(body string) error {
		if err := os.WriteFile(compose, []byte(body), 0600); err != nil { t.Fatal(err) }
		return c.checkResolvedCompose(context.Background(),root,source,compose,release("v1"),"blue",remotePrerequisites{},model,nil)
	}
	if err := check("services:\n  db:\n    volumes: [./missing:/data]\n"); err == nil { t.Fatal("implicit bind creation accepted") }
	if err := check("services:\n  db:\n    volumes:\n      - type: bind\n        source: /host/missing\n        target: /data\n        bind:\n          create_host_path: true\n"); err != nil { t.Fatal(err) }
}
func TestInfrastructureProvidedResourceDoesNotRequireExistingDockerResource(t *testing.T) {
	root := t.TempDir()
	runner := &remoteTestRunner{failExternal:true}
	c := Controller{Root:root,Runner:runner}
	model := resolvedCompose{Services:map[string]resolvedService{"api":{}},Networks:map[string]resolvedResource{"shared":{Name:"demo-shared",External:true}}}
	provided := map[string]map[string]bool{"network":{"demo-shared":true}}
	if err:=c.checkResolvedCompose(context.Background(),root,root,"compose.yml",release("v1"),"blue",remotePrerequisites{},model,provided);err!=nil{t.Fatal(err)}
	if len(runner.calls)!=0 { t.Fatal("inspected resource explicitly created by infrastructure") }
	if err:=c.checkResolvedCompose(context.Background(),root,root,"compose.yml",release("v1"),"blue",remotePrerequisites{},model,nil);err==nil{t.Fatal("missing external network accepted")}
}
