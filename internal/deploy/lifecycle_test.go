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

func callIndex(calls []string, fragments ...string) int {
    for i,call:=range calls {
        match:=true
        for _,fragment:=range fragments{if !strings.Contains(call,fragment){match=false;break}}
        if match{return i}
    }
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
    if err:=c.Deploy(context.Background(),release("v1"));err==nil || !strings.Contains(err.Error(),"publish a new version"){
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
    cfg.Lifecycle=&config.Lifecycle{OneOffServices:[]string{"migrate"},BeforeStart:[]config.LifecycleStep{{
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
    pull:=callIndex(runner.calls,"infrastructure/compose.yml"," pull --policy missing migrate postgres")
    infra:=callIndex(runner.calls,"infrastructure/compose.yml"," up -d --no-build --wait --wait-timeout 120 --pull never postgres")
    run:=callIndex(runner.calls,"infrastructure/compose.yml"," run --rm --no-deps -T --pull never --entrypoint alembic migrate upgrade head")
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
        if strings.Contains(call,"infrastructure/compose.yml") && strings.Contains(call," up ") && strings.Contains(call,"migrate") {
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
    if callIndex(runner.calls,"infrastructure/compose.yml"," up -d ")>=0 {t.Fatalf("nothing should start: %v",runner.calls)}
    if callIndex(runner.calls,"infrastructure/compose.yml"," run --rm --no-deps")<0 {t.Fatalf("the step must still run: %v",runner.calls)}
}

func TestInfrastructureWithoutLifecycleStartsEveryService(t *testing.T) {
    root:=testRoot(t)
    infra:=filepath.Join(root,"deploy","infrastructure","compose.yml")
    if err:=os.WriteFile(infra,[]byte("name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  db:\n    image: postgres:17-alpine\n  cache:\n    image: redis:7-alpine\n"),0644);err!=nil{t.Fatal(err)}
    runner:=&fakeRunner{}
    if err:=(Controller{Root:root,Runner:runner}).Deploy(context.Background(),release("v1"));err!=nil{t.Fatal(err)}
    pull:=callIndex(runner.calls,"infrastructure/compose.yml"," pull --policy missing cache db")
    up:=callIndex(runner.calls,"infrastructure/compose.yml"," up -d --no-build --wait --wait-timeout 120 --pull never cache db")
    if pull<0||up<=pull {
        t.Fatalf("every persistent service must start: %v",runner.calls)
    }
}

func TestPersistentBuiltInfrastructureWithHookStillStarts(t *testing.T) {
    root:=testRoot(t)
    r:=infrastructureMigrationFixture(t,root)
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    cfg.Lifecycle.OneOffServices=nil
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    runner:=&fakeRunner{}
    if err:=(Controller{Root:root,Runner:runner}).Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    up:=callIndex(runner.calls,"infrastructure/compose.yml"," up -d --no-build --wait --wait-timeout 120 --pull never migrate postgres")
    hook:=callIndex(runner.calls,"infrastructure/compose.yml"," run --rm --no-deps")
    if up<0||hook<=up||callIndex(runner.calls,"infrastructure/compose.yml"," rm --stop --force")>=0 {
        t.Fatalf("a hook changed the persistent mode: %v",runner.calls)
    }
}

func TestOneOffDependencyRejectedBeforeDeploymentMutation(t *testing.T) {
    root:=testRoot(t)
    r:=infrastructureMigrationFixture(t,root)
    path:=filepath.Join(root,"deploy","infrastructure","compose.yml")
    raw,err:=os.ReadFile(path)
    if err!=nil{t.Fatal(err)}
    raw=[]byte(strings.Replace(string(raw),"image: postgres:17-alpine","image: postgres:17-alpine\n    depends_on: [migrate]",1))
    if err:=os.WriteFile(path,raw,0644);err!=nil{t.Fatal(err)}
    runner:=&fakeRunner{}
    err=(Controller{Root:root,Runner:runner}).Deploy(context.Background(),r)
    if err==nil||!strings.Contains(err.Error(),"depends on one-off service"){t.Fatalf("expected dependency rejection: %v",err)}
    if len(runner.calls)!=0{t.Fatalf("invalid contract reached Docker: %v",runner.calls)}
    if _,err:=os.Stat(filepath.Join(root,".bluegreen","state.json"));!os.IsNotExist(err){t.Fatal("invalid contract persisted state")}
}

func TestOneOffCleanupFailureCanRetryWithoutStartingTheTaskEarly(t *testing.T) {
    root:=testRoot(t)
    r:=infrastructureMigrationFixture(t,root)
    runner:=&fakeRunner{failOn:"ps -aq --no-trunc --filter label=com.docker.compose.project=demo-infrastructure"}
    c:=Controller{Root:root,Runner:runner}
    if err:=c.Deploy(context.Background(),r);err==nil{t.Fatal("cleanup failure ignored")}
    if callIndex(runner.calls,"infrastructure/compose.yml"," up -d ")>=0||callIndex(runner.calls,"--entrypoint alembic migrate")>=0{t.Fatal("started infrastructure after failed cleanup")}
    runner.failOn=""
    runner.calls=nil
    if err:=c.Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    cleanup:=callIndex(runner.calls,"ps -aq --no-trunc --filter label=com.docker.compose.project=demo-infrastructure")
    up:=callIndex(runner.calls,"infrastructure/compose.yml"," up -d")
    hook:=callIndex(runner.calls,"--entrypoint alembic migrate")
    if cleanup<0||up<=cleanup||hook<=up{t.Fatalf("incorrect retry order: %v",runner.calls)}
    if callIndex(runner.calls,"rm --stop --force")>=0{t.Fatal("used the retired cleanup mechanism")}
}

func TestOneOffReclassificationCannotRemoveRetainedPersistentService(t *testing.T){
    root:=testRoot(t)
    r:=infrastructureMigrationFixture(t,root)
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    cfg.Lifecycle.OneOffServices=nil
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    if err:=c.Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    before:=stateBytes(t,root)
    cfg.Lifecycle.OneOffServices=[]string{"migrate"}
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    r.Version="v2"
    runner.calls=nil
    if err:=c.Deploy(context.Background(),r);err==nil||!strings.Contains(err.Error(),"retained slot requires it"){t.Fatalf("unsafe reclassification: %v",err)}
    if stateBytes(t,root)!=before||callIndex(runner.calls," up -d ")>=0||callIndex(runner.calls,"container stop")>=0||callIndex(runner.calls,"rm --stop --force")>=0{
        t.Fatal("reclassification mutated a retained service")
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
    if callIndex(runner.calls,"label=com.docker.compose.service=migrate")>=0 {
        t.Fatalf("a built infrastructure service is not an application slot service: %v",runner.calls)
    }
    // Recovery and rollback re-validate the retained secrets with the same rule.
    if err:=c.Deploy(context.Background(),func()Release{x:=r;x.Version="v2";return x}());err!=nil{t.Fatal(err)}
    if err:=c.Rollback(context.Background(),"demo");err!=nil{t.Fatal(err)}
}

// Historical behavior is admitted only by a verified retained record,
// not by the local or archive transport of a new release.
func TestHistoricalReleaseKeepsVerifiedRollbackWithoutAdmittingNewDeployments(t *testing.T) {
    root:=testRoot(t)
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    cfg.Version=1
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    historical:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  database:\n    build:\n      context: ../..\n      dockerfile: Dockerfile\n"
    infra:=filepath.Join(root,"deploy","infrastructure","compose.yml")
    if err:=os.WriteFile(infra,[]byte(historical),0644);err!=nil{t.Fatal(err)}
    r:=release("v1")
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    if err:=c.Deploy(context.Background(),r);err==nil||!strings.Contains(err.Error(),"configuration version 2"){
        t.Fatalf("historical version admitted as a new release: %v",err)
    }
    if len(runner.calls)!=0{t.Fatalf("invalid contract reached Docker: %v",runner.calls)}
    _,id,err:=retainTestBundle(root)
    if err!=nil{t.Fatal(err)}
    record:=slotRecord{Release:r,Slot:"blue",Bundle:id,Hash:bundleReleaseHash(releaseHashForRevision(r,""),id)}
    if _,err:=retainedSlotRoot(root,record);err!=nil{t.Fatal(err)}
    invalid:=record
    invalid.Hash=strings.Repeat("0",64)
    if _,err:=retainedSlotRoot(root,invalid);err==nil{t.Fatal("unverified historical identity accepted")}
    state:=State{ActiveVersion:r.Version,ActiveSlot:record.Slot,ActiveBundle:id,ActiveHash:record.Hash,ActiveImages:r.Images,ActiveRoutes:r.Routes}
    if err:=saveState(filepath.Join(root,".bluegreen"),state);err!=nil{t.Fatal(err)}
    if err:=c.Recover(context.Background(),r.Project);err!=nil{t.Fatal(err)}
    // A replacement uses the current contract and a pinned infrastructure image.
    cfg.Version=config.CurrentVersion
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(infra,[]byte(historical+"    image: \"${DATABASE_IMAGE}\"\n"),0644);err!=nil{t.Fatal(err)}
    next:=release("v2")
    next.Images["database"]="ghcr.io/example/database@sha256:"+strings.Repeat("b",64)
    if err:=c.Deploy(context.Background(),next);err!=nil{t.Fatal(err)}
    if err:=c.Rollback(context.Background(),r.Project);err!=nil{t.Fatal(err)}
    final,err:=readState(filepath.Join(root,".bluegreen"))
    if err!=nil||final.ActiveBundle!=id||final.ActiveVersion!=r.Version{t.Fatalf("history not preserved: %+v %v",final,err)}
}

func TestNewLocalAndArchiveReleasesRequireInfrastructureImage(t *testing.T) {
    for _,remote:=range []bool{false,true}{
        root:=testRoot(t)
        infra:=filepath.Join(root,"deploy","infrastructure","compose.yml")
        manifest:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  database:\n    build:\n      context: ../..\n    image: \"${DATABASE_IMAGE}\"\n"
        if err:=os.WriteFile(infra,[]byte(manifest),0644);err!=nil{t.Fatal(err)}
        r:=release("v1")
        var err error
        runner:=&remoteTestRunner{}
        c:=Controller{Root:root,Runner:runner}
        if remote {
            destination:=filepath.Join(t.TempDir(),"demo")
            if err:=os.Mkdir(destination,0700);err!=nil{t.Fatal(err)}
            prepareTestEdge(t,destination,&fakeRunner{})
            registerTestProject(t,destination)
            archive:=filepath.Join(destination,"bundle.tgz")
            id,packErr:=PackBundle(root,archive)
            if packErr!=nil{t.Fatal(packErr)}
            c.Root=destination
            c.EnvFile=filepath.Join(destination,".env")
            err=c.DeployArchive(context.Background(),r,archive,id)
        } else {
            err=c.Deploy(context.Background(),r)
        }
        if err==nil{t.Fatalf("accepted missing infrastructure image, remote=%t",remote)}
        if !remote&&!strings.Contains(err.Error(),"has no immutable release image"){t.Fatalf("wrong local rejection: %v",err)}
        if len(runner.calls)!=0{t.Fatalf("invalid contract reached Docker mutation: %v",runner.calls)}
        if _,statErr:=os.Stat(filepath.Join(c.Root,".bluegreen","state.json"));!os.IsNotExist(statErr){t.Fatal("invalid contract persisted state")}
    }
}

func TestRetainedReleaseRequiresExactDeclaredImageSet(t *testing.T) {
    root:=testRoot(t)
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    cfg.Version=1
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    // A historical contract that explicitly declared a release image cannot
    // use its version to excuse a missing digest.
    infra:="services:\n  database:\n    build:\n      context: ../..\n    image: \"${DATABASE_IMAGE}\"\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(infra),0644);err!=nil{t.Fatal(err)}
    r:=release("v1")
    if _,err:=validateReleaseContract(root,r,historicalImageEvidenceVersion);err==nil{t.Fatal("accepted missing declared historical infrastructure image")}
    r.Images["database"]="ghcr.io/example/database@sha256:"+strings.Repeat("b",64)
    if _,err:=validateReleaseContract(root,r,historicalImageEvidenceVersion);err!=nil{t.Fatal(err)}
    r.Images["unknown"]="ghcr.io/example/unknown@sha256:"+strings.Repeat("d",64)
    if _,err:=validateReleaseContract(root,r,historicalImageEvidenceVersion);err==nil{t.Fatal("accepted unrelated historical image")}
    delete(r.Images,"unknown")
    delete(r.Images,"api")
    if _,err:=validateReleaseContract(root,r,historicalImageEvidenceVersion);err==nil{t.Fatal("accepted missing historical application image")}
}

func TestAutomaticReconciliationRejectsDifferentRelease(t *testing.T) {
    root:=testRoot(t)
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    r:=release("v1")
    if err:=c.Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    s,err:=readState(filepath.Join(root,".bluegreen"))
    if err!=nil{t.Fatal(err)}
    c.Automatic=true
    c.ExpectedActiveHash=s.ActiveHash
    runner.calls=nil
    if err:=c.Deploy(context.Background(),release("v2"));err==nil{t.Fatal("automatic reconciliation accepted an uncommitted release")}
    if len(runner.calls)!=0{t.Fatalf("uncommitted release reached Docker: %v",runner.calls)}
}


func TestUnifiedInfrastructurePullFailureBlocksStartupAndCutover(t *testing.T){
    root:=testRoot(t)
    r:=infrastructureMigrationFixture(t,root)
    runner:=&fakeRunner{failOn:"pull --policy missing migrate postgres"}
    err:=(Controller{Root:root,Runner:runner}).Deploy(context.Background(),r)
    if err==nil||!strings.Contains(err.Error(),"pull infrastructure images"){t.Fatalf("expected infrastructure pull failure: %v",err)}
    if callIndex(runner.calls,"infrastructure/compose.yml"," up ")>=0||callIndex(runner.calls,"--entrypoint alembic")>=0||callIndex(runner.calls,"deploy/compose.yml up ")>=0{
        t.Fatal("operation executed after failed unified pull")
    }
    s:=readTestState(t,root)
    if s.ActiveVersion!=""||s.Pending==nil{t.Fatalf("failed pull lost deployment intent or committed traffic: %+v",s)}
    if ref:=s.Pending.Target.ExternalImages["postgres"];ref==""{t.Fatal("external digest was not journaled before acquisition")}
    if len(s.Pending.AcquiredImages)!=0{t.Fatal("failed acquisition claimed an image without evidence")}
}
