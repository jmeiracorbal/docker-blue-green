package deploycli

import (
    "bufio"
    "context"
    "encoding/json"
    "errors"
    "flag"
    "fmt"
    "io"
    "os"
    "strconv"
    "strings"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
    "github.com/jmeiracorbal/docker-blue-green/internal/openbao"
)

func checkSecrets(args []string, out io.Writer) error {
    if len(args)==0 { return errors.New("usage: bluegreen secrets plan|check|add|import|list|fields|reconcile") }
    switch args[0] {
    case "plan":
        return planSecrets(args[1:],out)
    case "check":
        flags:=flag.NewFlagSet("secrets check",flag.ContinueOnError)
        flags.SetOutput(io.Discard)
        dir:=flags.String("dir",".","project directory")
        project:=flags.String("project","","optional project confirmation")
        if err:=flags.Parse(args[1:]);err!=nil{return err}
        if flags.NArg()!=0{return errors.New("usage: bluegreen secrets check [--project NAME] [--dir PATH]")}
        cfg,err:=config.Load(*dir);if err!=nil{return err}
        if err:=matchProject(cfg,*project);err!=nil{return err}
        manifest,ok:=cfg.Secrets()
        if !ok{return errors.New("no OpenBao references configured")}
        if err:=openbao.ValidateProjectBinding(cfg.Project,cfg.OpenBao.Binding);err!=nil{return err}
        client,err:=openbao.NewClient(cfg.Project)
        if err!=nil{return err}
        if err:=client.Check(context.Background(),cfg.Project,manifest);err!=nil{return err}
        _,err=fmt.Fprintf(out,"%d OpenBao secret references verified for %s\n",len(manifest.Secrets),cfg.Project)
        return err
    case "reconcile":
        flags:=flag.NewFlagSet("secrets reconcile",flag.ContinueOnError)
        flags.SetOutput(io.Discard)
        dir:=flags.String("dir",".","project directory")
        project:=flags.String("project","","optional project confirmation")
        envFile:=flags.String("env-file","","local Compose environment file")
        if err:=flags.Parse(args[1:]);err!=nil{return err}
        if flags.NArg()!=0{return errors.New("usage: bluegreen secrets reconcile [--project NAME] [--dir PATH] [--env-file FILE]")}
        cfg,err:=config.Load(*dir);if err!=nil{return err}
        if err:=matchProject(cfg,*project);err!=nil{return err}
        controller,err:=newController(*dir,*envFile,0);if err!=nil{return err}
        if err:=controller.ReconcileSecrets(context.Background(),cfg.Project);err!=nil{return err}
        _,err=fmt.Fprintf(out,"OpenBao reconciliation completed for %s\n",cfg.Project)
        return err
    case "add":
        return addSecretReference(args[1:],out)
    case "import":
        return importSecrets(args[1:],os.Stdin,out)
    case "list","fields":
        return discoverSecrets(args[0],args[1:],out)
    default:
        return fmt.Errorf("unknown secrets command %q",args[0])
    }
}

func matchProject(cfg config.Document, provided string) error {
    if cfg.Project==""{return errors.New("run bluegreen configure to set the project identifier")}
    if provided!=""&&provided!=cfg.Project{return errors.New("project differs from deploy/bluegreen.yml")}
    return nil
}

func addSecretReference(args []string,out io.Writer) error {
    flags:=flag.NewFlagSet("secrets add",flag.ContinueOnError)
    flags.SetOutput(io.Discard)
    dir:=flags.String("dir",".","project directory")
    project:=flags.String("project","","optional project confirmation")
    service:=flags.String("service","","application service")
    name:=flags.String("name","","Compose secret name")
    path:=flags.String("path","","KV path relative to project prefix")
    field:=flags.String("field","","KV field")
    if err:=flags.Parse(args);err!=nil{return err}
    if flags.NArg()!=0{return errors.New("usage: bluegreen secrets add --service SERVICE --name NAME [--path PATH --field FIELD] [--dir PATH]")}
    edit,err:=config.ReadProjectEdit(*dir);if err!=nil{return err}
    cfg:=edit.Document
    if err:=cfg.RequireCurrentVersion();err!=nil{return err}
    if err:=matchProject(cfg,*project);err!=nil{return err}
    if cfg.OpenBao==nil{return errors.New("connect to the server before adding references")}
    if (*path=="")!=(*field==""){return errors.New("provide both --path and --field or omit both to choose interactively")}
    if *path==""{
        if err:=openbao.ValidateProjectBinding(cfg.Project,cfg.OpenBao.Binding);err!=nil{return err}
        if err:=selectKVReference(cfg.Project,openbao.KVMount,path,field,os.Stdin,out);err!=nil{return err}
    }
    ref:=openbao.Reference{Service:*service,Name:*name,Path:*path,Field:*field}
    next,added,err:=appendSecretReferences(cfg,[]openbao.Reference{ref})
    if err!=nil{return err}
    if added==0 {
        _,err=fmt.Fprintf(out,"OpenBao reference already configured: %s/%s\n",ref.Service,ref.Name)
        return err
    }
    if err:=edit.Compose.Validate(next);err!=nil{return err}
    edit.Document=next
    updates,err:=edit.Updates()
    if err!=nil{return err}
    prepared,err:=config.PrepareFileUpdates(*dir,updates)
    if err!=nil{return err}
    defer prepared.Close()
    if err:=prepared.Commit();err!=nil{return err}
    _,err=fmt.Fprintf(out,"OpenBao secret reference configured: %s/%s\n",ref.Service,ref.Name)
    return err
}

