package deploy

import (
    "context"
    "errors"
    "os"
    "path/filepath"
    "strings"
    "testing"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
    "github.com/jmeiracorbal/docker-blue-green/internal/testfixture"
    "github.com/jmeiracorbal/docker-blue-green/internal/openbao"
)

func lifecycleFixture(t *testing.T, root string) {
    t.Helper()
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    cfg.Lifecycle=&config.Lifecycle{
        BeforeStart:[]config.LifecycleStep{{
            Service:"api",Entrypoint:"python",Args:[]string{"manage.py","migrate","--noinput"},TimeoutSeconds:120,
        }},
        BeforeSwitch:[]config.LifecycleStep{{
            Service:"api",Entrypoint:"/app/verify",Args:[]string{"--readiness"},TimeoutSeconds:90,
        }},
    }
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
}

func callIndex(calls []string, fragment string) int {
    for i,call:=range calls {if strings.Contains(call,fragment){return i}}
    return -1
}

func TestLifecycleRunsBeforeStartAndBeforeCutover(t *testing.T) {
    root:=testRoot(t)
    lifecycleFixture(t,root)
    runner:=&fakeRunner{}
    controller:=Controller{Root:root,Runner:runner}
    if err:=controller.Deploy(context.Background(),release("v1"));err!=nil{t.Fatal(err)}
    migrate:=callIndex(runner.calls,"--entrypoint python api manage.py migrate --noinput")
    up:=callIndex(runner.calls,"deploy/compose.yml up -d --no-build")
    health:=callIndex(runner.calls,"docker inspect --format")
    guard:=callIndex(runner.calls,"--entrypoint /app/verify api --readiness")
    switchTraffic:=callIndex(runner.calls,"caddy reload")
    if migrate<0 || up<0 || health<0 || guard<0 || switchTraffic<0 ||
        !(migrate<up && up<health && health<guard && guard<switchTraffic) {
        t.Fatalf("incorrect lifecycle order: %v",runner.calls)
    }
    if err:=controller.Rollback(context.Background(),"demo");err==nil {
        t.Fatal("initial release unexpectedly has a rollback target")
    }
}

func TestMigrationFailureDoesNotSwitchTraffic(t *testing.T) {
    root:=testRoot(t)
    lifecycleFixture(t,root)
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    if err:=c.Deploy(context.Background(),release("v1"));err!=nil{t.Fatal(err)}
    runner.failOn="--entrypoint python api"
    if err:=c.Deploy(context.Background(),release("v2"));err==nil || !strings.Contains(err.Error(),"before_start") {
        t.Fatalf("expected migration failure: %v",err)
    }
    route,err:=os.ReadFile(routeFile(root,"demo"));if err!=nil{t.Fatal(err)}
    if !strings.Contains(string(route),"demo-blue-api"){t.Fatal("migration failure switched active traffic")}
    state,err:=readState(filepath.Join(root,".bluegreen"));if err!=nil{t.Fatal(err)}
    if state.ActiveVersion!="v1" || state.Phase!="preparing" {t.Fatalf("unexpected state: %+v",state)}
    runner.failOn=""
    if err:=c.Deploy(context.Background(),release("v2"));err!=nil{t.Fatal(err)}
}

func TestValidationFailureBlocksSwitchAndAllowsRetry(t *testing.T) {
    root:=testRoot(t)
    lifecycleFixture(t,root)
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    if err:=c.Deploy(context.Background(),release("v1"));err!=nil{t.Fatal(err)}
    runner.failOn="--entrypoint /app/verify api --readiness"
    if err:=c.Deploy(context.Background(),release("v2"));err==nil || !strings.Contains(err.Error(),"before_switch") {
        t.Fatalf("expected validation failure: %v",err)
    }
    route,err:=os.ReadFile(routeFile(root,"demo"));if err!=nil{t.Fatal(err)}
    if !strings.Contains(string(route),"demo-blue-api"){t.Fatal("validation failure switched active traffic")}
    runner.failOn=""
    if err:=c.Deploy(context.Background(),release("v2"));err!=nil{t.Fatal(err)}
    state,err:=readState(filepath.Join(root,".bluegreen"));if err!=nil{t.Fatal(err)}
    if state.ActiveVersion!="v2" || state.ActiveSlot!="green"{t.Fatalf("retry failed: %+v",state)}
    if err:=c.Rollback(context.Background(),"demo");err!=nil{t.Fatal(err)}
    state,err=readState(filepath.Join(root,".bluegreen"));if err!=nil{t.Fatal(err)}
    if state.ActiveVersion!="v1" || state.ActiveLifecycleHash=="" {t.Fatalf("rollback lost lifecycle reference: %+v",state)}
}

