package deploy

import (
    "context"
    "encoding/json"
    "errors"
    "os"
    "path/filepath"
    "strings"
    "testing"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
    "github.com/jmeiracorbal/docker-blue-green/internal/testfixture"
)

// runtimeFaultRunner changes only the observed evidence, not the declared
// contract. It exercises the same controller path as a real deployment.
type runtimeFaultRunner struct {
    fakeRunner
    fault string
    hookRuns int
    infraModels int
    taskInspections int
}

func (r *runtimeFaultRunner) Run(ctx context.Context,dir string,env []string,bin string,args ...string) error {
    if strings.Contains(strings.Join(args," "),"--entrypoint") {r.hookRuns++}
    return r.fakeRunner.Run(ctx,dir,env,bin,args...)
}

func (r *runtimeFaultRunner) Output(ctx context.Context,dir string,env []string,bin string,args ...string)(string,error){
    raw,err:=r.fakeRunner.Output(ctx,dir,env,bin,args...)
    if err!=nil{return raw,err}
    command:=strings.Join(args," ")
    if strings.HasSuffix(command,"config --format json")&&strings.Contains(command,"/infrastructure/compose.yml"){
        r.infraModels++
        var model resolvedCompose
        if err:=json.Unmarshal([]byte(raw),&model);err!=nil{return "",err}
        switch {
        case r.fault=="wrong model project":
            model.Name="unrelated-infrastructure"
        case r.fault=="wrong model image":
            svc:=model.Services["database"]
            svc.Image="untrusted/database:latest"
            model.Services["database"]=svc
        case r.fault=="wrong hook image"&&r.infraModels>1:
            svc:=model.Services["task"]
            svc.Image="untrusted/task:latest"
            model.Services["task"]=svc
        }
        encoded,err:=json.Marshal(model)
        return string(encoded),err
    }
    if strings.HasPrefix(command,"image inspect ")&&strings.Contains(command,"/task@sha256:")&&r.infraModels>1{
        r.taskInspections++
        switch r.fault {
        case "missing task image":
            return "",errors.New("SYNTHETIC_SECRET_MUST_NOT_LEAK")
        case "invalid task image ID":
            return "invalid",nil
        case "changed task image ID":
            if r.taskInspections>1{return "sha256:"+strings.Repeat("e",64),nil}
        }
    }
    if strings.HasPrefix(command,"ps -aq ")&&strings.Contains(command,"label=com.docker.compose.service=database")&&strings.Contains(command,"-infrastructure")&&r.fault=="missing container"{
        return "",nil
    }
    if strings.HasSuffix(command,"fake-infrastructure-database")&&strings.HasPrefix(command,"inspect --format "){
        fields:=strings.Split(raw,"\t")
        switch r.fault {
        case "wrong image":
            fields[0]="sha256:"+strings.Repeat("f",64)
        case "wrong project":
            fields[1]="unrelated-infrastructure"
        case "wrong service":
            fields[2]="unrelated"
        case "stopped":
            fields[3]="false"
        case "unhealthy":
            fields[4]="unhealthy"
        case "no health":
            fields[4]="none"
        case "unknown health":
            fields[4]="unknown"
        case "unavailable evidence":
            return "",errors.New("SYNTHETIC_SECRET_MUST_NOT_LEAK")
        case "unhealthy after task":
            if r.hookRuns>=1{fields[4]="unhealthy"}
        case "unhealthy after guard":
            if r.hookRuns>=2{fields[4]="unhealthy"}
        }
        return strings.Join(fields,"\t"),nil
    }
    return raw,nil
}

func runtimeVerificationFixture(t *testing.T,root string,probe bool) Release {
    t.Helper()
    compose:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  database:\n    build: ../..\n    image: \"${DATABASE_IMAGE}\"\n"
    if probe{compose+="    healthcheck:\n      test: [CMD, true]\n"}
    compose+="  task:\n    build: ../..\n    image: \"${TASK_IMAGE}\"\n    depends_on: [database]\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(compose),0644);err!=nil{t.Fatal(err)}
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    cfg.Lifecycle=&config.Lifecycle{
        OneOffServices:[]string{"task"},
        BeforeStart:[]config.LifecycleStep{{Service:"task",Entrypoint:"/task",TimeoutSeconds:30}},
        BeforeSwitch:[]config.LifecycleStep{{Service:"api",Entrypoint:"/guard",TimeoutSeconds:30}},
    }
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    release:=release("v1")
    release.Images["database"]="ghcr.io/example/database@sha256:"+strings.Repeat("b",64)
    release.Images["task"]="ghcr.io/example/task@sha256:"+strings.Repeat("c",64)
    return release
}

