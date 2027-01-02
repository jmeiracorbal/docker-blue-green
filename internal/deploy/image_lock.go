package deploy

import (
    "context"
    "crypto/sha256"
    "encoding/hex"
    "encoding/json"
    "errors"
    "fmt"
    "maps"
    "os"
    "path/filepath"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
)

const (
    // Version zero is the original, unversioned journal encoding. It is
    // recognized only for authenticated historical records, never for a
    // new deployment or an incomplete deployment being recovered.
    historicalImageEvidenceVersion=0
    currentImageEvidenceVersion=1
)

// deploymentIdentity binds the evidence format as well as all resolved
// external references, including the empty set, to the release identity.
func deploymentIdentity(r Release,revision,bundle string,version int,external map[string]string)string{
    base:=bundleReleaseHash(releaseHashForRevision(r,revision),bundle)
    if version==historicalImageEvidenceVersion{return base}
    // The empty map and its omitted persisted representation are the same
    // complete evidence set, not distinct deployment identities.
    if len(external)==0{external=nil}
    data,_:=json.Marshal(external) // string map: deterministic and infallible
    digest:=sha256.Sum256(append([]byte(fmt.Sprintf("%s:image-evidence:%d:",base,version)),data...))
    return hex.EncodeToString(digest[:])
}

func validateImageEvidence(version int,external map[string]string)error{
    switch version{
    case historicalImageEvidenceVersion:
        if len(external)!=0{return errors.New("historical image evidence cannot contain resolved external images")}
    case currentImageEvidenceVersion:
    default:
        return errors.New("unsupported image evidence version")
    }
    return validateExternalImages(external)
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
func validateResolvedContract(source string,r Release,version int,images map[string]string)(config.Document,error){
    if err:=validateImageEvidence(version,images);err!=nil{return config.Document{},err}
    cfg,err:=validateReleaseContract(source,r,version)
    if err!=nil{return config.Document{},err}
    if version==historicalImageEvidenceVersion{return cfg,nil}
    plan,err:=cfg.ExecutionPlan(source)
    if err!=nil{return config.Document{},err}
    if err:=requireExternalImages(plan,images);err!=nil{return config.Document{},err}
    return cfg,nil
}

// recoveredImageResolution retains only the latest recovered deployment's
// authenticated external resolution. It does not occupy a rollback slot,
// retain secret snapshots, or protect its abandoned images from cleanup.
// Its bundle is retained until another deployment consumes or supersedes it.
type recoveredImageResolution struct{
    Release Release `json:"release"`
    Bundle string `json:"bundle"`
    ExternalImages map[string]string `json:"external_images"`
    Identity string `json:"identity"`
}

func (r recoveredImageResolution) validate(project string)error{
    if r.Release.Project!=project||!bundleIDPattern.MatchString(r.Bundle)||len(r.ExternalImages)==0{
        return errors.New("invalid recovered image resolution")
    }
    if err:=Validate(r.Release);err!=nil{return err}
    if err:=validateExternalImages(r.ExternalImages);err!=nil{return err}
    if r.Identity!=deploymentIdentity(r.Release,"",r.Bundle,currentImageEvidenceVersion,r.ExternalImages){
        return errors.New("recovered image resolution differs from its identity")
    }
    return nil
}

func (r recoveredImageResolution) verify(root,project string)error{
    if err:=r.validate(project);err!=nil{return err}
    source,err:=bundleDirectory(root,r.Bundle)
    if err!=nil{return err}
    _,err=validateResolvedContract(source,r.Release,currentImageEvidenceVersion,r.ExternalImages)
    return err
}

// Match every retained resolution through the same contract. Multiple slots
// may refer to a release after secret rotation, but must agree on its images.
func (s State) externalResolution(root string,r Release,bundle string)(map[string]string,bool,error){
    var images map[string]string
    found:=false
    match:=func(release Release,recordedBundle string,external map[string]string)error{
        if release.Version!=r.Version{return nil}
        if !maps.Equal(release.Images,r.Images){return errors.New("release version already retained with different OCI digests; publish a new version")}
        if hash(release)!=hash(r)||recordedBundle!=bundle{return errors.New("release version already retained with a different manifest or bundle; publish a new version")}
        if found&&!maps.Equal(images,external){return errors.New("conflicting image resolutions for the same retained release")}
        images,found=external,true
        return nil
    }
    for _,record:=range []slotRecord{s.active(r.Project),s.previous(r.Project)}{
        if err:=match(record.Release,record.Bundle,record.ExternalImages);err!=nil{return nil,false,err}
    }
    if s.ImageInventory!=nil&&s.ImageInventory.Recovered!=nil{
        recovered:=s.ImageInventory.Recovered
        if err:=recovered.verify(root,r.Project);err!=nil{return nil,false,err}
        if err:=match(recovered.Release,recovered.Bundle,recovered.ExternalImages);err!=nil{return nil,false,err}
    }
    return images,found,nil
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
