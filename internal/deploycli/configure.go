package deploycli

import (
    "bufio"
    "context"
    "errors"
    "flag"
    "fmt"
    "io"
    "os"
    "path/filepath"
    "strconv"
    "strings"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
    "github.com/jmeiracorbal/docker-blue-green/internal/openbao"
    "github.com/jmeiracorbal/docker-blue-green/internal/scaffold"
)

// Configure is the same interactive entry point for every Compose project.
// It writes the declarative project contract, generated Compose and managed workflows.
func Configure(args []string, input io.Reader, output io.Writer, revision string) error {
    flags:=flag.NewFlagSet("configure",flag.ContinueOnError)
    flags.SetOutput(io.Discard)
    dir:=flags.String("dir",".","project directory")
    project:=flags.String("project","","project identity")
    host:=flags.String("host","","public route hostname")
    service:=flags.String("service","","application service")
    port:=flags.Int("port",0,"container TCP port")
    regHost:=flags.String("registry-host","","OCI registry hostname")
    regRepo:=flags.String("registry-repository","","OCI image namespace")
    regUser:=flags.String("registry-username","","OCI login account (not a token)")
    deployHost:=flags.String("deploy-host","","SSH deployment host")
    deployUser:=flags.String("deploy-user","","SSH deployment account")
    deployPort:=flags.Int("deploy-port",0,"SSH deployment port")
    deployKnownHosts:=flags.String("deploy-known-hosts","","verified OpenSSH known_hosts line")
    deployDisabled:=flags.Bool("deploy-disabled",false,"disable remote deployment")
    ciRunnerLabels:=flags.String("ci-runner-labels","","comma-separated GitHub Actions runner labels")
    connect:=flags.Bool("connect",false,"read a server connection code from input")
    envFile:=flags.String("env-file","","local dotenv file whose field names are declared, not uploaded")
    envService:=flags.String("env-service","","Compose service using the declared dotenv fields")
    if err:=flags.Parse(args);err!=nil{return err}
    if flags.NArg()!=0{return errors.New("usage: bluegreen configure [--dir PATH] [--project NAME] [--host HOST --service SERVICE --port PORT] [--registry-host HOST --registry-repository PATH --registry-username USER] [--deploy-host HOST --deploy-user USER --deploy-port PORT --deploy-known-hosts KEY] [--ci-runner-labels LABEL1,LABEL2] [--connect] [--env-file FILE --env-service SERVICE]")}

    edit,err:=config.ReadProjectEdit(*dir)
    if err!=nil{return err}
    // Upgrade the working-tree contract explicitly; ambiguous historical
    // infrastructure execution modes must be declared by the project.
    if err:=edit.UpgradeContract();err!=nil{return err}
    cfg,compose:=edit.Document,edit.Compose
    reader:=bufio.NewReader(input)
    ask:=func(question string)(string,error){
        if _,err:=fmt.Fprint(output,question);err!=nil{return "",err}
        value,err:=reader.ReadString('\n')
        if err!=nil && !(errors.Is(err,io.EOF)&&value!=""){return "",errors.New("missing interactive configuration input")}
        value=strings.TrimSpace(value)
        if value==""{return "",errors.New("empty interactive configuration value")}
        return value,nil
    }

    if cfg.Project!="" {
        if *project!="" && cfg.Project!=*project {return errors.New("project identity cannot be replaced; initialize a separate project")}
    } else {
        if *project=="" { *project,err=ask("Project identifier: ");if err!=nil{return err} }
        cfg.Project=*project
    }

    provided:=*host!="" || *service!="" || *port!=0
    if provided && (*host=="" || *service=="" || *port==0){
        return errors.New("route configuration requires --host, --service and --port together")
    }
    if !provided && len(cfg.Routes)==0 {
        *host,err=ask("Public hostname: ");if err!=nil{return err}
        *service,err=ask("Application service: ");if err!=nil{return err}
        value,err:=ask("Container TCP port: ");if err!=nil{return err}
        *port,err=strconv.Atoi(value)
        if err!=nil{return errors.New("container TCP port must be a number")}
        provided=true
    }
    if provided {
        found:=false
        for _,route:=range cfg.Routes {
            if strings.EqualFold(route.Host,*host){
                if route.Service!=*service || route.Port!=*port{
                    return fmt.Errorf("route %q already exists with different settings",*host)
                }
                found=true
            }
        }
        if !found {
            cfg.Routes=append(cfg.Routes,config.Route{Host:*host,Service:*service,Port:*port})
        }
        // A public route requires the service on the Edge network; wire it
        // here so the declared route is valid without editing Compose by hand.
        if err:=compose.AttachEdgeService(*service);err!=nil{return err}
    }
    // One guided setup path and one fully declarative, noninteractive path.
    // Ingress is owned by the application Compose; other settings remain in bluegreen.yml.
    registryProvided:=*regHost!="" || *regRepo!="" || *regUser!=""
    if registryProvided && (*regHost==""||*regRepo==""||*regUser=="") {
        return errors.New("OCI registry requires --registry-host, --registry-repository and --registry-username")
    }
    interactive:=len(args)==0 || (len(args)==2 && args[0]=="--dir")
    if !registryProvided && cfg.Registry==nil && interactive {
        *regHost,err=ask("OCI registry host: ");if err!=nil{return err}
        *regRepo,err=ask("OCI image repository: ");if err!=nil{return err}
        *regUser,err=ask("OCI registry username: ");if err!=nil{return err}
        registryProvided=true
    }
    if registryProvided { cfg.Registry=&config.Registry{Host:*regHost,Repository:*regRepo,Username:*regUser} }

    deploymentProvided:=*deployHost!="" || *deployUser!="" || *deployPort!=0 || *deployKnownHosts!=""
    if *deployDisabled && deploymentProvided {return errors.New("cannot disable and configure remote deployment together")}
    if deploymentProvided && (*deployHost=="" || *deployUser=="" || *deployPort==0 || *deployKnownHosts==""){
        return errors.New("remote deployment requires host, user, port and a verified known_hosts entry")
    }
    if !deploymentProvided && !*deployDisabled && cfg.Deployment==nil && interactive {
        answer,askErr:=ask("Enable SSH deployment? (yes/no): ")
        if askErr!=nil{return askErr}
        switch strings.ToLower(answer) {
        case "yes":
            *deployHost,err=ask("SSH deployment host: ");if err!=nil{return err}
            *deployUser,err=ask("SSH deployment user: ");if err!=nil{return err}
            value,askErr:=ask("SSH deployment port: ");if askErr!=nil{return askErr}
            *deployPort,err=strconv.Atoi(value);if err!=nil{return errors.New("SSH port must be a number")}
            *deployKnownHosts,err=ask("Verified SSH known_hosts line: ");if err!=nil{return err}
            deploymentProvided=true
        case "no":
            cfg.Deployment=nil
        default:
            return errors.New("answer yes or no for SSH deployment")
        }
    }
    if *deployDisabled {cfg.Deployment=nil}
    if deploymentProvided {
        cfg.Deployment=&config.Deployment{Enabled:true,Host:*deployHost,User:*deployUser,Port:*deployPort,KnownHosts:*deployKnownHosts}
    }
    // Runner selection belongs to the shared contract, never per-project
    // workflow overrides. An explicitly empty flag must fail validation.
    runnerLabelsProvided:=false
    flags.Visit(func(f *flag.Flag){if f.Name=="ci-runner-labels"{runnerLabelsProvided=true}})
    if runnerLabelsProvided {
        labels:=strings.Split(*ciRunnerLabels,",")
        for i,label:=range labels { labels[i]=strings.TrimSpace(label) }
        cfg.CI=&config.CI{RunnerLabels:labels}
    }
    // The local dotenv is only inspected when the developer explicitly opts
    // in. Only the invitation exchange contacts the server; no dotenv values are transmitted.
    if interactive && *envFile=="" && cfg.OpenBao==nil {
        candidate:=filepath.Join(*dir,".env")
        if info,statErr:=os.Lstat(candidate);statErr==nil {
            if !info.Mode().IsRegular(){return errors.New("local .env must be a regular file")}
            answer,askErr:=ask("Declare fields from the local .env? (yes/no): ")
            if askErr!=nil{return askErr}
            switch strings.ToLower(answer){
            case "yes":
                *envFile=candidate
                *envService,err=ask("Compose service using these fields: ")
                if err!=nil{return err}
                *connect=true
            case "no":
            default:return errors.New("answer yes or no for dotenv declaration")
            }
        }else if !errors.Is(statErr,os.ErrNotExist){return statErr}
    }
    code:=""
    if *connect {
        code,err=ask("Server connection code: ")
        if err!=nil{return err}
        binding,err:=openbao.ConnectionBinding(code,cfg.Project)
        if err!=nil{return err}
        if cfg.OpenBao==nil{cfg.OpenBao=&config.OpenBao{Binding:binding,Mount:openbao.KVMount}}
        if cfg.OpenBao.Binding!=binding{return errors.New("connection code belongs to a different project enrollment")}
    }
    if (*envFile=="")!=(*envService==""){return errors.New("provide --env-file and --env-service together")}
    if *envFile!="" {
        if cfg.OpenBao==nil||cfg.OpenBao.Binding==""{return errors.New("connect to the server before declaring dotenv fields (configure --connect)")}
        _,names,err:=readDotenv(*envFile,true)
        if err!=nil{return err}
        references,err:=compose.DeclareEnvironment(*envService,*envFile,names,cfg.OpenBao.Secrets)
        if err!=nil{return err}
        cfg,_,err=appendSecretReferences(cfg,references)
        if err!=nil{return err}
    }
    if err:=cfg.Validate(true);err!=nil{return err}
    if err:=compose.SetIngress(cfg.Routes);err!=nil{return err}
    if err:=compose.Validate(cfg);err!=nil{return err}
    // Prepare the complete local change before consuming the invitation.
    workflowUpdates,err:=scaffold.PrepareWorkflowUpdate(*dir,cfg.CI,revision)
    if err!=nil{return err}
    edit.Document=cfg
    updates,err:=edit.Updates()
    if err!=nil{return err}
    updates=append(updates,workflowUpdates...)
    prepared,err:=config.PrepareFileUpdates(*dir,updates)
    if err!=nil{return err}
    defer prepared.Close()
    if code!=""{if err:=openbao.Connect(context.Background(),code,cfg.Project,cfg.OpenBao.Binding);err!=nil{return err}}
    if err:=prepared.Commit();err!=nil{return err}
    _,err=fmt.Fprintf(output,"Configured %s in %s\n",cfg.Project,config.Path(*dir))
    return err
}

