package deploy

import (
    "context"
    "errors"
    "fmt"
)

func validatePullEvidence(inventory *imageInventory,p *transition)error{
    if len(p.PullIntent)==0&&len(p.AcquiredImages)==0{return nil}
    if p.Operation!=operationDeploy||inventory==nil{return errors.New("image pull evidence requires a managed deployment")}
    if err:=validateImageReferences(p.PullIntent);err!=nil{return err}
    if err:=validateImageReferences(p.AcquiredImages);err!=nil{return err}
    refs,err:=releaseReferences(p.Target)
    if err!=nil{return err}
    declared:=map[string]bool{}
    for _,ref:=range refs{declared[ref]=true}
    for _,refs:=range [][]string{p.PullIntent,p.AcquiredImages}{
        for _,ref:=range refs{
            if !declared[ref]{return errors.New("image pull evidence is outside the pending release")}
        }
    }
    return nil
}

// pullReleaseImages records exactly which authorized references were absent
// before invoking Compose. An abandoned release may own those references only
// after their actual presence is observed. A pre-existing image is not owned
// merely because it was named by an unsuccessful release.
func (c Controller) pullReleaseImages(ctx context.Context,root,dir string,s *State,compose string,r Release,scope runtimeScope,targets map[string]runtimeTarget)error{
    if s.Pending==nil||s.Pending.Operation!=operationDeploy||len(s.Pending.PullIntent)!=0||len(targets)==0{
        return errors.New("invalid image pull transaction")
    }
    if err:=s.verifyImageDaemon(c.daemonID);err!=nil{return err}
    env:=c.environment(r,scope.slot)
    before,err:=c.listLocalImages(ctx,root,env)
    if err!=nil{return err}
    absent:=map[string]bool{}
    for _,target:=range targets{
        key,_,err:=parseImageReference(target.reference)
        if err!=nil{return err}
        if _,present:=before.references[key];!present{absent[key]=true}
    }
    s.Pending.PullIntent=sortedKeys(absent)
    if err:=validatePullEvidence(s.ImageInventory,s.Pending);err!=nil{return err}
    if len(s.Pending.PullIntent)>0{
        if err:=saveState(dir,*s);err!=nil{return err}
    }
    pullErr:=c.run(ctx,root,compose,r,scope.slot,append([]string{"pull","--policy","missing"},sortedKeys(targets)...)...)
    // Also observe a partial pull. Cancellation or an unavailable daemon
    // leaves the durable intent intact for explicit recovery.
    if err:=errors.Join(pullErr,c.observePull(ctx,root,dir,s));err!=nil{return err}
    // A successful Compose command is not evidence that every declared image
    // is locally available. Fail before startup rather than implicitly pulling
    // a missing release image outside the acquisition transaction.
    for _,service:=range sortedKeys(targets){
        if _,err:=c.localImageID(ctx,root,r,scope,service,targets[service].reference);err!=nil{return err}
    }
    return nil
}

// observePull resolves a recorded acquisition intent under the same verified
// daemon scope. A crash before the command creates no candidate unless the
// exact, previously absent immutable reference is actually present.
func (c Controller) observePull(ctx context.Context,root,dir string,s *State)error{
    p:=s.Pending
    if p==nil||len(p.PullIntent)==0{return nil}
    if err:=validatePullEvidence(s.ImageInventory,p);err!=nil{return err}
    if err:=s.verifyImageDaemon(c.daemonID);err!=nil{return err}
    local,err:=c.listLocalImages(ctx,root,c.environment(p.Target.Release,p.Target.Slot))
    if err!=nil{return fmt.Errorf("observe acquired images: %w",err)}
    acquired:=map[string]bool{}
    for _,ref:=range p.AcquiredImages{acquired[ref]=true}
    for _,ref:=range p.PullIntent{
        if _,present:=local.references[ref];present{acquired[ref]=true}
    }
    p.AcquiredImages=sortedKeys(acquired)
    p.PullIntent=nil
    return saveState(dir,*s)
}
