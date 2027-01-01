package deploy

import (
    "context"
    "errors"
    "fmt"
    "os"
    "path/filepath"
    "reflect"
    "strings"
    "syscall"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
)

// The shared Edge root defines one managed server. Use the same directory
// lock as server provisioning and enrollment, before taking any project lock.
// Every deployment, recovery, rollback and historical adoption participates.
func lockImageHost(root string) (func(),error) {
    base:=filepath.Dir(root)
    info,err:=os.Lstat(base)
    if err!=nil{return nil,err}
    if !info.IsDir(){return nil,errors.New("invalid managed server directory")}
    file,err:=os.Open(base)
    if err!=nil{return nil,err}
    opened,err:=file.Stat()
    if err!=nil||!os.SameFile(info,opened){file.Close();return nil,errors.New("managed server directory changed")}
    if err:=syscall.Flock(int(file.Fd()),syscall.LOCK_EX|syscall.LOCK_NB);err!=nil{
        file.Close()
        return nil,fmt.Errorf("another managed server operation is running: %w",err)
    }
    return func(){_ = syscall.Flock(int(file.Fd()),syscall.LOCK_UN);_ = file.Close()},nil
}

// imageInventory is persisted in the existing transition journal. Only
// generations actually displaced from committed slots and references from
// abandoned, authenticated deployment targets enter it. There is no
// repository discovery or invented pre-upgrade history.
type imageInventory struct {
    Project string `json:"project"`
    History []imageGeneration `json:"history,omitempty"`
    Candidates []string `json:"candidates,omitempty"`
}

type imageGeneration struct {
    Identity string `json:"identity"`
    Images []string `json:"images"`
}

func imageDigest(ref string) (string,error) {
    repository,digest,ok:=strings.Cut(ref,"@")
    if !ok||repository==""||strings.ContainsAny(repository," \t\r\n")||!digestPattern.MatchString(ref)||strings.Contains(digest,"@"){
        return "",errors.New("invalid immutable image reference")
    }
    return digest,nil
}

func validateImageReferences(refs []string)error{
    seen:=map[string]bool{}
    for _,ref:=range refs{
        if _,err:=imageDigest(ref);err!=nil{return err}
        if seen[ref]{return errors.New("duplicate image inventory reference")}
        seen[ref]=true
    }
    return nil
}

func validateImageInventory(inventory *imageInventory,project string)error{
    if inventory==nil{return nil}
    if inventory.Project!=project||!projectPattern.MatchString(project){
        return errors.New("image inventory differs from project identity")
    }
    seen:=map[string]bool{}
    for _,generation:=range inventory.History{
        if !bundleIDPattern.MatchString(generation.Identity)||seen[generation.Identity]||len(generation.Images)==0{
            return errors.New("invalid committed image generation")
        }
        seen[generation.Identity]=true
        if err:=validateImageReferences(generation.Images);err!=nil{return err}
    }
    return validateImageReferences(inventory.Candidates)
}

func (s *State) inventory(project string)(*imageInventory,error){
    if err:=validateImageInventory(s.ImageInventory,project);err!=nil{return nil,err}
    if s.ImageInventory==nil{s.ImageInventory=&imageInventory{Project:project}}
    return s.ImageInventory,nil
}

func releaseReferences(r Release)[]string{
    refs:=map[string]bool{}
    for _,ref:=range r.Images{refs[ref]=true}
    return sortedKeys(refs)
}

// Secret revisions and slot changes do not create new image generations.
func generationIdentity(record slotRecord)string{
    return bundleReleaseHash(hash(record.Release),record.Bundle)
}

func (s *State) rememberEvictedGeneration(project string)error{
    inventory,err:=s.inventory(project)
    if err!=nil{return err}
    previous:=s.previous(project)
    if previous.Release.Version==""{return nil}
    generation:=imageGeneration{generationIdentity(previous),releaseReferences(previous.Release)}
    history:=[]imageGeneration{generation}
    for _,old:=range inventory.History{
        if old.Identity!=generation.Identity{history=append(history,old)}
    }
    inventory.History=history
    return nil
}

func (s *State) rememberAbandonedImages(project string,release Release)error{
    inventory,err:=s.inventory(project)
    if err!=nil{return err}
    inventory.queue(releaseReferences(release))
    return nil
}

