package server

import (
    "bytes"
    "context"
    "errors"
    "flag"
    "fmt"
    "io"
    "os"
    "os/exec"
    "os/user"
    "path/filepath"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
    "github.com/jmeiracorbal/docker-blue-green/internal/deploy"
    "github.com/jmeiracorbal/docker-blue-green/internal/edge"
    "github.com/jmeiracorbal/docker-blue-green/internal/openbao"
)

func asDeploymentUser(ctx context.Context,account string,input io.Reader,out io.Writer,args ...string)error{
    executable,err:=os.Executable()
    if err!=nil{return err}
    command:=exec.CommandContext(ctx,"/usr/sbin/runuser",append([]string{"-u",account,"--",executable},args...)...)
    command.Env=[]string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin","LC_ALL=C"}
    command.Stdin=input
    command.Stdout=out
    command.Stderr=out
    return command.Run()
}
func configureServer(ctx context.Context,args []string,out io.Writer)error{
    flags:=flag.NewFlagSet("server configure",flag.ContinueOnError)
    flags.SetOutput(out)
    account:=flags.String("user","","deployment user")
    key:=flags.String("public-key-file","","CI public key")
    email:=flags.String("acme-email","","shared TLS contact")
    external:=flags.String("external-openbao","","existing HTTPS OpenBao origin")
    domain:=flags.String("openbao-domain","","managed OpenBao HTTPS hostname")
    recovery:=flags.String("recovery-file","","administrator recovery bundle")
    token:=flags.String("admin-token-file","","administrator token file")
    if err:=flags.Parse(args);err!=nil{return err}
    if os.Geteuid()!=0||flags.NArg()!=0||!accountPattern.MatchString(*account)||*account=="root"||*key==""||((*recovery=="")==(*token==""))||((*external=="")==(*domain=="")){
        return errors.New("invalid server configuration; run the server installer as administrator")
    }
    if *external!=""&&*recovery!=""{return errors.New("external OpenBao requires an administrator token file")}
    if err:=setup(ctx,*account,*key,out);err!=nil{return err}
    edgeArgs:=[]string{"server","edge"}
    if *email!=""{edgeArgs=append(edgeArgs,"--acme-email",*email)}
    if err:=asDeploymentUser(ctx,*account,nil,out,edgeArgs...);err!=nil{return err}
    network:=""
    if *domain!=""{
        u,err:=user.Lookup(*account)
        if err!=nil{return err}
        root:=filepath.Join(u.HomeDir,".local","share","docker-blue-green","edge")
        network,err=(edge.Manager{Root:root}).Network()
        if err!=nil{return err}
    }
    cfg,health,err:=openbao.PrepareHost(ctx,*external,*domain,network)
    if err!=nil{return err}
    if cfg.Mode=="managed"{
        if !health.Initialized{
            if *recovery==""{return errors.New("new managed OpenBao requires a protected recovery destination")}
            if err:=openbao.InitializeManaged(ctx,*recovery);err!=nil{return err}
        }else if health.Sealed{
            if *recovery==""{return errors.New("sealed managed OpenBao requires administrator recovery material")}
            if err:=openbao.UnsealManaged(ctx,*recovery);err!=nil{return err}
        }
        ca,err:=openbao.ManagedCA()
        if err!=nil{return err}
        if err:=asDeploymentUser(ctx,*account,bytes.NewReader(ca),out,"server","openbao","ingress","--host",cfg.PublicHost);err!=nil{return err}
    }
    if err:=openbao.ConfigureHostAuthorization(ctx,*account,*recovery,*token);err!=nil{return err}
    _,err=fmt.Fprintln(out,"Blue-Green server configured. No project registration required.")
    return err
}
func inviteProject(ctx context.Context,args []string,out io.Writer)error{
    if os.Geteuid()!=0||len(args)!=1||args[0]==""||args[0]=="edge"||args[0]=="bluegreen-openbao"{return errors.New("usage: sudo bluegreen server invite PROJECT")}
    project:=args[0]
    if err:=(config.Document{Version:1,Project:project}).Validate(false);err!=nil{return err}
    account,err:=openbao.DeploymentAccount()
    if err!=nil{return err}
    if err:=asDeploymentUser(ctx,account,nil,out,"server","project","--project",project);err!=nil{return errors.New("cannot prepare deployment project")}
    code,err:=openbao.InviteProject(ctx,project)
    if err!=nil{return err}
    _,err=fmt.Fprintf(out,"Project: %s\nConnection code: %s\nExpires in 15 minutes; use once in bluegreen configure.\n",project,code)
    return err
}
func runOpenBao(ctx context.Context,args []string,input io.Reader,out io.Writer)error{
    if len(args)==0{return errors.New("usage: bluegreen server openbao unseal")}
    switch args[0]{
    case "unseal":
        flags:=flag.NewFlagSet("server openbao unseal",flag.ContinueOnError)
        flags.SetOutput(out)
        recovery:=flags.String("recovery-file","","protected administrator recovery file")
        if err:=flags.Parse(args[1:]);err!=nil{return err}
        if flags.NArg()!=0||*recovery==""{return errors.New("usage: sudo bluegreen server openbao unseal --recovery-file FILE")}
        if err:=openbao.UnsealManaged(ctx,*recovery);err!=nil{return err}
        _,err:=fmt.Fprintln(out,"Managed OpenBao unsealed.")
        return err
    case "ingress":
        flags:=flag.NewFlagSet("server openbao ingress",flag.ContinueOnError)
        flags.SetOutput(out)
        host:=flags.String("host","","managed host")
        if err:=flags.Parse(args[1:]);err!=nil{return err}
        if flags.NArg()!=0||*host==""{return errors.New("invalid managed ingress arguments")}
        home,err:=currentHome()
        if err!=nil{return err}
        ca,err:=io.ReadAll(io.LimitReader(input,(64<<10)+1))
        if err!=nil||len(ca)>64<<10{return errors.New("invalid managed ingress certificate")}
        root:=filepath.Join(home,".local","share","docker-blue-green","edge")
        return (edge.Manager{Root:root,Runner:deploy.ExecRunner{}}).PublishOpenBao(ctx,*host,ca)
    default:return errors.New("usage: bluegreen server openbao unseal")
    }
}