func TestLifecycleChangeRequiresNewRelease(t *testing.T) {
    root:=testRoot(t)
    lifecycleFixture(t,root)
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    if err:=c.Deploy(context.Background(),release("v1"));err!=nil{t.Fatal(err)}
    cfg,err:=config.Load(root);if err!=nil{t.Fatal(err)}
    cfg.Lifecycle.BeforeStart[0].Args=append(cfg.Lifecycle.BeforeStart[0].Args,"--changed")
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    count:=len(runner.calls)
    if err:=c.Deploy(context.Background(),release("v1"));err==nil || !strings.Contains(err.Error(),"lifecycle changed"){
        t.Fatalf("accepted altered migration with same release: %v",err)
    }
    if len(runner.calls)!=count{t.Fatal("Docker ran after refusing changed lifecycle")}
}

func TestAutomaticSecretRotationSkipsLifecycleOperations(t *testing.T) {
    root:=testRoot(t)
    lifecycleFixture(t,root)
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    if err:=c.Deploy(context.Background(),release("v1"));err!=nil{t.Fatal(err)}
    cfg,err:=config.Load(root);if err!=nil{t.Fatal(err)}
    ref:=openbao.Reference{Service:"api",Name:"token",Path:"auth",Field:"token"}
    cfg.OpenBao=&config.OpenBao{Binding:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",Mount:"kv",Secrets:[]openbao.Reference{ref}}
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    state,err:=readState(filepath.Join(root,".bluegreen"));if err!=nil{t.Fatal(err)}
    runner.calls=nil
    c.Automatic=true
    c.ExpectedActiveHash=state.ActiveHash
    c.SecretResolver=func(context.Context,string,openbao.Manifest)([]openbao.Resolved,error){
        return []openbao.Resolved{{Reference:ref,Version:2,Data:[]byte("ci-test-credential")}},nil
    }
    if err:=c.Deploy(context.Background(),release("v1"));err!=nil{t.Fatal(err)}
    for _,call:=range runner.calls {
        if strings.Contains(call,"--entrypoint") {t.Fatalf("automatic rotation executed a lifecycle operation: %s",call)}
    }
}

func TestLifecycleHooksAreFrameworkNeutral(t *testing.T) {
    cases:=[]struct {
        name string
        before config.LifecycleStep
        after config.LifecycleStep
    }{
        {name:"django",before:config.LifecycleStep{Service:"api",Entrypoint:"python",Args:[]string{"manage.py","migrate","--noinput"},TimeoutSeconds:60},
          after:config.LifecycleStep{Service:"api",Entrypoint:"python",Args:[]string{"manage.py","check","--deploy"},TimeoutSeconds:30}},
        {name:"node",before:config.LifecycleStep{Service:"api",Entrypoint:"node",Args:[]string{"scripts/migrate.js"},TimeoutSeconds:60},
          after:config.LifecycleStep{Service:"api",Entrypoint:"node",Args:[]string{"scripts/validate.js"},TimeoutSeconds:30}},
        {name:"go",before:config.LifecycleStep{Service:"api",Entrypoint:"/app/migrate",TimeoutSeconds:60},
          after:config.LifecycleStep{Service:"api",Entrypoint:"/app/verify",TimeoutSeconds:30}},
    }
    for _,tc:=range cases{
        t.Run(tc.name,func(t *testing.T){
            root:=testRoot(t)
            cfg,err:=config.Load(root)
            if err!=nil{t.Fatal(err)}
            cfg.Lifecycle=&config.Lifecycle{BeforeStart:[]config.LifecycleStep{tc.before},
                BeforeSwitch:[]config.LifecycleStep{tc.after}}
            if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
            runner:=&fakeRunner{}
            c:=Controller{Root:root,Runner:runner}
            if err:=c.Deploy(context.Background(),release("v1"));err!=nil{t.Fatal(err)}
            command:=func(step config.LifecycleStep) string {
                suffix:="--entrypoint "+step.Entrypoint+" api"
                if len(step.Args)>0 {suffix+=" "+strings.Join(step.Args," ")}
                return suffix
            }
            migrate:=callIndex(runner.calls,command(tc.before))
            verify:=callIndex(runner.calls,command(tc.after))
            traffic:=callIndex(runner.calls,"caddy reload")
            if migrate<0 || verify<0 || traffic<0 || !(migrate<verify && verify<traffic){
                t.Fatalf("incorrect %s lifecycle order: %v",tc.name,runner.calls)
            }
        })
    }
}

type blockingLifecycleRunner struct{ fakeRunner }

func (r *blockingLifecycleRunner) Run(ctx context.Context, _ string, _ []string, _ string, _ ...string) error {
    <-ctx.Done()
    return ctx.Err()
}

func TestLifecycleEnforcesPerStepTimeout(t *testing.T) {
    root:=testRoot(t)
    c:=Controller{Root:root,Runner:&blockingLifecycleRunner{}}
    err:=c.runLifecycle(context.Background(),root,filepath.Join(root,"deploy","compose.yml"),"",nil,
        release("v1"),"green","before_switch",[]config.LifecycleStep{{
            Service:"api",Entrypoint:"/app/check",TimeoutSeconds:1,
        }})
    if !errors.Is(err,context.DeadlineExceeded) {
        t.Fatalf("lifecycle step did not honor timeout: %v",err)
    }
}

// infrastructureMigrationFixture adds a shared service built from the
// repository and runs it once before the new slot starts.
func infrastructureMigrationFixture(t *testing.T, root string) Release {
    t.Helper()
    compose:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  postgres:\n    image: postgres:17-alpine\n  migrate:\n    image: \"${MIGRATE_IMAGE}\"\n    build:\n      context: ../..\n      dockerfile: Dockerfile\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(compose),0644);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(root,"Dockerfile"),[]byte("FROM scratch\n"),0644);err!=nil{t.Fatal(err)}
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    cfg.Lifecycle=&config.Lifecycle{BeforeStart:[]config.LifecycleStep{{
        Service:"migrate",Entrypoint:"alembic",Args:[]string{"upgrade","head"},TimeoutSeconds:120,
    }}}
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    r:=release("v1")
    r.Images["migrate"]="ghcr.io/example/migrate@sha256:"+strings.Repeat("b",64)
    return r
}

func TestInfrastructureImageRunsOnceBeforeTheNewSlotStarts(t *testing.T) {
    root:=testRoot(t)
    r:=infrastructureMigrationFixture(t,root)
    runner:=&fakeRunner{}
    if err:=(Controller{Root:root,Runner:runner}).Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    pull:=callIndex(runner.calls,"infrastructure/compose.yml pull migrate")
    infra:=callIndex(runner.calls,"infrastructure/compose.yml up -d --no-build --wait --wait-timeout 120 postgres")
    run:=callIndex(runner.calls,"infrastructure/compose.yml run --rm --no-deps -T --pull never --entrypoint alembic migrate upgrade head")
    up:=callIndex(runner.calls,"deploy/compose.yml up -d --no-build")
    if infra<0||pull<0||run<0||up<0||!(pull<infra&&infra<run&&run<up) {
        t.Fatalf("infrastructure image must be pulled, the infrastructure started, then the step run, all before the slot: %v",runner.calls)
    }
}

func TestInfrastructureMigrationFailureAbortsBeforeTheSlotStarts(t *testing.T) {
    root:=testRoot(t)
    r:=infrastructureMigrationFixture(t,root)
    runner:=&fakeRunner{failOn:"--entrypoint alembic migrate"}
    err:=(Controller{Root:root,Runner:runner}).Deploy(context.Background(),r)
    if err==nil||!strings.Contains(err.Error(),"before_start")||!strings.Contains(err.Error(),"migrate") {
        t.Fatalf("expected before_start failure for the infrastructure service: %v",err)
    }
    if callIndex(runner.calls,"deploy/compose.yml up -d --no-build")>=0 {t.Fatalf("slot started after a failed migration: %v",runner.calls)}
}

func TestReleaseWithoutTheInfrastructureImageIsRejected(t *testing.T) {
    root:=testRoot(t)
    infrastructureMigrationFixture(t,root)
    err:=(Controller{Root:root,Runner:&fakeRunner{}}).Deploy(context.Background(),release("v1"))
    if err==nil||!strings.Contains(err.Error(),"migrate") {
        t.Fatalf("release without the built infrastructure image must fail: %v",err)
    }
}

func TestInfrastructureStartLeavesOutServicesThatLifecycleRunsOnce(t *testing.T) {
    root:=testRoot(t)
    r:=infrastructureMigrationFixture(t,root)
    runner:=&fakeRunner{}
    if err:=(Controller{Root:root,Runner:runner}).Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    for _,call:=range runner.calls {
        if strings.Contains(call,"infrastructure/compose.yml up") && strings.Contains(call,"migrate") {
            t.Fatalf("a service run once by lifecycle must not be started with the infrastructure: %s",call)
        }
    }
}

func TestInfrastructureWithOnlyARunOnceServiceStartsNothing(t *testing.T) {
    root:=testRoot(t)
    r:=infrastructureMigrationFixture(t,root)
    compose:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  migrate:\n    image: \"${MIGRATE_IMAGE}\"\n    build:\n      context: ../..\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(compose),0644);err!=nil{t.Fatal(err)}
    runner:=&fakeRunner{}
    if err:=(Controller{Root:root,Runner:runner}).Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    if callIndex(runner.calls,"infrastructure/compose.yml up")>=0 {t.Fatalf("nothing should start: %v",runner.calls)}
    if callIndex(runner.calls,"infrastructure/compose.yml run --rm --no-deps")<0 {t.Fatalf("the step must still run: %v",runner.calls)}
}

func TestInfrastructureWithoutLifecycleStartsEveryService(t *testing.T) {
    root:=testRoot(t)
    runner:=&fakeRunner{}
    if err:=(Controller{Root:root,Runner:runner}).Deploy(context.Background(),release("v1"));err!=nil{t.Fatal(err)}
    if callIndex(runner.calls,"infrastructure/compose.yml up -d --no-build --wait --wait-timeout 120")<0 {
        t.Fatalf("infrastructure must start without naming services or building: %v",runner.calls)
    }
}

func TestInfrastructureStepRunsWithItsOwnOpenBaoEnvironmentAndIsNotVerifiedAsAnApplication(t *testing.T) {
    root:=testRoot(t)
    r:=infrastructureMigrationFixture(t,root)
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    cfg.OpenBao=&config.OpenBao{Binding:strings.Repeat("a",64),Mount:"kv",Secrets:[]openbao.Reference{{
        Service:"migrate",Name:"database_url",Path:"db",Field:"url",Environment:"DATABASE_URL",
    }}}
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    resolver:=func(_ context.Context,_ string,m openbao.Manifest)([]openbao.Resolved,error){
        return []openbao.Resolved{{Reference:m.Secrets[0],Version:1,Data:[]byte("postgres://private")}},nil
    }
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner,SecretResolver:resolver}
    if err:=c.Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    state,err:=readState(filepath.Join(root,".bluegreen"))
    if err!=nil{t.Fatal(err)}
    infra,err:=retainedEnvironment(filepath.Join(filepath.Dir(state.ActiveSecretOverlay),"infrastructure.json"))
    if err!=nil||infra["migrate"].Environment["DATABASE_URL"]!="postgres://private" {
        t.Fatalf("the secret must go to the infrastructure overlay: %v %v",infra,err)
    }
    app,err:=retainedEnvironment(state.ActiveSecretOverlay)
    if err!=nil||len(app)!=0 {t.Fatalf("the application overlay must not carry it: %v %v",app,err)}
    if callIndex(runner.calls,"ps -q migrate")>=0 {
        t.Fatalf("a built infrastructure service is not an application slot service: %v",runner.calls)
    }
    // Recovery and rollback re-validate the retained secrets with the same rule.
    if err:=c.Deploy(context.Background(),func()Release{x:=r;x.Version="v2";return x}());err!=nil{t.Fatal(err)}
    if err:=c.Rollback(context.Background(),"demo");err!=nil{t.Fatal(err)}
}

