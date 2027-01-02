// Package hostscope defines the single managed deployment scope of a local
// Docker daemon. Its binding is provisioned explicitly, not inferred from
// project paths during deployment.
package hostscope

import (
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "os"
    "path/filepath"
    "strings"
    "syscall"
)

const VolumeName = "bluegreen-host-scope"
const rootLabel = "io.bluegreen.scope.root"
const daemonLabel = "io.bluegreen.scope.daemon"
const versionLabel = "io.bluegreen.scope.version"

type Runner interface {
    Output(context.Context,string,[]string,string,...string)(string,error)
}

// LockDirectory coordinates enrollment, host provisioning and deployment
// against the same directory inode. Edge and project locks protect their
// separate resources; the host lock is always acquired first.
func LockDirectory(path string, wait bool)(func(),error){
    info,err:=os.Lstat(path)
    if err!=nil{return nil,err}
    if !info.IsDir(){return nil,errors.New("managed lock path is not a directory")}
    file,err:=os.Open(path)
    if err!=nil{return nil,err}
    opened,err:=file.Stat()
    if err!=nil||!os.SameFile(info,opened){
        file.Close()
        return nil,errors.New("managed lock directory changed")
    }
    flags:=syscall.LOCK_EX
    if !wait{flags|=syscall.LOCK_NB}
    if err:=syscall.Flock(int(file.Fd()),flags);err!=nil{
        file.Close()
        return nil,fmt.Errorf("another managed server operation is running: %w",err)
    }
    return func(){_ = syscall.Flock(int(file.Fd()),syscall.LOCK_UN);_ = file.Close()},nil
}

type Scope struct {
    Root string
    DaemonID string
}

func (s Scope) output(ctx context.Context,runner Runner,args ...string)(string,error){
    value,err:=runner.Output(ctx,s.Root,os.Environ(),"docker",args...)
    if err!=nil{return "",fmt.Errorf("cannot verify managed Docker scope (%s): %w",args[0],err)}
    return strings.TrimSpace(value),nil
}

func localScope(ctx context.Context,root string,runner Runner)(Scope,error){
    if os.Getenv("DOCKER_HOST")!=""||os.Getenv("DOCKER_CONTEXT")!=""{
        return Scope{},errors.New("managed server requires the local default Docker context")
    }
    resolved,err:=filepath.EvalSymlinks(root)
    if err!=nil{return Scope{},err}
    resolved,err=filepath.Abs(resolved)
    if err!=nil{return Scope{},err}
    scope:=Scope{Root:resolved}
    name,err:=scope.output(ctx,runner,"context","show")
    if err!=nil{return Scope{},err}
    if name!="default"{return Scope{},errors.New("managed server requires the default Docker context")}
    endpoint,err:=scope.output(ctx,runner,"context","inspect","default","--format","{{.Endpoints.docker.Host}}")
    if err!=nil{return Scope{},err}
    if endpoint!="unix:///var/run/docker.sock"{return Scope{},errors.New("managed server requires the local Docker socket")}
    daemon,err:=scope.output(ctx,runner,"info","--format","{{.ID}}")
    if err!=nil{return Scope{},err}
    if daemon==""||strings.ContainsAny(daemon," \t\r\n"){return Scope{},errors.New("Docker daemon identity is unavailable")}
    scope.DaemonID=daemon
    return scope,nil
}

func (s Scope) verifyBinding(ctx context.Context,runner Runner)error{
    raw,err:=s.output(ctx,runner,"volume","inspect","--format","{{json .Labels}}",VolumeName)
    if err!=nil{return errors.New("managed Docker scope is unavailable; configure the server explicitly")}
    var labels map[string]string
    if err:=json.Unmarshal([]byte(raw),&labels);err!=nil||
        labels[versionLabel]!="1"||labels[rootLabel]!=s.Root||labels[daemonLabel]!=s.DaemonID{
        return errors.New("Docker daemon is bound to a different or incompatible managed server scope")
    }
    return nil
}

// Verify never creates or adopts a binding. All deployment entrypoints use
// this rule before their first mutation, including local deployment.
func Verify(ctx context.Context,root string,runner Runner)(Scope,error){
    scope,err:=localScope(ctx,root,runner)
    if err!=nil{return Scope{},err}
    if err:=scope.verifyBinding(ctx,runner);err!=nil{return Scope{},err}
    if err:=scope.verifyEdge(ctx,runner);err!=nil{return Scope{},err}
    return scope,nil
}

func (s Scope) verifyEdge(ctx context.Context,runner Runner)error{
    containers,err:=s.output(ctx,runner,"ps","-aq","--no-trunc","--filter","label=com.docker.compose.project=bluegreen-edge","--filter","label=com.docker.compose.service=caddy")
    if err!=nil{return err}
    ids:=strings.Fields(containers)
    if len(ids)>1{return errors.New("multiple shared Edge containers on the Docker daemon")}
    for _,id:=range ids{
        dir,err:=s.output(ctx,runner,"inspect","--type","container","--format","{{index .Config.Labels \"com.docker.compose.project.working_dir\"}}",id)
        if err!=nil{return err}
        resolved,err:=filepath.EvalSymlinks(dir)
        if err!=nil||resolved!=filepath.Join(s.Root,"edge"){
            return errors.New("existing Edge belongs to another managed server scope")
        }
    }
    return nil
}

// Bind is called only by explicit Edge provisioning. Docker's unique volume
// name arbitrates concurrent claims even when the proposed directories differ.
// The volume stores labels, not application data, and is never pruned.
func Bind(ctx context.Context,root string,runner Runner)(Scope,error){
    scope,err:=localScope(ctx,root,runner)
    if err!=nil{return Scope{},err}
    if err:=scope.verifyEdge(ctx,runner);err!=nil{return Scope{},err}
    // Docker volume create is idempotent and does not replace existing
    // labels. Verification after creation is mandatory.
    name,err:=scope.output(ctx,runner,"volume","create","--driver","local","--label",versionLabel+"=1","--label",rootLabel+"="+scope.Root,"--label",daemonLabel+"="+scope.DaemonID,VolumeName)
    if err!=nil{return Scope{},err}
    if name!=VolumeName{return Scope{},errors.New("unexpected managed scope volume identity")}
    if err:=scope.verifyBinding(ctx,runner);err!=nil{return Scope{},err}
    return scope,nil
}