func TestInfrastructureEvidenceBlocksDependentOperationsAndCutover(t *testing.T) {
    for _,fault:=range []string{"wrong model project","wrong model image","wrong image","wrong project","wrong service","stopped","unhealthy","no health","unknown health","missing container","unavailable evidence","wrong hook image","missing task image","invalid task image ID","changed task image ID","unhealthy after task","unhealthy after guard"}{
        t.Run(fault,func(t *testing.T){
            root:=testRoot(t)
            release:=runtimeVerificationFixture(t,root,true)
            runner:=&runtimeFaultRunner{fault:fault}
            controller:=Controller{Root:root,Runner:runner}
            err:=controller.Deploy(context.Background(),release)
            if err==nil{t.Fatalf("accepted invalid runtime evidence: %v",runner.calls)}
            if strings.Contains(err.Error(),"SYNTHETIC_SECRET_MUST_NOT_LEAK"){t.Fatalf("unsafe diagnostic: %v",err)}
            state,err:=readState(filepath.Join(root,".bluegreen"))
            if err!=nil{t.Fatal(err)}
            if state.ActiveVersion!=""{t.Fatalf("invalid evidence committed traffic: %+v",state)}
            expectedHooks:=0
            switch fault{
            case "changed task image ID","unhealthy after task":
                expectedHooks=1
            case "unhealthy after guard":
                expectedHooks=2
            }
            if runner.hookRuns!=expectedHooks{t.Fatalf("unexpected dependent operations (%d): %v",runner.hookRuns,runner.calls)}
            if fault!="unhealthy after guard"&&callIndex(runner.calls,"deploy/compose.yml up -d --no-build")>=0{
                t.Fatalf("application started with invalid infrastructure evidence: %v",runner.calls)
            }
        })
    }
}

func TestPersistentInfrastructureWithoutProbeUsesRunningState(t *testing.T) {
    root:=testRoot(t)
    release:=runtimeVerificationFixture(t,root,false)
    runner:=&runtimeFaultRunner{fault:"no health"}
    if err:=(Controller{Root:root,Runner:runner}).Deploy(context.Background(),release);err!=nil{t.Fatal(err)}
    if runner.hookRuns!=2{t.Fatalf("missing lifecycle operations: %v",runner.calls)}
    if callIndex(runner.calls,"label=com.docker.compose.service=task")>=0{t.Fatal("one-off task was verified as a persistent container")}
    task:=callIndex(runner.calls,"--entrypoint /task task")
    up:=callIndex(runner.calls,"infrastructure/compose.yml up -d")
    inspect:=callIndex(runner.calls,"fake-infrastructure-database")
    if up<0||inspect<=up||task<=inspect{t.Fatalf("infrastructure not verified before dependent hook: %v",runner.calls)}
    if runner.taskInspections!=2{t.Fatalf("task image not verified around execution: %d",runner.taskInspections)}
}

func TestApplicationRollbackDoesNotVerifyOldSharedImage(t *testing.T) {
    root:=testRoot(t)
    first:=runtimeVerificationFixture(t,root,true)
    runner:=&runtimeFaultRunner{}
    c:=Controller{Root:root,Runner:runner}
    if err:=c.Deploy(context.Background(),first);err!=nil{t.Fatal(err)}
    second:=runtimeVerificationFixture(t,root,true)
    second.Version="v2"
    second.Images["database"]="ghcr.io/example/database@sha256:"+strings.Repeat("d",64)
    if err:=c.Deploy(context.Background(),second);err!=nil{t.Fatal(err)}
    runner.fault="wrong image"
    runner.calls=nil
    if err:=c.Rollback(context.Background(),first.Project);err!=nil{t.Fatal(err)}
    for _,call:=range runner.calls{
        if strings.Contains(call,"/infrastructure/compose.yml")||strings.Contains(call,"/database@sha256:"){
            t.Fatalf("application rollback attempted shared runtime verification: %v",runner.calls)
        }
    }
}
