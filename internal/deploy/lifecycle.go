package deploy

import (
    "context"
    "crypto/sha256"
    "encoding/hex"
    "encoding/json"
    "fmt"
    "sort"
    "time"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
)

// lifecycleFingerprint ties an active release to the lifecycle contract that
// prepared it. A changed migration/check definition needs a new release.
func lifecycleFingerprint(lifecycle *config.Lifecycle) (string, error) {
    if lifecycle == nil { return "",nil }
    data,err:=json.Marshal(lifecycle)
    if err!=nil{return "",err}
    digest:=sha256.Sum256(data)
    return hex.EncodeToString(digest[:]),nil
}

// runLifecycle executes commands as argv, not through a host or container
// shell. A step targets the inactive application Compose project, or the
// shared infrastructure Compose when its service is built from the repository.
// Each operation is at-least-once across retries; migrations must be idempotent.
func (c Controller) runLifecycle(
    ctx context.Context, root, app, infra string, built map[string]bool, release Release, slot, stage string,
    steps []config.LifecycleStep,
) error {
    for i,step:=range steps {
        stepCtx,cancel:=context.WithTimeout(ctx,time.Duration(step.TimeoutSeconds)*time.Second)
        err:=c.runLifecycleStep(stepCtx,root,app,infra,built,release,slot,step)
        cancel()
        if err!=nil {
            return fmt.Errorf("lifecycle %s[%d] service %s: %w",stage,i,step.Service,err)
        }
    }
    return nil
}

func (c Controller) runLifecycleStep(
    ctx context.Context, root, app, infra string, built map[string]bool, release Release, slot string,
    step config.LifecycleStep,
) error {
    compose:=app
    if built[step.Service] {
        if infra=="" { return fmt.Errorf("infrastructure Compose is missing")}
        compose,slot=infra,"blue"
    }
    args:=[]string{"run","--rm","--no-deps","-T","--pull","never","--entrypoint",step.Entrypoint,step.Service}
    args=append(args,step.Args...)
    return c.run(ctx,root,compose,release,slot,args...)
}

// infrastructureStartServices names the shared services that start with the
// infrastructure. A built service that a lifecycle step runs once is left out:
// it exits when done, which `up --wait` would report as a failed start. A nil
// list starts every service; start is false when nothing remains to start.
func infrastructureStartServices(root string, cfg config.Document) (services []string, start bool, err error) {
    if cfg.Lifecycle==nil { return nil,true,nil }
    built,err:=config.InfrastructureBuildServices(root)
    if err!=nil { return nil,false,err }
    once:=map[string]bool{}
    for _,step:=range append(append([]config.LifecycleStep(nil),cfg.Lifecycle.BeforeStart...),cfg.Lifecycle.BeforeSwitch...) {
        if built[step.Service] { once[step.Service]=true }
    }
    if len(once)==0 { return nil,true,nil }
    all,err:=config.InfrastructureServiceNames(root)
    if err!=nil { return nil,false,err }
    for name:=range all {
        if !once[name] { services=append(services,name) }
    }
    sort.Strings(services)
    return services,len(services)>0,nil
}
