package deploy

import (
    "context"
    "crypto/sha256"
    "encoding/hex"
    "encoding/json"
    "fmt"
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
// shared infrastructure Compose for any resolved infrastructure image.
// Each operation is at-least-once across retries; migrations must be idempotent.
func (c Controller) runLifecycle(
    ctx context.Context, root, app, infra string, infrastructureImages map[string]string, release Release, slot, stage string,
    steps []config.LifecycleStep,
) error {
    for i,step:=range steps {
        stepCtx,cancel:=context.WithTimeout(ctx,time.Duration(step.TimeoutSeconds)*time.Second)
        err:=c.runLifecycleStep(stepCtx,root,app,infra,infrastructureImages,release,slot,step)
        cancel()
        if err!=nil {
            return fmt.Errorf("lifecycle %s[%d] service %s: %w",stage,i,step.Service,err)
        }
    }
    return nil
}

func (c Controller) runLifecycleStep(
    ctx context.Context, root, app, infra string, infrastructureImages map[string]string, release Release, slot string,
    step config.LifecycleStep,
) error {
    compose,scope:=app,applicationScope(release,slot)
    image:=release.Images[step.Service]
    if ref,ok:=infrastructureImages[step.Service];ok{
        image=ref
        if infra=="" { return fmt.Errorf("infrastructure Compose is missing")}
        compose,scope=infra,infrastructureScope(release)
    }
    targets,err:=c.resolvedRuntimeTargets(ctx,root,compose,release,scope,map[string]string{step.Service:image},false)
    if err!=nil{return err}
    target:=targets[step.Service]
    before,err:=c.localImageID(ctx,root,release,scope,step.Service,target.reference)
    if err!=nil{return err}
    // The resolved service selects the exact immutable reference. With
    // --pull never, no --build, and no dependency startup, Compose must use
    // the already verified local image. Synchronous success proves exit 0;
    // --rm leaves no task container behind.
    args:=[]string{"run","--rm","--no-deps","-T","--pull","never","--entrypoint",step.Entrypoint,step.Service}
    args=append(args,step.Args...)
    if err:=c.run(ctx,root,compose,release,scope.slot,args...);err!=nil{return err}
    after,err:=c.localImageID(ctx,root,release,scope,step.Service,target.reference)
    if err!=nil{return err}
    if before!=after{return fmt.Errorf("lifecycle service %s local immutable image identity changed",step.Service)}
    return nil
}