func Config(args []string, out io.Writer) error {
    if len(args)==0{return errors.New("usage: bluegreen config check|export [--dir PATH]")}
    action:=args[0]
    if action!="check"&&action!="export"&&action!="build-matrix"{return errors.New("usage: bluegreen config check|export [--dir PATH]")}
    flags:=flag.NewFlagSet("config "+action,flag.ContinueOnError)
    flags.SetOutput(io.Discard)
    dir:=flags.String("dir",".","project directory")
    if err:=flags.Parse(args[1:]);err!=nil{return err}
    if flags.NArg()!=0{return errors.New("unexpected config arguments")}
    cfg,err:=config.Load(*dir)
    if err!=nil{return err}
    if err:=cfg.RequireCurrentVersion();err!=nil{return err}
    if err:=cfg.Validate(true);err!=nil{return err}
    if err:=cfg.ValidateApplicationServices(*dir);err!=nil{return err}
    if err:=cfg.ValidateInfrastructureServices(*dir);err!=nil{return err}
    if err:=cfg.ValidateSlotIsolation(*dir);err!=nil{return err}
    if _,err:=cfg.Export();err!=nil{return err}
    if action=="check" {
        if _,err:=config.BuildTargets(*dir);err!=nil{return err}
    }
    if action=="export" {
        b,err:=cfg.Export()
        if err!=nil{return err}
        _,err=fmt.Fprintln(out,string(b))
        return err
    }
    // Internal: consumed only by the reusable publication workflow, so it is
    // intentionally absent from the user-facing usage text.
    if action=="build-matrix" {
        b,err:=config.BuildMatrix(*dir)
        if err!=nil{return err}
        _,err=fmt.Fprintln(out,string(b))
        return err
    }
    // Use JSON only for the machine-readable export. All other commands use
    // exactly the same YAML document and never expose secret values.
    _,err=fmt.Fprintf(out,"Validated project %s (%d routes)\n",cfg.Project,len(cfg.Routes))
    return err
}

