package deploy

import (
    "context"
    "errors"
    "path/filepath"
    "strings"
)

// reconcileInfrastructureContainers retires engine-owned shared services
// only after they are absent from both authenticated retained slot plans.
// Never remove a volume, a network, or a container of another project.
// Recovery and same-release retries run this same stable maintenance path.
func (c Controller) reconcileInfrastructureContainers(ctx context.Context,p imageProject)error{
    if p.state.Pending!=nil||p.state.Phase!=""{return errors.New("cannot retire infrastructure of an incomplete transaction")}
    if p.state.ActiveVersion==""&&p.state.ImageInventory==nil{return nil}
    scope:=p.project+"-infrastructure"
    env:=c.environment(p.state.active(p.project).Release,p.state.ActiveSlot)
    list:=func()(string,error){
        value,err:=c.Runner.Output(ctx,p.root,env,"docker","ps","-aq","--no-trunc","--filter","label=com.docker.compose.project="+scope)
        if err!=nil{return "",safeFailure(ctx,"maintenance","list_infrastructure","indeterminate","cannot verify infrastructure container inventory",err)}
        return value,nil
    }
    raw,err:=list()
    if err!=nil{return err}
    const format="{{index .Config.Labels \"com.docker.compose.project\"}}\t{{index .Config.Labels \"com.docker.compose.service\"}}\t{{index .Config.Labels \"com.docker.compose.project.working_dir\"}}\t{{index .Config.Labels \"com.docker.compose.oneoff\"}}\t{{.State.Running}}"
    type obsoleteContainer struct{id string;running bool}
    var obsolete []obsoleteContainer
    for _,id:=range strings.Fields(raw){
        if !containerIDPattern.MatchString(id){return errors.New("invalid infrastructure container identity")}
        evidence,err:=c.Runner.Output(ctx,p.root,env,"docker","inspect","--type","container","--format",format,id)
        if err!=nil{return safeFailure(ctx,"maintenance","inspect_infrastructure","indeterminate","cannot verify infrastructure ownership",err)}
        fields:=strings.Split(evidence,"\t")
        if len(fields)!=5||fields[0]!=scope||!servicePattern.MatchString(fields[1])||
            (fields[3]!="True"&&fields[3]!="False")||(fields[4]!="true"&&fields[4]!="false"){
            return errors.New("invalid infrastructure container ownership evidence")
        }
        if fields[3]=="False"&&p.persistentServices[fields[1]]{continue}
        // Compose records the immutable bundle working directory. It may
        // have been pruned already; the exact engine-owned path is required
        // even then. Never infer ownership from a name or repository prefix.
        if !filepath.IsAbs(fields[2])||filepath.Clean(fields[2])!=fields[2]{return errors.New("invalid infrastructure bundle working directory")}
        relative,err:=filepath.Rel(filepath.Join(p.root,".bluegreen","bundles"),fields[2])
        parts:=strings.Split(relative,string(filepath.Separator))
        if err!=nil||len(parts)!=3||!bundleIDPattern.MatchString(parts[0])||parts[1]!="deploy"||parts[2]!="infrastructure"{
            return errors.New("obsolete infrastructure lacks an engine-owned bundle identity")
        }
        obsolete=append(obsolete,obsoleteContainer{id,fields[4]=="true"})
    }
    // Complete all ownership checks before making any destructive operation.
    for _,container:=range obsolete{
        if container.running{
            if err:=c.Runner.Run(ctx,p.root,env,"docker","container","stop",container.id);err!=nil{
                return safeFailure(ctx,"maintenance","stop_obsolete_infrastructure","indeterminate","cannot stop obsolete infrastructure",err)
            }
        }
        if err:=c.Runner.Run(ctx,p.root,env,"docker","container","rm",container.id);err!=nil{
            return safeFailure(ctx,"maintenance","remove_obsolete_infrastructure","indeterminate","cannot remove obsolete infrastructure",err)
        }
    }
    if len(obsolete)>0{
        remaining,err:=list()
        if err!=nil{return err}
        present:=map[string]bool{}
        for _,id:=range strings.Fields(remaining){present[id]=true}
        for _,container:=range obsolete{if present[container.id]{return errors.New("obsolete infrastructure container remains after removal")}}
    }
    return nil
}