func (i *imageInventory) queue(refs []string){
    pending:=map[string]bool{}
    for _,ref:=range i.Candidates{pending[ref]=true}
    for _,ref:=range refs{pending[ref]=true}
    i.Candidates=sortedKeys(pending)
}

// A generation held by a slot is never counted towards additional retention.
// Trim the history only against the authenticated active contract, after
// commit or recovery. A failed deployment cannot advance the generation list.
func (s *State) applyImageRetention(project string,retain int)error{
    if s.ImageInventory==nil{return nil}
    inventory,err:=s.inventory(project)
    if err!=nil{return err}
    slots:=map[string]bool{}
    keep:=map[string]bool{}
    for _,record:=range []slotRecord{s.active(project),s.previous(project)}{
        if record.Release.Version!=""{
            slots[generationIdentity(record)]=true
            for _,ref:=range record.Release.Images{keep[ref]=true}
        }
    }
    var history []imageGeneration
    for _,generation:=range inventory.History{
        if slots[generation.Identity]||len(history)>=retain{
            inventory.queue(generation.Images)
            continue
        }
        history=append(history,generation)
        for _,ref:=range generation.Images{keep[ref]=true}
    }
    inventory.History=history
    var candidates []string
    for _,ref:=range inventory.Candidates{
        // If this project still owns the reference, its next eviction will
        // requeue it. Do not maintain redundant deletion metadata.
        if !keep[ref]{candidates=append(candidates,ref)}
    }
    inventory.Candidates=candidates
    return nil
}

type imageProject struct {
    root,project string
    state State
}

// Older installations have no inventory. Derive only their slot identities
// from authenticated retained bundles; never enumerate repository history.
func imageStateProject(root string,s State)(string,error){
    if s.ImageInventory!=nil{return s.ImageInventory.Project,nil}
    bundle:=s.ActiveBundle
    if bundle==""&&s.Pending!=nil{bundle=s.Pending.Target.Bundle}
    if bundle==""{
        if s.ActiveVersion!=""||s.PreviousVersion!=""||s.Pending!=nil||s.Phase!=""{
            return "",errors.New("unverified historical project image references; migrate retained bundles first")
        }
        return "",nil
    }
    source,err:=bundleDirectory(root,bundle)
    if err!=nil{return "",err}
    cfg,err:=config.Load(source)
    if err!=nil{return "",err}
    return cfg.Project,nil
}

func imageProjects(root,project string,s State)([]imageProject,error){
    entries,err:=os.ReadDir(filepath.Dir(root))
    if err!=nil{return nil,err}
    projects:=[]imageProject{{root,project,s}}
    seen:=map[string]bool{project:true}
    for _,entry:=range entries{
        path:=filepath.Join(filepath.Dir(root),entry.Name())
        if path==root||entry.Name()=="edge"{continue}
        if entry.Type()&os.ModeSymlink!=0&&projectPattern.MatchString(entry.Name()){
            return nil,errors.New("unsafe project directory in managed server")
        }
        if !entry.IsDir(){continue}
        stateDir:=filepath.Join(path,".bluegreen")
        info,err:=os.Lstat(stateDir)
        if errors.Is(err,os.ErrNotExist){continue}
        if err!=nil{return nil,err}
        if !info.IsDir(){return nil,errors.New("unsafe project deployment state directory")}
        info,err=os.Lstat(filepath.Join(stateDir,"state.json"))
        if errors.Is(err,os.ErrNotExist){continue}
        if err!=nil{return nil,err}
        if !info.Mode().IsRegular(){return nil,errors.New("unsafe project deployment state file")}
        state,err:=readState(stateDir)
        if err!=nil{return nil,err}
        name,err:=imageStateProject(path,state)
        if err!=nil{return nil,err}
        if name==""{continue}
        if seen[name]{return nil,errors.New("duplicate project identity in managed server")}
        seen[name]=true
        projects=append(projects,imageProject{path,name,state})
    }
    return projects,nil
}

