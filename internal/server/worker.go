package server

import (
    "context"
    "errors"
    "fmt"
    "io"
    "path/filepath"
    "runtime"

    "github.com/jmeiracorbal/docker-blue-green/internal/deploy"
    "github.com/jmeiracorbal/docker-blue-green/internal/edge"
)

// RunWorker is the private unprivileged subprocess entry point used by
// runuser. It is not a public server command and never performs root work.
// All operations execute as the deployment account, not the administrator.
func RunWorker(ctx context.Context,args []string,input io.Reader)error{
    if runtime.GOOS!="linux"||len(args)==0{return errors.New("invalid server worker invocation")}
    home,err:=currentHome()
    if err!=nil{return err}
    switch args[0]{
    case "authorize":
        if len(args)!=1{return errors.New("invalid authorization worker arguments")}
        key,err:=readPublicKey(input)
        if err!=nil{return err}
        return authorize(home,key)
    case "edge":
        if len(args)!=4{return errors.New("invalid Edge worker arguments")}
        runner:=deploy.ExecRunner{}
        if err:=checkDocker(ctx,runner);err!=nil{return err}
        settings:=map[string]string{}
        if args[1]!=""{settings["CADDY_ACME_EMAIL"]=args[1]}
        if args[2]!=""{settings["HTTP_PORT"]=args[2]}
        if args[3]!=""{settings["HTTPS_PORT"]=args[3]}
        return prepareHostEdge(ctx,home,settings,runner)
    case "project":
        if len(args)!=2{return errors.New("invalid project worker arguments")}
        _,err:=prepareProject(home,args[1])
        return err
    case "ingress":
        if len(args)!=2||args[1]==""{return errors.New("invalid ingress worker arguments")}
        ca,err:=io.ReadAll(io.LimitReader(input,(64<<10)+1))
        if err!=nil||len(ca)>64<<10{return errors.New("invalid managed ingress certificate")}
        root:=filepath.Join(home,".local","share","docker-blue-green","edge")
        return (edge.Manager{Root:root,Runner:deploy.ExecRunner{}}).PublishOpenBao(ctx,args[1],ca)
    default:return fmt.Errorf("unknown internal server operation %q",args[0])
    }
}
