package config

import (
    "bytes"
    "encoding/base64"
    "encoding/json"
    "strconv"
    "errors"
    "fmt"
    "io"
    "os"
    "path/filepath"
    "regexp"
    "sort"
    "strings"

    "github.com/jmeiracorbal/docker-blue-green/templates"
    "gopkg.in/yaml.v3"

    "github.com/jmeiracorbal/docker-blue-green/internal/openbao"
)

// CurrentVersion identifies the contract required for a new release. Version 1
// remains readable only as a historical contract, never as a new deployment.
const CurrentVersion = 2
const historicalVersion = 1

// Document is the single source of project-level Blue-Green settings.
// Docker Compose remains the source of services and container infrastructure;
// immutable OCI digests and release versions remain release inputs.
type Document struct {
    Version int `yaml:"version"`
    Project string `yaml:"project"`
    Routes []Route `yaml:"-"`
    Registry *Registry `yaml:"registry,omitempty"`
    CI *CI `yaml:"ci,omitempty"`
    Deployment *Deployment `yaml:"deployment,omitempty"`
    OpenBao *OpenBao `yaml:"openbao,omitempty"`
    Lifecycle *Lifecycle `yaml:"lifecycle,omitempty"`
    Retention *Retention `yaml:"retention,omitempty"`
}

// Retention counts committed release generations beyond the two slots.
// Zero is the declared default, not an alternate cleanup implementation.
type Retention struct {
    Images int `yaml:"images"`
}

// UnmarshalYAML requires an actual nonnegative integer (not a quoted
// number, fractional value, boolean or null).
func (r *Retention) UnmarshalYAML(node *yaml.Node) error {
    if node.Kind!=yaml.MappingNode{return errors.New("retention must be a mapping")}
    for i:=0;i<len(node.Content);i+=2{
        if node.Content[i].Value!="images"{return errors.New("unknown retention field")}
        value:=node.Content[i+1]
        if value.Kind!=yaml.ScalarNode||value.Tag!="!!int"{return errors.New("retention.images must be a non-negative integer")}
    }
    type plain Retention
    var value plain
    if err:=node.Decode(&value);err!=nil{return err}
    if value.Images<0{return errors.New("retention.images must be a non-negative integer")}
    *r=Retention(value)
    return nil
}

func (cfg Document) ImageRetention() int {
    if cfg.Retention==nil{return 0}
    return cfg.Retention.Images
}

type Route struct {
    Host string `yaml:"host" json:"host"`
    Service string `yaml:"service" json:"service"`
    Port int `yaml:"port" json:"port"`
    Shared bool `yaml:"shared,omitempty" json:"shared,omitempty"`
}

// Registry contains only public OCI destination data, never credentials.
type Registry struct {
    Host string `yaml:"host" json:"host"`
    Repository string `yaml:"repository" json:"repository"`
    Username string `yaml:"username" json:"username"`
}

// CI declares the GitHub Actions runner labels selected by each consumer.
// It never contains provider credentials or executable workflow code.
type CI struct {
    RunnerLabels []string `yaml:"runner_labels" json:"runner_labels"`
}

// Deployment is an optional SSH target. KnownHosts contains a verified SSH
// public host key; authentication keys stay in GitHub Secrets.
type Deployment struct {
    Enabled bool `yaml:"enabled" json:"enabled"`
    Host string `yaml:"host,omitempty" json:"host,omitempty"`
    User string `yaml:"user,omitempty" json:"user,omitempty"`
    Port int `yaml:"port,omitempty" json:"port,omitempty"`
    KnownHosts string `yaml:"known_hosts,omitempty" json:"known_hosts,omitempty"`
}

// Lifecycle is a sequence of explicit, container-local one-off operations.
// Blue-Green does not interpret shell scripts or run database migrations itself.
type Lifecycle struct {
    OneOffServices []string `yaml:"one_off_services,omitempty" json:",omitempty"`
    BeforeStart []LifecycleStep `yaml:"before_start,omitempty"`
    BeforeSwitch []LifecycleStep `yaml:"before_switch,omitempty"`
}