// Verify every recorded reference before any Docker deletion. Pending
// transactions protect their targets and their untrimmed history. An unknown
// or incomplete retained contract blocks cleanup rather than guessing.
func (p *imageProject) verifyAndTrim()error{
    s:=&p.state
    // A previous state write may have renamed the file but not synced the
    // directory. Confirm durability for every project before deletion.
    if err:=syncDirectory(filepath.Join(p.root,".bluegreen"));err!=nil{return err}
    if err:=validateTransition(*s,p.project);err!=nil{return err}
    records:=[]slotRecord{s.active(p.project),s.previous(p.project)}
    if s.Pending!=nil{records=append(records,s.Pending.Target)}
    retain:=0
    for i,record:=range records{
        if record.Release.Version==""{continue}
        source,err:=retainedSlotRoot(p.root,record)
        if err!=nil{return err}
        if i==0{
            cfg,err:=config.Load(source)
            if err!=nil{return err}
            retain=cfg.ImageRetention()
        }
    }
    if s.Pending!=nil{return nil}
    before:=s.ImageInventory
    if before==nil{return nil}
    copy:=*before
    s.ImageInventory=&copy
    if err:=s.applyImageRetention(p.project,retain);err!=nil{return err}
    if reflect.DeepEqual(before,s.ImageInventory){return nil}
    return saveState(filepath.Join(p.root,".bluegreen"),*s)
}

func (p imageProject) protectedImages()[]string{
    set:=map[string]bool{}
    s:=p.state
    records:=[]slotRecord{s.active(p.project),s.previous(p.project)}
    if s.Pending!=nil{records=append(records,s.Pending.Target)}
    for _,record:=range records{
        for _,ref:=range record.Release.Images{set[ref]=true}
    }
    if s.ImageInventory!=nil{
        for _,generation:=range s.ImageInventory.History{
            for _,ref:=range generation.Images{set[ref]=true}
        }
    }
    return sortedKeys(set)
}

// Docker Hub can display its canonical library references without the
// registry or library prefix. Normalize only these equivalent names and
// strip a tag from a digest-qualified reference; never match prefixes.
func imageReferenceKey(ref string)string{
    name,digest,_:=strings.Cut(ref,"@")
    lastSlash:=strings.LastIndex(name,"/")
    if colon:=strings.LastIndex(name,":");colon>lastSlash{name=name[:colon]}
    name=strings.TrimPrefix(strings.TrimPrefix(name,"docker.io/"),"index.docker.io/")
    first,_,slash:=strings.Cut(name,"/")
    if !slash{name="library/"+name}
    if !strings.ContainsAny(first,".:")&&first!="localhost"||strings.HasPrefix(name,"library/"){
        name="docker.io/"+name
    }
    return name+"@"+digest
}

func validLocalImageID(id string)bool{
    return strings.HasPrefix(id,"sha256:")&&bundleIDPattern.MatchString(strings.TrimPrefix(id,"sha256:"))
}

type localImage struct{reference,id string}

func (c Controller) listLocalImages(ctx context.Context,root string,env []string)(map[string]localImage,error){
    raw,err:=c.Runner.Output(ctx,root,env,"docker","image","ls","--all","--no-trunc","--digests","--format","{{.Repository}}@{{.Digest}}\t{{.ID}}")
    if err!=nil{return nil,safeFailure(ctx,"maintenance","list_images","indeterminate","cannot verify local image inventory",err)}
    images:=map[string]localImage{}
    for _,line:=range strings.Split(strings.TrimSpace(raw),"\n"){
        if line==""{continue}
        ref,id,ok:=strings.Cut(line,"\t")
        if !ok||!validLocalImageID(id){return nil,errors.New("invalid local image inventory evidence")}
        if strings.HasSuffix(ref,"@<none>"){continue}
        if _,err:=imageDigest(ref);err!=nil{return nil,err}
        key:=imageReferenceKey(ref)
        if existing,ok:=images[key];ok&&existing.id!=id{return nil,errors.New("ambiguous local image reference")}
        images[key]=localImage{ref,id}
    }
    return images,nil
}

func (c Controller) runtimeImageIDs(ctx context.Context,root string,env []string)(map[string]bool,error){
    raw,err:=c.Runner.Output(ctx,root,env,"docker","ps","-aq","--no-trunc")
    if err!=nil{return nil,safeFailure(ctx,"maintenance","list_containers","indeterminate","cannot verify container image references",err)}
    ids:=map[string]bool{}
    for _,container:=range strings.Fields(raw){
        if !containerIDPattern.MatchString(container){return nil,errors.New("invalid runtime container identity")}
        id,err:=c.Runner.Output(ctx,root,env,"docker","inspect","--type","container","--format","{{.Image}}",container)
        if err!=nil{return nil,safeFailure(ctx,"maintenance","inspect_container","indeterminate","cannot verify container image reference",err)}
        if !validLocalImageID(id){return nil,errors.New("invalid runtime image identity")}
        ids[id]=true
    }
    return ids,nil
}

