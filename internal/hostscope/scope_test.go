package hostscope

import (
    "context"
    "encoding/json"
    "errors"
    "os"
    "path/filepath"
    "strings"
    "testing"
)

type daemonRunner struct{
    id string
    labels map[string]string
    edgeDir string
    creates int
}

func (r *daemonRunner) Output(_ context.Context,_ string,_ []string,_ string,args ...string)(string,error){
    switch strings.Join(args," "){
    case "context show":
        return "default",nil
    case "context inspect default --format {{.Endpoints.docker.Host}}":
        return "unix:///var/run/docker.sock",nil
    case "info --format {{.ID}}":
        return r.id,nil
    case "ps -aq --no-trunc --filter label=com.docker.compose.project=bluegreen-edge --filter label=com.docker.compose.service=caddy":
        if r.edgeDir!=""{return strings.Repeat("a",64),nil}
        return "",nil
    case "volume inspect --format {{json .Labels}} "+VolumeName:
        if r.labels==nil{return "",errors.New("no such volume")}
        raw,err:=json.Marshal(r.labels)
        return string(raw),err
    }
    if len(args)>2&&args[0]=="volume"&&args[1]=="create"{
        r.creates++
        if r.labels==nil{
            r.labels=map[string]string{}
            for i,arg:=range args{
                if arg!="--label"{continue}
                key,value,ok:=strings.Cut(args[i+1],"=")
                if !ok{return "",errors.New("invalid scope label")}
                r.labels[key]=value
            }
        }
        return VolumeName,nil
    }
    if len(args)==6&&args[0]=="inspect"&&args[2]=="container"{
        return r.edgeDir,nil
    }
    return "",errors.New("unexpected daemon query")
}

func TestExplicitBindingRejectsAnotherRootAndAnotherDaemon(t *testing.T){
    t.Setenv("DOCKER_HOST","")
    t.Setenv("DOCKER_CONTEXT","")
    first,second:=t.TempDir(),t.TempDir()
    r:=&daemonRunner{id:"daemon-a"}
    ctx:=context.Background()
    if _,err:=Verify(ctx,first,r);err==nil||r.creates!=0{t.Fatal("verification implicitly created a scope")}
    bound,err:=Bind(ctx,first,r)
    if err!=nil{t.Fatal(err)}
    if got,err:=Verify(ctx,first,r);err!=nil||got!=bound{t.Fatalf("binding did not verify: %+v %v",got,err)}
    if _,err:=Verify(ctx,second,r);err==nil{t.Fatal("accepted another deployment root")}
    if _,err:=Bind(ctx,second,r);err==nil{t.Fatal("second root replaced existing daemon scope")}
    if got,err:=Verify(ctx,first,r);err!=nil||got!=bound{t.Fatal("scope changed during rejected binding")}
    r.id="daemon-b"
    if _,err:=Verify(ctx,first,r);err==nil{t.Fatal("accepted another daemon identity")}
    if _,err:=Bind(ctx,first,r);err==nil{t.Fatal("implicitly adopted foreign daemon scope")}
}

func TestBindingCannotTakeOverForeignEdge(t *testing.T){
    t.Setenv("DOCKER_HOST","")
    t.Setenv("DOCKER_CONTEXT","")
    first,second:=t.TempDir(),t.TempDir()
    edgeDir:=filepath.Join(first,"edge")
    if err:=os.Mkdir(edgeDir,0700);err!=nil{t.Fatal(err)}
    r:=&daemonRunner{id:"daemon",edgeDir:edgeDir}
    ctx:=context.Background()
    if _,err:=Bind(ctx,second,r);err==nil||r.creates!=0{t.Fatal("claimed another installation's Edge")}
    if _,err:=Bind(ctx,first,r);err!=nil{t.Fatal(err)}
    foreign:=filepath.Join(second,"edge")
    if err:=os.Mkdir(foreign,0700);err!=nil{t.Fatal(err)}
    r.edgeDir=foreign
    if _,err:=Verify(ctx,first,r);err==nil{t.Fatal("foreign live Edge accepted")}
}

func TestScopeDoesNotUseAnOverriddenDockerContext(t *testing.T){
    t.Setenv("DOCKER_HOST","tcp://other-host:2375")
    r:=&daemonRunner{id:"daemon"}
    if _,err:=Bind(context.Background(),t.TempDir(),r);err==nil||r.creates!=0{t.Fatal("bound a remote daemon")}
}