func discoverSecrets(action string,args []string,out io.Writer) error {
    flags:=flag.NewFlagSet("secrets "+action,flag.ContinueOnError)
    flags.SetOutput(io.Discard)
    dir:=flags.String("dir",".","project directory")
    project:=flags.String("project","","optional project confirmation")
    path:=flags.String("path","","KV secret path (fields only)")
    if err:=flags.Parse(args);err!=nil{return err}
    if flags.NArg()!=0||(action=="fields"&&*path=="")||(action=="list"&&*path!=""){
        return errors.New("usage: bluegreen secrets "+action+" [--project NAME] [--path SECRET (fields only)] [--dir PATH]")
    }
    cfg,err:=config.Load(*dir);if err!=nil{return err}
    if err:=matchProject(cfg,*project);err!=nil{return err}
    if cfg.OpenBao==nil{return errors.New("connect to the server before discovering references")}
    if err:=openbao.ValidateProjectBinding(cfg.Project,cfg.OpenBao.Binding);err!=nil{return err}
    client,err:=openbao.NewClient(cfg.Project)
    if err!=nil{return err}
    var names []string
    if action=="list"{
        names,err=client.ListKeys(context.Background(),cfg.Project,openbao.KVMount)
    }else{
        names,err=client.ListFields(context.Background(),cfg.Project,openbao.KVMount,*path)
    }
    if err!=nil{return err}
    for _,name:=range names{
        if _,err:=fmt.Fprintln(out,name);err!=nil{return err}
    }
    return nil
}

func selectKVReference(project,mount string,path,field *string,input io.Reader,out io.Writer) error {
    client,err:=openbao.NewClient(project);if err!=nil{return err}
    keys,err:=client.ListKeys(context.Background(),project,mount);if err!=nil{return err}
    reader:=bufio.NewReader(input)
    *path,err=chooseKVName(reader,out,"KV secret",keys)
    if err!=nil{return err}
    fields,err:=client.ListFields(context.Background(),project,mount,*path)
    if err!=nil{return err}
    *field,err=chooseKVName(reader,out,"KV field",fields)
    return err
}

func chooseKVName(input *bufio.Reader,output io.Writer,label string,choices []string)(string,error){
    if len(choices)==0{return "",fmt.Errorf("no %s available",label)}
    for i,choice:=range choices{
        if _,err:=fmt.Fprintf(output,"%d. %s\n",i+1,choice);err!=nil{return "",err}
    }
    if _,err:=fmt.Fprintf(output,"Select %s (1-%d): ",label,len(choices));err!=nil{return "",err}
    selected,err:=input.ReadString('\n')
    if err!=nil && !(errors.Is(err,io.EOF)&&selected!=""){return "",fmt.Errorf("missing selection for %s",label)}
    index,err:=strconv.Atoi(strings.TrimSpace(selected))
    if err!=nil||index<1||index>len(choices){return "",fmt.Errorf("invalid %s selection",label)}
    return choices[index-1],nil
}

 
// planSecrets renders requirements without contacting OpenBao or reading secret
// values. This is the safe PR check; live readiness belongs to deployment.
func planSecrets(args []string,out io.Writer)error{
    flags:=flag.NewFlagSet("secrets plan",flag.ContinueOnError)
    flags.SetOutput(io.Discard)
    dir:=flags.String("dir",".","project directory")
    if err:=flags.Parse(args);err!=nil{return err}
    if flags.NArg()!=0{return errors.New("usage: bluegreen secrets plan [--dir PATH]")}
    cfg,err:=config.Load(*dir);if err!=nil{return err}
    if err:=cfg.RequireCurrentVersion();err!=nil{return err}
    if err:=cfg.Validate(true);err!=nil{return err}
    if err:=cfg.ValidateApplicationServices(*dir);err!=nil{return err}
    if err:=cfg.ValidateInfrastructureServices(*dir);err!=nil{return err}
    type kvReference struct{
        Service string `json:"service"`
        Name string `json:"name"`
        Path string `json:"path"`
        Field string `json:"field"`
    }
    type plan struct{
        Project string `json:"project"`
        GithubRequired []string `json:"github_required"`
        GithubOptional []string `json:"github_optional"`
        OpenBaoMount string `json:"openbao_mount,omitempty"`
        OpenBaoReferences []kvReference `json:"openbao_references"`
    }
    p:=plan{
        Project:cfg.Project,
        GithubRequired:[]string{},
        GithubOptional:[]string{},
        OpenBaoReferences:[]kvReference{},
    }
    // The publishing job uses the built-in GitHub token. SSH credentials are
    // only needed when the project enables remote deployment.
    if cfg.Deployment!=nil && cfg.Deployment.Enabled{
        p.GithubRequired=append(p.GithubRequired,"SERVER_SSH_PRIVATE_KEY","OCI_REGISTRY_PULL_USERNAME","OCI_REGISTRY_PULL_TOKEN")
    }
    if cfg.OpenBao!=nil{
        p.OpenBaoMount=cfg.OpenBao.Mount
        for _,ref:=range cfg.OpenBao.Secrets {
            p.OpenBaoReferences=append(p.OpenBaoReferences,kvReference{
                Service:ref.Service,Name:ref.Name,Path:ref.Path,Field:ref.Field,
            })
        }
    }
    encoder:=json.NewEncoder(out)
    encoder.SetIndent("","  ")
    return encoder.Encode(p)
}
