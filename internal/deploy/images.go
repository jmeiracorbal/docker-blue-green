package deploy

import (
    "context"
    "errors"
    "fmt"
    "os"
    "path/filepath"
    "reflect"
    "strings"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
)

// imageInventory is persisted in the existing transition journal. Only
// generations actually displaced from committed slots and references from
// abandoned, authenticated deployment targets enter it. There is no
// repository discovery or invented pre-upgrade history.
type imageInventory struct {
    Project string `json:"project"`
    DaemonID string `json:"daemon_id"`
    History []imageGeneration `json:"history,omitempty"`
    Candidates []string `json:"candidates,omitempty"`
    Recovered *recoveredImageResolution `json:"recovered,omitempty"`
}

type imageGeneration struct {
    Identity string `json:"identity"`
    Images []string `json:"images"`
}

func validateImageReferences(refs []string)error{
    seen:=map[string]bool{}
    for _,ref:=range refs{
        key,_,err:=parseImageReference(ref)
        if err!=nil{return err}
        if key!=ref||seen[key]{return errors.New("noncanonical or duplicate image inventory reference")}
        seen[key]=true
    }
    return nil
}

func validateImageInventory(inventory *imageInventory,project string)error{
    if inventory==nil{return nil}
    if inventory.Project!=project||!projectPattern.MatchString(project)||inventory.DaemonID==""||strings.ContainsAny(inventory.DaemonID," \t\r\n"){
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
    if inventory.Recovered!=nil{if err:=inventory.Recovered.validate(project);err!=nil{return err}}
    return validateImageReferences(inventory.Candidates)
}

func (s State) verifyImageDaemon(daemonID string)error{
    if s.ImageInventory!=nil&&s.ImageInventory.DaemonID!=daemonID{
        return errors.New("persisted image inventory belongs to a different Docker daemon")
    }
    return nil
}

func (s *State) inventory(project,daemonID string)(*imageInventory,error){
    if err:=validateImageInventory(s.ImageInventory,project);err!=nil{return nil,err}
    if err:=s.verifyImageDaemon(daemonID);err!=nil{return nil,err}
    if daemonID==""{return nil,errors.New("Docker daemon identity is required")}
    if s.ImageInventory==nil{s.ImageInventory=&imageInventory{Project:project,DaemonID:daemonID}}
    return s.ImageInventory,nil
}

func releaseReferences(record slotRecord)([]string,error){
    refs:=map[string]bool{}
    for _,images:=range []map[string]string{record.Release.Images,record.ExternalImages}{
        for _,ref:=range images{
            key,_,err:=parseImageReference(ref)
            if err!=nil{return nil,err}
            refs[key]=true
        }
    }
    return sortedKeys(refs),nil
}

// Secret revisions and slot changes do not create new image generations.
func generationIdentity(record slotRecord)string{
    // Use one generation identity, independent of slot, secrets and the
    // historical serialization format.
    return deploymentIdentity(record.Release,"",record.Bundle,currentImageEvidenceVersion,record.ExternalImages)
}

func (s *State) rememberEvictedGeneration(project,daemonID string)error{
    inventory,err:=s.inventory(project,daemonID)
    if err!=nil{return err}
    previous:=s.previous(project)
    if previous.Release.Version==""{return nil}
    refs,err:=releaseReferences(previous)
    if err!=nil{return err}
    generation:=imageGeneration{generationIdentity(previous),refs}
    history:=[]imageGeneration{generation}
    for _,old:=range inventory.History{
        if old.Identity!=generation.Identity{history=append(history,old)}
    }
    inventory.History=history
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
    inventory:=s.ImageInventory
    if err:=validateImageInventory(inventory,project);err!=nil{return err}
    slots:=map[string]bool{}
    keep:=map[string]bool{}
    for _,record:=range []slotRecord{s.active(project),s.previous(project)}{
        if record.Release.Version!=""{
            slots[generationIdentity(record)]=true
            refs,err:=releaseReferences(record)
            if err!=nil{return err}
            for _,ref:=range refs{keep[ref]=true}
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
    persistentServices map[string]bool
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
    projects:=[]imageProject{{root:root,project:project,state:s}}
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
        projects=append(projects,imageProject{root:path,project:name,state:state})
    }
    return projects,nil
}

// Verify every recorded reference before any Docker deletion. Pending
// transactions protect their targets and their untrimmed history. An unknown
// or incomplete retained contract blocks cleanup rather than guessing.
func (p *imageProject) verifyAndTrim(daemonID string)error{
    s:=&p.state
    // A previous state write may have renamed the file but not synced the
    // directory. Confirm durability for every project before deletion.
    if err:=syncDirectory(filepath.Join(p.root,".bluegreen"));err!=nil{return err}
    if err:=validateTransition(*s,p.project);err!=nil{return err}
    if err:=s.verifyImageDaemon(daemonID);err!=nil{return err}
    retain,err:=p.verifySlots()
    if err!=nil{return err}
    if s.ImageInventory!=nil&&s.ImageInventory.Recovered!=nil{
        if err:=s.ImageInventory.Recovered.verify(p.root,p.project);err!=nil{return err}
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

// Verify the retained contracts and derive persistent infrastructure from
// their actual immutable plans. Preparation and stable maintenance share
// this rule; neither infers ownership from the incoming Compose file.
func (p *imageProject) verifySlots()(int,error){
    s:=&p.state
    records:=[]slotRecord{s.active(p.project),s.previous(p.project)}
    if s.Pending!=nil{records=append(records,s.Pending.Target)}
    retain:=0
    p.persistentServices=map[string]bool{}
    for i,record:=range records{
        if record.Release.Version==""{continue}
        source,err:=retainedSlotRoot(p.root,record)
        if err!=nil{return 0,err}
        cfg,err:=config.Load(source)
        if err!=nil{return 0,err}
        if i==0{retain=cfg.ImageRetention()}
        if i<2 {
            plan,err:=cfg.ExecutionPlan(source)
            if err!=nil{return 0,err}
            for _,service:=range plan.PersistentInfrastructure{p.persistentServices[service]=true}
        }
    }
    return retain,nil
}

func (p imageProject) protectedImages()([]string,error){
    set:=map[string]bool{}
    s:=p.state
    records:=[]slotRecord{s.active(p.project),s.previous(p.project)}
    if s.Pending!=nil{records=append(records,s.Pending.Target)}
    for _,record:=range records{
        refs,err:=releaseReferences(record)
        if err!=nil{return nil,err}
        for _,ref:=range refs{set[ref]=true}
    }
    if s.ImageInventory!=nil{
        for _,generation:=range s.ImageInventory.History{
            for _,ref:=range generation.Images{set[ref]=true}
        }
    }
    return sortedKeys(set),nil
}

type localImageInventory struct{
    references map[string]string
    taggedIDs map[string]bool
}

// The same Docker snapshot supplies acquisition evidence and deletion
// protection. Tags are not owned by a digest-only deployment; protect their
// local image IDs rather than assuming an unrelated tag may be removed.
func (c Controller) listLocalImages(ctx context.Context,root string,env []string)(localImageInventory,error){
    raw,err:=c.Runner.Output(ctx,root,env,"docker","image","ls","--all","--no-trunc","--digests","--format","{{.Repository}}@{{.Digest}}\t{{.ID}}\t{{.Tag}}")
    if err!=nil{return localImageInventory{},safeFailure(ctx,"maintenance","list_images","indeterminate","cannot verify local image inventory",err)}
    images:=localImageInventory{references:map[string]string{},taggedIDs:map[string]bool{}}
    for _,line:=range strings.Split(strings.TrimSpace(raw),"\n"){
        if line==""{continue}
        fields:=strings.Split(line,"\t")
        if len(fields)!=3||!validLocalImageID(fields[1])||fields[2]==""{return localImageInventory{},errors.New("invalid local image inventory evidence")}
        ref,id,tag:=fields[0],fields[1],fields[2]
        if tag!="<none>"{images.taggedIDs[id]=true}
        if strings.HasSuffix(ref,"@<none>"){continue}
        key,_,err:=parseImageReference(ref)
        if err!=nil{return localImageInventory{},err}
        if existing,ok:=images.references[key];ok&&existing!=id{return localImageInventory{},errors.New("ambiguous local image reference")}
        images.references[key]=id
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
        if err:=projects[i].verifyAndTrim(c.daemonID);err!=nil{return fmt.Errorf("verify managed image references: %w",err)}
    }
    // Retire only engine-owned, no-longer-declared infrastructure
    // containers in this stable project, before evaluating image references.
    if err:=c.reconcileInfrastructureContainers(ctx,projects[0]);err!=nil{return err}
    protected:=map[string]bool{}
    candidates:=map[string]bool{}
    for _,p:=range projects{
        refs,err:=p.protectedImages()
        if err!=nil{return err}
        for _,ref:=range refs{protected[ref]=true}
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
        key,digest,err:=parseImageReference(ref)
        if err!=nil{return err}
        protectedDigests[digest]=true
        if id,ok:=local.references[key];ok{protectedIDs[id]=true}
    }
    eligible:=map[string]string{}
    done:=map[string]bool{}
    for ref:=range candidates{
        key,digest,err:=parseImageReference(ref)
        if err!=nil{return err}
        id,ok:=local.references[key]
        if !ok{done[ref]=true;continue}
        if protectedDigests[digest]||protectedIDs[id]||local.taggedIDs[id]{continue}
        eligible[key]=id
    }
    var failures []error
    if len(eligible)>0{
        runtime,err:=c.runtimeImageIDs(ctx,root,env)
        if err!=nil{return err}
        attempted:=map[string]error{}
        for _,key:=range sortedKeys(eligible){
            if runtime[eligible[key]]{continue}
            err:=c.Runner.Run(ctx,root,env,"docker","image","rm","--no-prune",key)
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
                if _,ok:=after.references[ref];!ok{done[ref]=true}
            }
            // Confirm absence, even when Docker returned an error: another
            // exact alias removed earlier may already have removed the image.
            for _,key:=range sortedKeys(attempted){
                if _,present:=after.references[key];!present{continue}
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