type LifecycleStep struct {
    Service string `yaml:"service"`
    Entrypoint string `yaml:"entrypoint"`
    Args []string `yaml:"args,omitempty"`
    TimeoutSeconds int `yaml:"timeout_seconds"`
}

type OpenBao struct {
    Binding string `yaml:"binding"`
    Mount string `yaml:"mount"`
    Secrets []openbao.Reference `yaml:"secrets"`
}

var (
    projectPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
    servicePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
    hostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
    registryHostPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.:-]*$`)
    registryRepoSegmentPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
    registryUserPattern = regexp.MustCompile(`^[A-Za-z0-9_.@-]+$`)
    sshHostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
    sshUserPattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)
    runnerLabelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
)

func Path(root string) string {
    return filepath.Join(root, "deploy", "bluegreen.yml")
}

func Initial() []byte {
    return []byte(templates.MustString("scaffold/bluegreen.yml"))
}

// InitialWithCI initializes the same canonical project contract for CLI init.
func InitialWithCI(ci *CI) ([]byte, error) {
    if ci == nil { return Initial(), nil }
    cfg := Document{Version: CurrentVersion, CI: ci}
    if err := cfg.Validate(false); err != nil { return nil, err }
    return yaml.Marshal(cfg)
}

func Parse(data []byte) (Document, error) {
    d := yaml.NewDecoder(bytes.NewReader(data))
    d.KnownFields(true)
    var cfg Document
    if err := d.Decode(&cfg); err != nil {
        return Document{}, fmt.Errorf("parse deploy/bluegreen.yml: %w", err)
    }
    var trailing any
    if err := d.Decode(&trailing); err != io.EOF {
        return Document{}, errors.New("deploy/bluegreen.yml must contain exactly one YAML document")
    }
    // yaml.v3 does not invoke a pointer's UnmarshalYAML for null. Check
    // declaration presence explicitly before accepting the typed contract.
    var declaration struct {
        Retention yaml.Node `yaml:"retention"`
    }
    if err:=yaml.Unmarshal(data,&declaration);err!=nil{return Document{},err}
    if !declaration.Retention.IsZero()&&declaration.Retention.Kind!=yaml.MappingNode{
        return Document{},errors.New("retention must be a mapping")
    }
    if err := cfg.Validate(false); err != nil {
        return Document{}, err
    }
    return cfg, nil
}

// readDocument captures the exact contract bytes used to derive a project.
func readDocument(root string) ([]byte,error) {
    // Fail closed when previous split configuration exists. Ignoring an old
    // secrets.json could silently launch containers without expected secrets.
    for _,legacy:=range []string{"routes.json","secrets.json"} {
        file:=filepath.Join(root,"deploy",legacy)
        if _,err:=os.Lstat(file);err==nil{
            return nil,fmt.Errorf("obsolete deployment configuration %s; move its settings into deploy/bluegreen.yml",file)
        }else if !errors.Is(err,os.ErrNotExist){
            return nil,err
        }
    }
    data,err:=os.ReadFile(Path(root))
    if err!=nil{return nil,fmt.Errorf("read deploy/bluegreen.yml: %w",err)}
    return data,nil
}

func parseProject(data,application []byte) (Document,error) {
    cfg,err:=Parse(data)
    if err!=nil{return Document{},err}
    routes,err:=parseIngress(application)
    if err!=nil{return Document{},err}
    cfg.Routes=routes
    if err:=cfg.Validate(false);err!=nil{return Document{},err}
    return cfg,nil
}

func Load(root string) (Document,error) {
    data,err:=readDocument(root)
    if err!=nil{return Document{},err}
    application,err:=os.ReadFile(filepath.Join(root,applicationComposePath))
    if err!=nil{return Document{},fmt.Errorf("read application Compose ingress: %w",err)}
    return parseProject(data,application)
}

type composeIngress struct {
    XBluegreen *struct{
        Ingress []Route `yaml:"ingress"`
    } `yaml:"x-bluegreen"`
}

func parseIngress(b []byte)([]Route,error){
    var model composeIngress
    if err:=yaml.Unmarshal(b,&model);err!=nil{return nil,fmt.Errorf("read x-bluegreen.ingress: %w",err)}
    if model.XBluegreen==nil{return nil,nil}
    return model.XBluegreen.Ingress,nil
}

func withIngress(b []byte,routes []Route)([]byte,error){
    var document yaml.Node
    if err:=yaml.Unmarshal(b,&document);err!=nil{return nil,err}
    if len(document.Content)!=1 || document.Content[0].Kind!=yaml.MappingNode {
        return nil,errors.New("Compose must be a YAML mapping")
    }
    mapping:=document.Content[0]
    var ext *yaml.Node
    for i:=0;i+1<len(mapping.Content);i+=2 {
        if mapping.Content[i].Value=="x-bluegreen"{ext=mapping.Content[i+1];break}
    }
    if ext==nil{
        ext=&yaml.Node{Kind:yaml.MappingNode,Tag:"!!map"}
        mapping.Content=append(mapping.Content,&yaml.Node{Kind:yaml.ScalarNode,Tag:"!!str",Value:"x-bluegreen"},ext)
    }
    if ext.Kind!=yaml.MappingNode{return nil,errors.New("x-bluegreen must be a mapping")}
    if routes==nil {routes=[]Route{}}
    routeBytes,err:=yaml.Marshal(routes)
    if err!=nil{return nil,err}
    var seq yaml.Node
    if err=yaml.Unmarshal(routeBytes,&seq);err!=nil{return nil,err}
    if len(seq.Content)!=1 || seq.Content[0].Kind!=yaml.SequenceNode {
        return nil,errors.New("invalid Compose ingress sequence")
    }
    found:=false
    for i:=0;i+1<len(ext.Content);i+=2 {
        if ext.Content[i].Value=="ingress" {ext.Content[i+1]=seq.Content[0];found=true;break}
    }
    if !found{
        ext.Content=append(ext.Content,&yaml.Node{Kind:yaml.ScalarNode,Tag:"!!str",Value:"ingress"},seq.Content[0])
    }
    return marshalCompose(b,&document)
}
// Validate allows unfinished init scaffolds only when complete=false.
// Before deployment or workflow export, every project must have an identity
// and at least one validated route. Never fall back to removed JSON manifests.
func (cfg Document) Validate(complete bool) error {
    if cfg.Version != historicalVersion && cfg.Version != CurrentVersion {
        return fmt.Errorf("unsupported bluegreen configuration version %d", cfg.Version)
    }
    if cfg.Retention!=nil&&(cfg.Retention.Images<0||cfg.Version==historicalVersion){
        return errors.New("retention.images requires the current contract and a non-negative integer")
    }
    if cfg.Project == "" {
        if complete { return errors.New("configure the project with 'bluegreen configure'") }
    } else if !projectPattern.MatchString(cfg.Project) || cfg.Project=="bluegreen-openbao" {
        return errors.New("invalid bluegreen project identifier")
    }
    if complete && len(cfg.Routes) == 0 {
        return errors.New("configure at least one public route")
    }
    seen := map[string]bool{}
    for _, route := range cfg.Routes {
        if !hostPattern.MatchString(route.Host) || strings.Contains(route.Host, "..") {
            return fmt.Errorf("invalid public route host %q", route.Host)
        }
        if !servicePattern.MatchString(route.Service) || route.Port < 1 || route.Port > 65535 {
            return errors.New("invalid route service or port")
        }
        key := strings.ToLower(route.Host)
        if seen[key] { return fmt.Errorf("duplicate public route host %q", route.Host) }
        seen[key] = true
    }
    if cfg.Registry != nil {
        r:=cfg.Registry
        if !registryHostPattern.MatchString(r.Host) || strings.Contains(r.Host,"..") ||
           !(strings.ContainsAny(r.Host,".:") || r.Host=="localhost") {
            return errors.New("invalid OCI registry hostname")
        }
        if len(r.Repository)>255 || strings.HasSuffix(r.Repository,"/") || strings.Contains(r.Repository,"//") {
            return errors.New("invalid OCI registry repository")
        }
        for _,part:=range strings.Split(r.Repository,"/") {
            if !registryRepoSegmentPattern.MatchString(part) || part=="." || part==".." {
                return errors.New("invalid OCI registry repository")
            }
        }
        if !registryUserPattern.MatchString(r.Username) || len(r.Username)>128 {
            return errors.New("invalid OCI registry username")
        }
    }
    if cfg.CI != nil {
        labels:=cfg.CI.RunnerLabels
        if len(labels)==0 || len(labels)>16 {
            return errors.New("ci.runner_labels requires between 1 and 16 labels")
        }
        seenLabels:=make(map[string]bool,len(labels))
        for _,label:=range labels {
            if !runnerLabelPattern.MatchString(label) {
                return fmt.Errorf("invalid ci.runner_labels entry %q",label)
            }
            key:=strings.ToLower(label)
            if seenLabels[key] {
                return fmt.Errorf("duplicate ci.runner_labels entry %q",label)
            }
            seenLabels[key]=true
        }
    }
    if cfg.Deployment != nil {
        dep:=cfg.Deployment
        if !dep.Enabled {
            if dep.Host!="" || dep.User!="" || dep.Port!=0 || dep.KnownHosts!="" {
                return errors.New("disabled deployment must not retain SSH settings")
            }
        } else {
            if !sshHostPattern.MatchString(dep.Host) || strings.Contains(dep.Host,"..") ||
                !sshUserPattern.MatchString(dep.User) || dep.Port<1 || dep.Port>65535 {
                return errors.New("invalid deployment SSH host, user or port")
            }
            parts:=strings.Fields(dep.KnownHosts)
            expected:=dep.Host
            if dep.Port!=22 { expected="["+dep.Host+"]:"+strconv.Itoa(dep.Port) }
            if len(parts)!=3 || parts[0]!=expected ||
               (parts[1]!="ssh-ed25519" && parts[1]!="ssh-rsa" && !strings.HasPrefix(parts[1],"ecdsa-sha2-")) ||
               strings.ContainsAny(dep.KnownHosts,"\n\r") {
                return errors.New("deployment known_hosts must contain the verified SSH public host key")
            }
            pub,err:=base64.StdEncoding.DecodeString(parts[2])
            if err!=nil || len(pub)<16 { return errors.New("invalid deployment SSH public host key") }
        }
    }
    if cfg.Lifecycle != nil {
        if cfg.Version == historicalVersion && len(cfg.Lifecycle.OneOffServices) != 0 {
            return errors.New("one_off_services requires the current contract version")
        }
        seen := map[string]bool{}
        for _, name := range cfg.Lifecycle.OneOffServices {
            if !servicePattern.MatchString(name) || seen[name] {
                return fmt.Errorf("invalid or duplicate one-off infrastructure service %q", name)
            }
            seen[name] = true
        }
        if len(cfg.Lifecycle.BeforeStart)>12 || len(cfg.Lifecycle.BeforeSwitch)>12 {
            return errors.New("lifecycle permits at most 12 operations per stage")
        }
        for stage, steps := range map[string][]LifecycleStep{
            "before_start": cfg.Lifecycle.BeforeStart, "before_switch": cfg.Lifecycle.BeforeSwitch,
        } {
            for i, step := range steps {
                if !servicePattern.MatchString(step.Service) {
                    return fmt.Errorf("lifecycle %s[%d]: invalid Compose service",stage,i)
                }
                if step.Entrypoint=="" || len(step.Entrypoint)>256 ||
                    strings.ContainsAny(step.Entrypoint," \t\r\n\x00") ||
                    strings.HasPrefix(step.Entrypoint,"-") {
                    return fmt.Errorf("lifecycle %s[%d]: invalid executable",stage,i)
                }
                if step.TimeoutSeconds<1 || step.TimeoutSeconds>3600 {
                    return fmt.Errorf("lifecycle %s[%d]: timeout_seconds must be 1..3600",stage,i)
                }
                if len(step.Args)>40 { return fmt.Errorf("lifecycle %s[%d]: too many arguments",stage,i) }
                for _,arg:=range step.Args {
                    if len(arg)>1024 || strings.ContainsAny(arg,"\x00\r\n") {
                        return fmt.Errorf("lifecycle %s[%d]: invalid argument",stage,i)
                    }
                }
            }
        }
    }
    if cfg.OpenBao != nil {
        if err:=openbao.ValidateBinding(cfg.OpenBao.Binding);err!=nil{return err}
        if cfg.OpenBao.Mount != openbao.KVMount {
            return errors.New("OpenBao must use the provisioned kv mount")
        }
        if len(cfg.OpenBao.Secrets) > 0 {
            if cfg.Project == "" { return errors.New("configure project before adding OpenBao secrets") }
            m := openbao.Manifest{Mount: cfg.OpenBao.Mount, Secrets: cfg.OpenBao.Secrets}
            if err := m.Validate(cfg.Project); err != nil { return err }
        }
    }
    return nil
}

// RequireCurrentVersion is the admission rule for new releases and local
// contract edits. Parsing a historical document does not admit it for deployment.
func (cfg Document) RequireCurrentVersion() error {
    if cfg.Version != CurrentVersion {
        return fmt.Errorf("new releases require bluegreen configuration version %d; run bluegreen configure", CurrentVersion)
    }
    return nil
}

// Export is the validated public workflow contract. No OpenBao references
// or authentication credentials are allowed in this JSON.
func (cfg Document) Export() ([]byte, error) {
    if err := cfg.RequireCurrentVersion(); err != nil { return nil, err }
    if err := cfg.Validate(true); err != nil { return nil, err }
    if cfg.Registry==nil {
        return nil, errors.New("configure OCI registry before publishing a release")
    }
    deployment:=Deployment{Enabled:false}
    if cfg.Deployment!=nil { deployment=*cfg.Deployment }
    return json.Marshal(struct {
        Project string `json:"project"`
        Routes []Route `json:"routes"`
        Registry Registry `json:"registry"`
        Deployment Deployment `json:"deployment"`
        CI *CI `json:"ci,omitempty"`
    }{Project:cfg.Project, Routes:cfg.Routes,Registry:*cfg.Registry,Deployment:deployment,CI:cfg.CI})
}

func (cfg Document) Secrets() (openbao.Manifest, bool) {
    if cfg.OpenBao == nil || len(cfg.OpenBao.Secrets)==0 { return openbao.Manifest{}, false }
    return openbao.Manifest{Mount: cfg.OpenBao.Mount, Secrets:cfg.OpenBao.Secrets}, true
}

// ValidateApplicationServices checks that all configured routes and secret
// associations point to actual application services in generated Compose.
// Stateful infrastructure is not part of the Blue-Green application slots.
func (cfg Document) ValidateApplicationServices(root string) error {
    data,err:=os.ReadFile(filepath.Join(root,"deploy","compose.yml"))
    if err!=nil{return fmt.Errorf("read application Compose: %w",err)}
    infrastructure,err:=readInfrastructure(root)
    if err!=nil{return err}
    return cfg.validateApplicationServices(data,infrastructure)
}

func (cfg Document) validateApplicationServices(data,infrastructure []byte) error {
    var model struct {
        Services map[string]any `yaml:"services"`
    }
    if err:=yaml.Unmarshal(data,&model);err!=nil{
        return fmt.Errorf("parse application Compose: %w",err)
    }
    if len(model.Services)==0{return errors.New("application Compose has no services")}
    for _,route:=range cfg.Routes{
        if route.Shared {
            b:=infrastructure
            if b==nil{return errors.New("read infrastructure for shared ingress: infrastructure Compose is missing")}
            var infra struct {Services map[string]any `yaml:"services"`}
            if err:=yaml.Unmarshal(b,&infra);err!=nil{return err}
            if _,ok:=infra.Services[route.Service];!ok {
                return fmt.Errorf("shared ingress %q refers to unknown infrastructure service %q",route.Host,route.Service)
            }
            if err:=validateSharedIngressNetwork(b,cfg.Project,route.Service);err!=nil{return err}
        }else{
            if _,ok:=model.Services[route.Service];!ok {
                return fmt.Errorf("route %q refers to an unknown application service %q",route.Host,route.Service)
            }
            if err:=validateApplicationIngressNetwork(data,route.Service);err!=nil{return err}
        }
    }
    if _,err:=cfg.executionPlan(data,infrastructure);err!=nil{return err}
    if cfg.OpenBao!=nil{
        infra,err:=infrastructureServiceNames(infrastructure)
        if err!=nil{return err}
        for _,ref:=range cfg.OpenBao.Secrets{
            _,app:=model.Services[ref.Service]
            shared:=infra[ref.Service]
            if app==shared{return fmt.Errorf("OpenBao secret %q must target exactly one application or infrastructure service %q",ref.Name,ref.Service)}
            if shared && ref.Environment==""{return fmt.Errorf("shared infrastructure reference %q must declare an environment variable",ref.Name)}
        }
    }
    return nil
}

// ValidateLifecycleServices requires the hook service to be part of the
// immutable release image set. This prevents unpinned auxiliary services from
// being executed as deployment hooks.
func (cfg Document) ValidateLifecycleServices(images map[string]string) error {
    if cfg.Lifecycle==nil{return nil}
    for _,step:=range append(append([]LifecycleStep(nil),cfg.Lifecycle.BeforeStart...),cfg.Lifecycle.BeforeSwitch...) {
        if _,ok:=images[step.Service];!ok{
            return fmt.Errorf("lifecycle service %q has no immutable release image",step.Service)
        }
    }
    return nil
}

// InfrastructureServiceNames returns the declared shared services, never
// application release images. A project may have no shared Compose file.
func readInfrastructure(root string)([]byte,error){
    data,err:=os.ReadFile(filepath.Join(root,"deploy","infrastructure","compose.yml"))
    if errors.Is(err,os.ErrNotExist){return nil,nil}
    return data,err
}

func InfrastructureServiceNames(root string)(map[string]bool,error){
    data,err:=readInfrastructure(root)
    if err!=nil{return nil,err}
    return infrastructureServiceNames(data)
}

func infrastructureServiceNames(data []byte)(map[string]bool,error){
    result:=map[string]bool{}
    if data==nil{return result,nil}
    var model struct{Services map[string]any `yaml:"services"`}
    if err:=yaml.Unmarshal(data,&model);err!=nil{return nil,fmt.Errorf("parse project infrastructure Compose: %w",err)}
    for name:=range model.Services{result[name]=true}
    return result,nil
}

// ValidateInfrastructureServices and ValidateReleaseImages derive their
// invariants from the same declared, versioned set of release-managed services.
func (cfg Document) ValidateInfrastructureServices(root string) error {
    _, err := cfg.releaseServices(root)
    return err
}

func (cfg Document) releaseServices(root string) (map[string]string, error) {
    application, err := os.ReadFile(filepath.Join(root, applicationComposePath))
    if err != nil { return nil, fmt.Errorf("read application Compose: %w", err) }
    infrastructure, err := readInfrastructure(root)
    if err != nil { return nil, err }
    return cfg.declaredReleaseServices(application, infrastructure)
}

// declaredReleaseServices derives image ownership from the immutable
// contract, never from the presence or absence of manifest digests.
// In version 1, infrastructure built on the host was not release-managed
// unless it explicitly declared the canonical release image variable.
// Version 2 requires that variable for every infrastructure build.
func (cfg Document) declaredReleaseServices(application, infrastructure []byte) (map[string]string, error) {
    if cfg.Version != historicalVersion && cfg.Version != CurrentVersion {
        return nil, fmt.Errorf("unsupported bluegreen configuration version %d", cfg.Version)
    }
    var app struct { Services map[string]any `yaml:"services"` }
    if err := yaml.Unmarshal(application, &app); err != nil {
        return nil, fmt.Errorf("parse application Compose: %w", err)
    }
    services := make(map[string]string, len(app.Services))
    for name := range app.Services { services[name] = "application" }
    if infrastructure == nil { return services, nil }
    var infra struct {
        Services map[string]struct {
            Build yaml.Node `yaml:"build"`
            Image string `yaml:"image"`
        } `yaml:"services"`
    }
    if err := yaml.Unmarshal(infrastructure, &infra); err != nil {
        return nil, fmt.Errorf("parse infrastructure Compose: %w", err)
    }
    if _, ok := infra.Services["caddy"]; ok {
        return nil, errors.New("per-project Caddy is forbidden; use shared Edge")
    }
    names := make([]string, 0, len(infra.Services))
    for name := range infra.Services { names = append(names, name) }
    sort.Strings(names)
    for _, name := range names {
        service := infra.Services[name]
        if service.Build.IsZero() || service.Build.Tag == "!!null" { continue }
        if !slotImageReference(name, service.Image) {
            if cfg.Version == historicalVersion { continue }
            return nil, fmt.Errorf("infrastructure service %q declares a build, so its image must be ${%s_IMAGE}, supplied by the immutable release digest", name, strings.ToUpper(strings.ReplaceAll(name, "-", "_")))
        }
        if _, exists := services[name]; exists {
            return nil, fmt.Errorf("infrastructure service %q has the same name as an application service; rename one of them", name)
        }
        services[name] = "infrastructure"
    }
    return services, nil
}

func validateSharedIngressNetwork(data []byte,project,service string)error{
    var model struct{
        Services map[string]any `yaml:"services"`
        Networks map[string]any `yaml:"networks"`
    }
    if err:=yaml.Unmarshal(data,&model);err!=nil{return err}
    raw,ok:=model.Services[service].(map[string]any)
    if !ok{return errors.New("shared ingress service must be a mapping")}
    networks,ok:=raw["networks"].(map[string]any)
    if !ok{return fmt.Errorf("shared ingress service %q must declare an Edge network alias",service)}
    expected:=project+"-infrastructure-"+service
    variable:="${PROJECT_NAME}-infrastructure-"+service
    for name,spec:=range networks{
        top,ok:=model.Networks[name].(map[string]any)
        if !ok||top["external"]!=true||top["name"]!="${DEPLOY_NETWORK}" {continue}
        net,ok:=spec.(map[string]any)
        if !ok {continue}
        aliases,ok:=net["aliases"].([]any)
        if !ok{continue}
        for _,alias:=range aliases {
            if alias==expected||alias==variable{return nil}
        }
    }
    return fmt.Errorf("shared ingress service %q must join external DEPLOY_NETWORK with alias %s",service,expected)
}

func validateApplicationIngressNetwork(data []byte,service string)error{
    var model struct {
        Services map[string]any `yaml:"services"`
        Networks map[string]any `yaml:"networks"`
    }
    if err:=yaml.Unmarshal(data,&model);err!=nil{return err}
    svc,ok:=model.Services[service].(map[string]any)
    if !ok {return errors.New("ingress service must be a mapping")}
    networks,ok:=svc["networks"].(map[string]any)
    if !ok{return fmt.Errorf("ingress service %q must declare the Edge network",service)}
    expected:="${PROJECT_NAME}-${DEPLOYMENT_SLOT}-"+service
    for name,spec:=range networks {
        top,ok:=model.Networks[name].(map[string]any)
        if !ok || top["external"]!=true || top["name"]!="${DEPLOY_NETWORK}" {continue}
        settings,ok:=spec.(map[string]any)
        if !ok{continue}
        aliases,ok:=settings["aliases"].([]any)
        if !ok{continue}
        for _,alias:=range aliases {
            if alias==expected{return nil}
        }
    }
    return fmt.Errorf("ingress service %q must join external DEPLOY_NETWORK with slot-aware alias %s",service,expected)
}
