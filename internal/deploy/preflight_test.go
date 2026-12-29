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
	case strings.HasPrefix(command,"info "):
		return "[]",nil
	case command == "compose version --short":
		return "2.30.0",nil
	case strings.HasSuffix(command,"config --format json"):
		if r.model != "" { return r.model,nil }
		return "{\"services\":{\"api\":{}}}",nil
	case strings.HasPrefix(command,"network inspect ") || strings.HasPrefix(command,"volume inspect "):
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
		return c.checkComposeModel(context.Background(),root,root,filepath.Join(root,"compose.yml"),release("v1"),"blue",p)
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
	c:=Controller{Root:root,EnvFile:filepath.Join(root,".env"),Runner:runner,BundleArchive:archive,ExpectedBundle:id}
	err=c.Deploy(context.Background(),release("v1"))
	var failure *Failure
	if !errors.As(err,&failure)||failure.Phase!="preflight"||strings.Contains(err.Error(),"SYNTHETIC_SECRET"){t.Fatalf("unsafe or missing preflight error: %v",err)}
	if len(runner.calls)!=0{t.Fatalf("performed Docker mutations: %v",runner.calls)}
	if _,err:=os.Stat(filepath.Join(root,".bluegreen","state.json"));!os.IsNotExist(err){t.Fatal("preflight wrote release state")}
	entries,err:=os.ReadDir(filepath.Join(root,".bluegreen","bundles"))
	if err!=nil||len(entries)!=0{t.Fatalf("preflight left artifacts: %v %v",entries,err)}
}
