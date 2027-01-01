package deploy

import (
    "context"
    "crypto/sha256"
    "encoding/hex"
    "encoding/json"
    "errors"
    "fmt"
    "os"
    "path/filepath"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
)

// deploymentIdentity binds the resolved external OCI references to the
// immutable release, bundle and secret revision. Historical records with
// no such evidence keep their original identity; no digests are invented.
func deploymentIdentity(r Release,revision,bundle string,external map[string]string)string{
    base:=bundleReleaseHash(releaseHashForRevision(r,revision),bundle)
    if len(external)==0{return base}
    data,_:=json.Marshal(external) // string map: deterministic and infallible
    digest:=sha256.Sum256(append([]byte(base+":external-images:"),data...))
    return hex.EncodeToString(digest[:])
}

func selectImageReferences(images map[string]string,services []string)map[string]string{
    refs:=make(map[string]string,len(services))
    for _,service:=range services{refs[service]=images[service]}
    return refs
}

func validateExternalImages(images map[string]string)error{
    for service,ref:=range images{
        canonical,_,err:=parseImageReference(ref)
        if err!=nil||canonical!=ref||!servicePattern.MatchString(service){
            return errors.New("invalid external infrastructure image identity")
        }
    }
    return nil
}

func requireExternalImages(plan config.ExecutionPlan,images map[string]string)error{
    if err:=validateExternalImages(images);err!=nil{return err}
    if len(images)!=len(plan.ExternalInfrastructureImages){
        return errors.New("external infrastructure image identities are incomplete; publish a new release")
    }
    for _,service:=range plan.ExternalInfrastructureImages{
        if _,ok:=images[service];!ok{return fmt.Errorf("missing resolved external infrastructure image for %s",service)}
    }
    return nil
}

// Historical retained contracts are authenticated using their recorded hash.
// They protect their recorded release images and live container references;
// they cannot retroactively claim images for which no digest was recorded.
func validateRetainedExternalImages(source string,cfg config.Document,images map[string]string)error{
    if len(images)==0{return nil}
    plan,err:=cfg.ExecutionPlan(source)
    if err!=nil{return err}
    return requireExternalImages(plan,images)
}

// resolveExternalImages uses the native Compose registry digest resolver.
// It does not pull layers or change the input bundle. Only declared external
// service references enter the resolution; managed release digests remain
// authoritative. The result is journaled before acquisition begins.
func (c Controller) resolveExternalImages(ctx context.Context,root,compose string,r Release,plan config.ExecutionPlan)(map[string]string,error){
    scope:=infrastructureScope(r)
    model,err:=c.resolveComposeModel(ctx,root,compose,r,scope.slot,scope.phase,"--resolve-image-digests")
    if err!=nil{return nil,err}
    if model.Name!=scope.project||len(model.Services)!=len(plan.InfrastructureImages)+len(plan.ExternalInfrastructureImages){
        return nil,errors.New("resolved infrastructure differs from the declared execution plan")
    }
    for _,service:=range plan.InfrastructureImages{
        expected,_,expectedErr:=parseImageReference(r.Images[service])
        actual,_,actualErr:=parseImageReference(model.Services[service].Image)
        if expectedErr!=nil||actualErr!=nil||expected!=actual{
            return nil,fmt.Errorf("resolved infrastructure image for %s differs from the release digest",service)
        }
    }
    images:=make(map[string]string,len(plan.ExternalInfrastructureImages))
    for _,service:=range plan.ExternalInfrastructureImages{
        ref,_,err:=parseImageReference(model.Services[service].Image)
        if err!=nil{return nil,fmt.Errorf("external infrastructure image for %s could not be resolved to a sha256 digest",service)}
        images[service]=ref
    }
    return images,nil
}

const infrastructureImageLockName = "infrastructure-images.json"

// stageInfrastructureImageLock renders the authenticated image references as
// a native Compose image override. It is an execution artifact owned by the
// deployment transaction, not a second contract or an edited deployment
// bundle. Stable-state pruning and recovery remove it even if preparation
// or writing was interrupted before the intent was committed.
func stageInfrastructureImageLock(root string,images map[string]string)(string,error){
    if len(images)==0{return "",errors.New("cannot stage an empty infrastructure image lock")}
    if err:=validateExternalImages(images);err!=nil{return "",err}
    services:=map[string]map[string]string{}
    for service,ref:=range images{services[service]=map[string]string{"image":ref}}
    data,err:=json.Marshal(map[string]any{"services":services})
    if err!=nil{return "",err}
    dir:=filepath.Join(root,".bluegreen")
    path:=filepath.Join(dir,infrastructureImageLockName)
    f,err:=os.OpenFile(path,os.O_WRONLY|os.O_CREATE|os.O_EXCL,0600)
    if err!=nil{return "",err}
    _,writeErr:=f.Write(append(data,'\n'))
    syncErr:=f.Sync()
    closeErr:=f.Close()
    if err:=errors.Join(writeErr,syncErr,closeErr);err!=nil{return "",err}
    if err:=syncDirectory(dir);err!=nil{return "",err}
    return path,nil
}

func removeInfrastructureImageLock(root string)error{
    dir:=filepath.Join(root,".bluegreen")
    path:=filepath.Join(dir,infrastructureImageLockName)
    info,err:=os.Lstat(path)
    if errors.Is(err,os.ErrNotExist){return nil}
    if err!=nil{return err}
    if !info.Mode().IsRegular(){return errors.New("unsafe infrastructure image lock artifact")}
    if err:=os.Remove(path);err!=nil{return err}
    return syncDirectory(dir)
}