// reconcileImages runs under the shared host lock, using all authenticated
// project states and all Docker containers (including stopped containers).
// Only exact journal-owned candidates may be removed; never force removal,
// prune ancestors, or delete registry content. Failed work stays durable.
func (c Controller) reconcileImages(ctx context.Context,root string,s State,project string)error{
    if s.Pending!=nil||s.Phase!=""{return errors.New("cannot prune images of an incomplete transaction")}
    projects,err:=imageProjects(root,project,s)
    if err!=nil{return err}
    for i:=range projects{
        if err:=projects[i].verifyAndTrim();err!=nil{return fmt.Errorf("verify managed image references: %w",err)}
    }
    protected:=map[string]bool{}
    candidates:=map[string]bool{}
    for _,p:=range projects{
        for _,ref:=range p.protectedImages(){protected[ref]=true}
        if p.state.Pending==nil&&p.state.ImageInventory!=nil{
            for _,ref:=range p.state.ImageInventory.Candidates{candidates[ref]=true}
        }
    }
    if len(candidates)==0{return nil}
    env:=c.environment(s.active(project).Release,s.ActiveSlot)
    local,err:=c.listLocalImages(ctx,root,env)
    if err!=nil{return err}
    protectedDigests,protectedIDs:=map[string]bool{},map[string]bool{}
    for ref:=range protected{
        digest,err:=imageDigest(ref)
        if err!=nil{return err}
        protectedDigests[digest]=true
        if image,ok:=local[imageReferenceKey(ref)];ok{protectedIDs[image.id]=true}
    }
    eligible:=map[string]localImage{}
    done:=map[string]bool{}
    for ref:=range candidates{
        digest,err:=imageDigest(ref)
        if err!=nil{return err}
        image,ok:=local[imageReferenceKey(ref)]
        if !ok{done[ref]=true;continue}
        if protectedDigests[digest]||protectedIDs[image.id]{continue}
        eligible[imageReferenceKey(ref)]=image
    }
    var failures []error
    if len(eligible)>0{
        runtime,err:=c.runtimeImageIDs(ctx,root,env)
        if err!=nil{return err}
        attempted:=map[string]error{}
        for _,key:=range sortedKeys(eligible){
            image:=eligible[key]
            if runtime[image.id]{continue}
            err:=c.Runner.Run(ctx,root,env,"docker","image","rm","--no-prune",image.reference)
            if err!=nil{err=safeFailure(ctx,"maintenance","remove_image","indeterminate","cannot remove an unreferenced release image",err)}
            attempted[key]=err
        }
        if len(attempted)>0{
            after,err:=c.listLocalImages(ctx,root,env)
            if err!=nil{
                for _,failure:=range attempted{if failure!=nil{failures=append(failures,failure)}}
                return errors.Join(append(failures,err)...)
            }
            for ref:=range candidates{
                if _,ok:=after[imageReferenceKey(ref)];!ok{done[ref]=true}
            }
            // Confirm absence, even when Docker returned an error: another
            // exact alias removed earlier may already have removed the image.
            for _,key:=range sortedKeys(attempted){
                if _,present:=after[key];!present{continue}
                failure:=attempted[key]
                if failure==nil{failure=errors.New("removed image reference is still present in Docker")}
                failures=append(failures,failure)
            }
        }
    }
    for i:=range projects{
        p:=&projects[i]
        inventory:=p.state.ImageInventory
        if p.state.Pending!=nil||inventory==nil{continue}
        var remaining []string
        for _,ref:=range inventory.Candidates{if !done[ref]{remaining=append(remaining,ref)}}
        if reflect.DeepEqual(inventory.Candidates,remaining){continue}
        inventory.Candidates=remaining
        if err:=saveState(filepath.Join(p.root,".bluegreen"),p.state);err!=nil{failures=append(failures,err)}
    }
    return errors.Join(failures...)
}