// A release committed while Postgres was still built on the host has no image
// for it and a contract with a bare build. Rollback and automatic
// reconciliation must keep working with it; only the incoming release must
// satisfy the current infrastructure contract.
func TestRetainedReleaseCommittedBeforeInfrastructureImagesIsStillValid(t *testing.T) {
    root:=testRoot(t)
    legacy:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  postgres:\n    build:\n      context: ../..\n      dockerfile: Dockerfile\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(legacy),0644);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(root,"Dockerfile"),[]byte("FROM scratch\n"),0644);err!=nil{t.Fatal(err)}
    r:=release("v1")
    if _,err:=validateReleaseContract(root,r,true);err!=nil{
        t.Fatalf("a retained release must not be judged by later infrastructure rules: %v",err)
    }
    if _,err:=validateReleaseContract(root,r,false);err==nil||!strings.Contains(err.Error(),"declares a build"){
        t.Fatalf("the incoming release must still satisfy the infrastructure contract: %v",err)
    }
}

func TestRetainedReleaseStillNeedsEveryApplicationImage(t *testing.T) {
    root:=testRoot(t)
    r:=release("v1")
    r.Images["unknown"]="ghcr.io/example/unknown@sha256:"+strings.Repeat("d",64)
    if _,err:=validateReleaseContract(root,r,true);err==nil{t.Fatal("a retained release with an unrelated image was accepted")}
    delete(r.Images,"unknown")
    delete(r.Images,"api")
    r.Images["other"]="ghcr.io/example/other@sha256:"+strings.Repeat("d",64)
    if _,err:=validateReleaseContract(root,r,true);err==nil{t.Fatal("a retained release without its application image was accepted")}
}
