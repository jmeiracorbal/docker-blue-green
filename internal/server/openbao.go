package server

import (
    "bufio"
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
    "regexp"
    "strings"
    "time"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
    "github.com/jmeiracorbal/docker-blue-green/internal/edge"
    "github.com/jmeiracorbal/docker-blue-green/internal/openbao"
)

func asDeploymentUser(ctx context.Context,account string,input io.Reader,out io.Writer,args ...string)error{
    executable,err:=os.Executable()
    if err!=nil{return err}
    command:=exec.CommandContext(ctx,"/usr/sbin/runuser",append([]string{"-u",account,"--",executable,"--internal-server-worker"},args...)...)
    command.Env=[]string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin","LC_ALL=C"}
    command.Stdin=input
    command.Stdout=out
    command.Stderr=out
    return command.Run()
}
func readCIKey(path string)(string,error){
    info,err:=os.Stat(path)
    if err!=nil{return "",err}
    if !info.Mode().IsRegular(){return "",errors.New("SSH public key must be a regular file")}
    file,err:=os.Open(path)
    if err!=nil{return "",err}
    defer file.Close()
    return readPublicKey(file)
}

func validateServerSpec(s serverSpec)error{
    if !accountPattern.MatchString(s.User)||s.User=="root"{return errors.New("invalid deployment account")}
    if key,err:=readPublicKey(strings.NewReader(s.PublicKey));err!=nil||key!=s.PublicKey{return errors.New("invalid CI public key")}
    if s.ACMEEmail==""{return errors.New("Edge requires CADDY_ACME_EMAIL")}
    if !regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+$`).MatchString(s.ACMEEmail){return errors.New("invalid ACME email")}
    if err:=edge.ValidateHostPorts(s.HTTPPort,s.HTTPSPort);err!=nil{return err}
    if (s.External=="")== (s.Hostname=="")|| (s.RecoveryFile=="")== (s.AdminTokenFile==""){return errors.New("choose one OpenBao backend and one administrator credential file")}
    if s.External!=""{
        if _,err:=openbao.SelectHost(s.External);err!=nil{return err}
        if s.RecoveryFile!=""||strings.TrimRight(s.External,"/")!=s.External{return errors.New("external OpenBao requires its canonical HTTPS origin and administrator token file")}
    }else if err:=openbao.ValidatePublicHostname(s.Hostname);err!=nil{return err}
    for _,path:=range []string{s.RecoveryFile,s.AdminTokenFile}{
        if path!=""&&(!filepath.IsAbs(path)||strings.ContainsAny(path,"\r\n\x00")){return errors.New("administrator credential requires an absolute path")}
    }
    return nil
}

// Configure edits one complete desired server specification. Omitted flags
// retain the explicitly stored settings, not environment-derived alternatives.
func desiredServerSpec(args []string,input io.Reader,out io.Writer,state serverState)(serverSpec,error){
    var desired serverSpec
    current:=state.Applied
    if state.Pending!=nil{current=state.Pending}
    if current!=nil{desired=*current}
    flags:=flag.NewFlagSet("server configure",flag.ContinueOnError)
    flags.SetOutput(out)
    account:=flags.String("user",desired.User,"deployment user")
    key:=flags.String("public-key-file","","CI Ed25519 public key file")
    email:=flags.String("acme-email",desired.ACMEEmail,"shared TLS contact")
    httpPort:=flags.String("http-port",desired.HTTPPort,"Edge host HTTP port (default 80; change only for isolated environments)")
    httpsPort:=flags.String("https-port",desired.HTTPSPort,"Edge host HTTPS port (default 443; change only for isolated environments)")
    external:=flags.String("external-openbao",desired.External,"existing HTTPS OpenBao origin")
    domain:=flags.String("openbao-domain",desired.Hostname,"public DNS hostname OpenBao will use after provisioning")
    recovery:=flags.String("recovery-file",desired.RecoveryFile,"administrator recovery bundle")
    token:=flags.String("admin-token-file",desired.AdminTokenFile,"administrator token file")
    if err:=flags.Parse(args);err!=nil{return desired,err}
    if flags.NArg()!=0{return desired,errors.New("unexpected server configuration arguments")}
    if len(args)==0{
        if current==nil{return desired,errors.New("run the server installer to establish initial configuration")}
        reader:=bufio.NewReader(input)
        ask:=func(label,old string)(string,error){
            if _,err:=fmt.Fprintf(out,"%s [%s]: ",label,old);err!=nil{return "",err}
            value,err:=reader.ReadString('\n')
            if err!=nil{return "",errors.New("server configuration input ended")}
            value=strings.TrimSpace(value)
            if value==""{return old,nil}
            return value,nil
        }
        var err error
        if desired.Hostname!=""{
            *domain,err=ask("Public DNS hostname OpenBao will use after provisioning",desired.Hostname)
            if err!=nil{return desired,err}
        }
        *email,err=ask("ACME email",desired.ACMEEmail)
        if err!=nil{return desired,err}
        *key,err=ask("New CI Ed25519 public key file (empty keeps current key)","")
        if err!=nil{return desired,err}
        if desired.RecoveryFile!=""{
            *recovery,err=ask("Protected administrator recovery file",desired.RecoveryFile)
        }else{
            *token,err=ask("Protected administrator token file",desired.AdminTokenFile)
        }
        if err!=nil{return desired,err}
        answer,err:=ask("Apply and reconcile the entire server? (yes/no)","no")
        if err!=nil{return desired,err}
        if answer!="yes"{return desired,errors.New("server configuration cancelled")}
    }
    supplied:=map[string]bool{}
    flags.Visit(func(f *flag.Flag){supplied[f.Name]=true})
    if supplied["external-openbao"]&&!supplied["openbao-domain"]{*domain=""}
    if supplied["openbao-domain"]&&!supplied["external-openbao"]{*external=""}
    if supplied["recovery-file"]&&!supplied["admin-token-file"]{*token=""}
    if supplied["admin-token-file"]&&!supplied["recovery-file"]{*recovery=""}
    if *key!=""{
        value,err:=readCIKey(*key)
        if err!=nil{return desired,err}
        desired.PublicKey=value
    }else if supplied["public-key-file"]{return desired,errors.New("CI public key file cannot be empty")}
    desired.User,desired.ACMEEmail=*account,*email
    desired.HTTPPort,desired.HTTPSPort=*httpPort,*httpsPort
    desired.External,desired.Hostname=strings.TrimRight(*external,"/"),*domain
    desired.RecoveryFile,desired.AdminTokenFile=*recovery,*token
    if err:=validateServerSpec(desired);err!=nil{return desired,err}
    if current!=nil&&(current.User!=desired.User||current.External!=desired.External){
        return desired,errors.New("deployment account or OpenBao backend already configured differently; explicit migration required")
    }
    if current!=nil{
        currentHTTP,currentHTTPS:=current.edgePorts()
        wantHTTP,wantHTTPS:=desired.edgePorts()
        if currentHTTP!=wantHTTP||currentHTTPS!=wantHTTPS{
            return desired,errors.New("Edge host ports already configured differently; explicit migration required")
        }
    }
    return desired,nil
}

func configureServer(ctx context.Context,args []string,input io.Reader,out io.Writer)error{
    unlock,err:=lockServer()
    if err!=nil{return err}
    defer unlock()
    state,err:=loadServerState(serverStatePath)
    if err!=nil{return err}
    desired,err:=desiredServerSpec(args,input,out,state)
    if err!=nil{return err}
    previous:=state.Applied
    state.Pending=&desired
    if err:=saveServerState(serverStatePath,state);err!=nil{return err}
    applyErr:=reconcileServer(ctx,desired,out)
    if applyErr==nil{applyErr=saveServerState(serverStatePath,serverState{Applied:&desired})}
    if applyErr==nil{
        _,err=fmt.Fprintln(out,"Blue-Green server configured and reconciled.")
        return err
    }
    if previous==nil{return fmt.Errorf("initial configuration incomplete; run server configure to resume: %w",applyErr)}
    // Compensate an explicitly failed transaction using the same reconciler.
    // A failed rollback leaves Pending durable and blocks new enrollments.
    restore,cancel:=context.WithTimeout(context.Background(),3*time.Minute)
    defer cancel()
    if err:=reconcileServer(restore,*previous,out);err!=nil{return errors.Join(applyErr,fmt.Errorf("server rollback incomplete: %w",err))}
    if err:=saveServerState(serverStatePath,serverState{Applied:previous});err!=nil{return errors.Join(applyErr,fmt.Errorf("cannot commit restored server state: %w",err))}
    return fmt.Errorf("server configuration failed; previous configuration restored: %w",applyErr)
}

func reconcileServer(ctx context.Context,s serverSpec,out io.Writer)error{
    if err:=systemCommand(ctx,nil,"systemctl","start","docker.service");err!=nil{return err}
    if err:=systemCommand(ctx,nil,"sshd","-t");err!=nil{return err}
    if err:=systemCommand(ctx,nil,"systemctl","is-active","--quiet","ssh.service","ssh.socket");err!=nil{return err}
    if err:=setup(ctx,s.User,s.PublicKey,out);err!=nil{return err}
    if err:=asDeploymentUser(ctx,s.User,nil,out,"edge",s.ACMEEmail,s.HTTPPort,s.HTTPSPort);err!=nil{return err}
    network:=""
    if s.Hostname!=""{
        u,err:=user.Lookup(s.User)
        if err!=nil{return err}
        root:=filepath.Join(u.HomeDir,".local","share","docker-blue-green","edge")
        network,err=(edge.Manager{Root:root}).Network()
        if err!=nil{return err}
    }
    cfg,health,err:=openbao.PrepareHost(ctx,s.External,network)
    if err!=nil{return err}
    if cfg.Mode=="managed"{
        if !health.Initialized{
            if s.RecoveryFile==""{return errors.New("new managed OpenBao requires a protected recovery destination")}
            if err:=openbao.InitializeManaged(ctx,s.RecoveryFile);err!=nil{return err}
        }else if health.Sealed{
            if s.RecoveryFile==""{return errors.New("sealed managed OpenBao requires administrator recovery material")}
            if err:=openbao.UnsealManaged(ctx,s.RecoveryFile);err!=nil{return err}
        }
        ca,err:=openbao.ManagedCA()
        if err!=nil{return err}
        if err:=asDeploymentUser(ctx,s.User,bytes.NewReader(ca),out,"ingress",s.Hostname);err!=nil{return err}
    }
    if err:=openbao.ReconcileProjects(ctx,s.User,s.RecoveryFile,s.AdminTokenFile);err!=nil{return err}
    if cfg.Mode=="managed"{
        if err:=openbao.VerifyPublicEndpoint(ctx,s.User,s.RecoveryFile,s.AdminTokenFile,s.origin());err!=nil{return err}
    }
    return nil
}

func inviteProject(ctx context.Context,args []string,out io.Writer)error{
    if len(args)!=1||args[0]==""||args[0]=="edge"||args[0]=="bluegreen-openbao"{return errors.New("usage: sudo bluegreen server invite PROJECT")}
    project:=args[0]
    if err:=(config.Document{Version:1,Project:project}).Validate(false);err!=nil{return err}
    unlock,err:=lockServer()
    if err!=nil{return err}
    defer unlock()
    state,err:=loadServerState(serverStatePath)
    if err!=nil{return err}
    if state.Applied==nil||state.Pending!=nil{return errors.New("configure the Blue-Green server before inviting projects")}
    s:=*state.Applied
    if err:=asDeploymentUser(ctx,s.User,nil,out,"project",project);err!=nil{return fmt.Errorf("cannot prepare deployment project: %w",err)}
    code,err:=openbao.InviteProject(ctx,project,s.User,s.RecoveryFile,s.AdminTokenFile,s.origin())
    if err!=nil{return err}
    _,err=fmt.Fprintf(out,"Project: %s\nConnection code: %s\nExpires in 15 minutes; use once in bluegreen configure.\n",project,code)
    return err
}
func runOpenBao(ctx context.Context,args []string,out io.Writer)error{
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
    default:return errors.New("usage: bluegreen server openbao unseal")
    }
}
