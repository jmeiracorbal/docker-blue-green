package edge

import (
    "bytes"
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "net"
    "os"
    "path/filepath"
    "regexp"
    "sort"
    "strconv"
    "strings"
    "sync"
    "syscall"

    "gopkg.in/yaml.v3"

    "github.com/jmeiracorbal/docker-blue-green/templates"
)

var compose = templates.MustString("edge/compose.yml")
var caddyfile = templates.MustString("edge/Caddyfile")

var projectName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
var hostName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
var siteHeader = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9.-]*) {$`)
var imageName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:@-]+$`)
var emailName = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+$`)
var networkName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

type Runner interface {
    Run(context.Context, string, []string, string, ...string) error
    Output(context.Context, string, []string, string, ...string) (string,error)
}
type Route struct {
    Host string
    Service string
    Port int
    Shared bool
}
type Manager struct {
    Root string
    ProjectEnvFile string
    Runner Runner
}
func Root(projectRoot string) string {
    return filepath.Join(filepath.Dir(projectRoot), "edge")
}
var edgeProcessLocks sync.Map

func (m Manager) lock() (func(),error) {
    root,err:=filepath.Abs(m.Root)
    if err!=nil{return nil,err}
    instance,_:=edgeProcessLocks.LoadOrStore(root,&sync.Mutex{})
    mutex:=instance.(*sync.Mutex)
    mutex.Lock()
    active:=false
    defer func(){if !active{mutex.Unlock()}}()
    if err:=os.MkdirAll(root,0700);err!=nil{return nil,err}
    if err:=os.Chmod(root,0700);err!=nil{return nil,err}
    f,err:=os.OpenFile(filepath.Join(root,"lock"),os.O_CREATE|os.O_RDWR,0600)
    if err!=nil{return nil,err}
    if err=syscall.Flock(int(f.Fd()),syscall.LOCK_EX);err!=nil{f.Close();return nil,err}
    active=true
    return func(){
        _=syscall.Flock(int(f.Fd()),syscall.LOCK_UN)
        _=f.Close()
        mutex.Unlock()
    },nil
}
var settingNames = []string{"DEPLOY_NETWORK","CADDY_IMAGE","CADDY_ACME_EMAIL","HTTP_PORT","HTTPS_PORT"}

func (m Manager) env() (map[string]string,error) {
    values:=map[string]string{}
    for _,key:=range settingNames { values[key]="" }
    if m.ProjectEnvFile==""{for _,key:=range settingNames{values[key]=os.Getenv(key)}}
    if m.ProjectEnvFile!="" {
        if err:=readSettings(m.ProjectEnvFile,values);err!=nil{return nil,err}
    }
    if err:=validateSettings(values);err!=nil{return nil,err}
    if m.ProjectEnvFile!="" {
        // A project environment carries its own ingress network. Translate it
        // back to the host network so both are compared as one contract.
        host,exists,err:=loadProvisioningSettings(filepath.Join(m.Root,".env"))
        if err!=nil{return nil,err}
        if !exists{return nil,errors.New("shared Edge is not configured; configure the server first")}
        project:=filepath.Base(filepath.Dir(m.ProjectEnvFile))
        if values["DEPLOY_NETWORK"]!=ProjectNetwork(host["DEPLOY_NETWORK"],project) {
            return nil,errors.New("project ingress network does not match the shared Edge")
        }
        values["DEPLOY_NETWORK"]=host["DEPLOY_NETWORK"]
    }
    return values,nil
}

// CheckProjectConfiguration reads the same registered Edge contract used by
// Ensure, without acquiring a writer lock or reconciling Docker resources.
// The returned ingress network is created by Edge when needed.
func (m Manager) CheckProjectConfiguration(project string) (string, error) {
    if m.ProjectEnvFile == "" || filepath.Base(filepath.Dir(m.ProjectEnvFile)) != project {
        return "", errors.New("project environment does not match the deployment identity")
    }
    if _, exists, err := loadProvisioningSettings(m.ProjectEnvFile); err != nil || !exists {
        return "", errors.New("registered private project environment is unavailable or invalid")
    }
    values, err := m.env()
    if err != nil { return "", err }
    host, err := os.ReadFile(filepath.Join(m.Root, ".env"))
    if err != nil || !bytes.Equal(host, encodeEnv(values)) {
        return "", errors.New("shared Edge configuration differs from the project contract")
    }
    return ProjectNetwork(values["DEPLOY_NETWORK"], project), nil
}

// ProjectNetwork names the private Docker network joining the shared Caddy
// with the publicly routed services of one project. Projects never share it,
// so a service name is only ever visible to the project that declares it.
func ProjectNetwork(base,project string) string {
    return base+"-ingress-"+project
}

// projects lists the registered projects whose ingress networks Caddy joins.
func (m Manager) projects() ([]string,error) {
    entries,err:=os.ReadDir(filepath.Dir(m.Root))
    if err!=nil{return nil,err}
    var names []string
    for _,entry:=range entries {
        if entry.Name()==filepath.Base(m.Root)||!projectName.MatchString(entry.Name()){continue}
        if !entry.IsDir() {
            if entry.Type()&os.ModeSymlink!=0{return nil,errors.New("unsafe project directory in shared Edge root")}
            continue
        }
        _,registered,err:=loadProvisioningSettings(filepath.Join(filepath.Dir(m.Root),entry.Name(),".env"))
        if err!=nil{return nil,err}
        if registered{names=append(names,entry.Name())}
    }
    sort.Strings(names)
    return names,nil
}

// renderCompose adds one project ingress network to the managed Edge Compose.
func renderCompose(projects []string) ([]byte,error) {
    var document map[string]any
    if err:=yaml.Unmarshal([]byte(compose),&document);err!=nil{return nil,err}
    networks,_:=document["networks"].(map[string]any)
    caddy,_:=document["services"].(map[string]any)["caddy"].(map[string]any)
    attached,_:=caddy["networks"].([]any)
    if networks==nil||caddy==nil{return nil,errors.New("invalid Edge Compose template")}
    for _,project:=range projects {
        key:="project_"+strings.ReplaceAll(project,"-","_")
        networks[key]=map[string]any{"name":"${DEPLOY_NETWORK:?}-ingress-"+project}
        attached=append(attached,key)
    }
    caddy["networks"]=attached
    return yaml.Marshal(document)
}

// readSettings parses the same Edge keys for deployment and provisioning.
// The caller chooses whether ambient values are allowed.
func readSettings(path string, values map[string]string) error {
        b,err:=os.ReadFile(path)
        if err!=nil{return err}
        seen:=map[string]bool{}
        for _,line:=range strings.Split(string(b),"\n") {
            line=strings.TrimSpace(line)
            if line=="" || strings.HasPrefix(line,"#"){continue}
            key,value,ok:=strings.Cut(line,"=")
            if !ok {return errors.New("invalid server .env assignment")}
            key=strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(key),"export "))
            if _,allowed:=values[key];!allowed{continue}
            if seen[key]{return fmt.Errorf("duplicate Edge configuration %s",key)}
            seen[key]=true
            value=strings.TrimSpace(value)
            if len(value)>=2 && (value[0]=='"' && value[len(value)-1]=='"' || value[0]=='\u0027' && value[len(value)-1]=='\u0027') {
                value=value[1:len(value)-1]
            }
            values[key]=value
        }
    return nil
}

func validateSettings(values map[string]string) error {
    for _,key:=range settingNames {
        if values[key]=="" || strings.ContainsAny(values[key],"\r\n\x00") {
            return fmt.Errorf("Edge requires %s in the project environment",key)
        }
    }
    if !networkName.MatchString(values["DEPLOY_NETWORK"]) || !imageName.MatchString(values["CADDY_IMAGE"]) ||
        !emailName.MatchString(values["CADDY_ACME_EMAIL"]) {
        return errors.New("invalid Edge network, image or ACME email")
    }
    for _,key:=range []string{"HTTP_PORT","HTTPS_PORT"} {
        if err:=validatePort(key,values[key]);err!=nil{return err}
    }
    if values["HTTP_PORT"]==values["HTTPS_PORT"] {return errors.New("Edge HTTP and HTTPS host ports must differ")}
    return nil
}

func validatePort(key,raw string) error {
    if strings.Contains(raw,":"){
        host,number,err:=net.SplitHostPort(raw)
        if err!=nil || net.ParseIP(host)==nil{return fmt.Errorf("invalid Edge %s bind address",key)}
        raw=number
    }
    port,err:=strconv.Atoi(raw)
    if err!=nil || port<1 || port>65535 {return fmt.Errorf("invalid Edge %s",key)}
    return nil
}

// Default host ports of a new Edge. They are what browsers and ACME
// validation expect; change them only for isolated environments.
const (
    DefaultHTTPPort="80"
    DefaultHTTPSPort="443"
)

// ValidateHostPorts checks a requested HTTP and HTTPS host port pair. An
// empty value stands for the default.
func ValidateHostPorts(httpPort,httpsPort string) error {
    if httpPort==""{httpPort=DefaultHTTPPort}
    if httpsPort==""{httpsPort=DefaultHTTPSPort}
    if err:=validatePort("HTTP_PORT",httpPort);err!=nil{return err}
    if err:=validatePort("HTTPS_PORT",httpsPort);err!=nil{return err}
    if httpPort==httpsPort{return errors.New("Edge HTTP and HTTPS host ports must differ")}
    return nil
}
func encodeEnv(values map[string]string) []byte {
    keys:=make([]string,0,len(values))
    for key:=range values {keys=append(keys,key)}
    sort.Strings(keys)
    var b strings.Builder
    for _,key:=range keys {fmt.Fprintf(&b,"%s=%s\n",key,values[key])}
    return []byte(b.String())
}
func writeAtomic(path string,data []byte,perm os.FileMode) error {
    file,err:=os.CreateTemp(filepath.Dir(path),".edge-")
    if err!=nil{return err}
    defer os.Remove(file.Name())
    if err=file.Chmod(perm);err!=nil{file.Close();return err}
    if _,err=file.Write(data);err!=nil{file.Close();return err}
    if err=file.Sync();err!=nil{file.Close();return err}
    if err=file.Close();err!=nil{return err}
    if err=os.Rename(file.Name(),path);err!=nil{return err}
    return syncDirectory(filepath.Dir(path))
}
func syncDirectory(path string) error {
    f,err:=os.Open(path)
    if err!=nil{return err}
    if err=f.Sync();err!=nil{f.Close();return err}
    return f.Close()
}
func removeRoute(path string) error {
    if err:=os.Remove(path);err!=nil&&!errors.Is(err,os.ErrNotExist){return err}
    return syncDirectory(filepath.Dir(path))
}
func ensureManagedFile(path string,data []byte,perm os.FileMode) (bool,error) {
    existing,err:=os.Lstat(path)
    if err==nil {
        if !existing.Mode().IsRegular() {return false,fmt.Errorf("unsafe Edge file %s",path)}
        actual,readErr:=os.ReadFile(path)
        if readErr!=nil{return false,readErr}
        if bytes.Equal(actual,data) {return false,nil}
    } else if !errors.Is(err,os.ErrNotExist) {return false,err}
    return true,writeAtomic(path,data,perm)
}
func (m Manager) composeArgs(args ...string) []string {
    result:=[]string{"compose","--env-file",filepath.Join(m.Root,".env"),"-f",filepath.Join(m.Root,"compose.yml")}
    return append(result,args...)
}
func (m Manager) run(ctx context.Context,args ...string) error {
    // Compose's process environment must not override the shared .env contract.
    var environment []string
    for _,entry:=range os.Environ() {
        key,_,_:=strings.Cut(entry,"=")
        managed:=false
        for _,name:=range settingNames {if key==name {managed=true;break}}
        if !managed {environment=append(environment,entry)}
    }
    return m.Runner.Run(ctx,m.Root,environment,"docker",m.composeArgs(args...)...)
}
func (m Manager) reload(ctx context.Context) error {
    if err:=m.run(ctx,"exec","-T","caddy","caddy","validate","--config","/etc/caddy/Caddyfile");err!=nil{return fmt.Errorf("validate Edge Caddy: %w",err)}
    if err:=m.run(ctx,"exec","-T","caddy","caddy","reload","--config","/etc/caddy/Caddyfile");err!=nil{return fmt.Errorf("reload Edge Caddy: %w",err)}
    return nil
}
// Ensure reconciles only an already configured shared Edge. A release must
// never bootstrap host infrastructure from project or process settings.
func (m Manager) Ensure(ctx context.Context)error{
    if m.Runner==nil{return errors.New("Edge runner is required")}
    path:=filepath.Join(m.Root,".env")
    if _,exists,err:=loadProvisioningSettings(path);err!=nil{return err}else if !exists{return errors.New("shared Edge is not configured; configure the server first")}
    unlock,err:=m.lock()
    if err!=nil{return err}
    defer unlock()
    values,err:=m.env()
    if err!=nil{return err}
    return m.ensureLocked(ctx,values,false)
}

func (m Manager) ensureLocked(ctx context.Context,values map[string]string,initial bool)error{
    if err:=validateSettings(values);err!=nil{return err}
    configPath:=filepath.Join(m.Root,".env")
    current,err:=os.ReadFile(configPath)
    if errors.Is(err,os.ErrNotExist){return errors.New("shared Edge is not configured; configure the server first")}
    if err!=nil{return err}
    if !bytes.Equal(current,encodeEnv(values)){
        return errors.New("shared Edge configuration differs from the requested network, image, ACME identity or ports; reconcile the server using server configure")
    }
    registered,err:=m.projects()
    if err!=nil{return err}
    managedCompose,err:=renderCompose(registered)
    if err!=nil{return err}
    changed:=false
    for path,data:=range map[string][]byte{
        "compose.yml":managedCompose,
        "Caddyfile":[]byte(caddyfile),
    } {
        modified,e:=ensureManagedFile(filepath.Join(m.Root,path),data,0644)
        if e!=nil{return e}
        changed=changed||modified
    }
    if err=os.MkdirAll(filepath.Join(m.Root,"apps"),0750);err!=nil{return err}
    if err=syncDirectory(m.Root);err!=nil{return err}
    if err=syncDirectory(filepath.Dir(m.Root));err!=nil{return err}
    if err=m.run(ctx,"up","-d","--wait");err!=nil{return fmt.Errorf("reconcile shared Edge: %w",err)}
    if changed && !initial {
        if err=m.reload(ctx);err!=nil{return err}
    }
    return nil
}
func (m Manager) routeFile(project string) string {
    return filepath.Join(m.Root,"apps",project+".caddy")
}
func (m Manager) RouteFile(project string) string { return m.routeFile(project) }
func render(project,slot string,routes []Route) ([]byte,error) {
    if !projectName.MatchString(project) || project=="bluegreen-openbao" || (slot!="blue" && slot!="green" && slot!="") {return nil,errors.New("invalid Edge project or slot")}
    cp:=append([]Route(nil),routes...)
    sort.Slice(cp,func(i,j int)bool{return cp[i].Host<cp[j].Host})
    seen:=map[string]bool{}
    var b strings.Builder
    for _,route:=range cp {
        host:=strings.ToLower(route.Host)
        if !hostName.MatchString(host)||strings.Contains(host,"..") ||
            !projectName.MatchString(route.Service)||route.Port<1||route.Port>65535||slot=="" {
            return nil,errors.New("invalid Edge ingress route")
        }
        if seen[host]{return nil,fmt.Errorf("duplicate Edge hostname %s",host)}
        seen[host]=true
        destination:=fmt.Sprintf("%s-%s-%s:%d",project,slot,route.Service,route.Port)
        if route.Shared {destination=fmt.Sprintf("%s-infrastructure-%s:%d",project,route.Service,route.Port)}
        fmt.Fprintf(&b,templates.MustString("edge/route.caddy.tmpl"),host,destination)
    }
    return []byte(b.String()),nil
}
func hosts(data []byte) ([]string,error) {
    var names []string
    for _,line:=range strings.Split(string(data),"\n") {
        if strings.TrimSpace(line)==""{continue}
        if strings.HasPrefix(line," ")||line=="}"{continue}
        if !siteHeader.MatchString(line) {return nil,errors.New("unmanaged site configuration in Edge apps directory")}
        m:=siteHeader.FindStringSubmatch(line)
        names=append(names,strings.ToLower(m[1]))
    }
    return names,nil
}
func (m Manager) Publish(ctx context.Context,project,slot string,routes []Route) error {
    if m.Runner==nil{return errors.New("Edge runner is required")}
    next,err:=render(project,slot,routes)
    if err!=nil{return err}
    desired:=map[string]bool{}
    for _,route:=range routes{desired[strings.ToLower(route.Host)]=true}
    return m.publish(ctx,project,next,desired,nil)
}

// PublishOpenBao installs a reserved host-wide import endpoint, independent
// of application slots and releases. Administrative APIs are not routed.
func (m Manager) PublishOpenBao(ctx context.Context,host string,ca []byte)error{
    if m.Runner==nil{return errors.New("Edge runner is required")}
    if !hostName.MatchString(host)||strings.Contains(host,"..")||!strings.Contains(host,".")||host!=strings.ToLower(host){return errors.New("invalid OpenBao ingress hostname")}
    if len(ca)==0{return errors.New("managed OpenBao CA is required")}
    next:=[]byte(fmt.Sprintf(templates.MustString("edge/openbao.caddy.tmpl"),host))
    return m.publish(ctx,"bluegreen-openbao",next,map[string]bool{host:true},ca)
}

// Network returns the already-provisioned shared network; no implicit network
// adoption or second reverse proxy is allowed.
func (m Manager) Network()(string,error){
    values,exists,err:=loadProvisioningSettings(filepath.Join(m.Root,".env"))
    if err!=nil{return "",err}
    if !exists{return "",errors.New("shared Edge is not provisioned")}
    return values["DEPLOY_NETWORK"],nil
}

func (m Manager) publish(ctx context.Context,project string,next []byte,desired map[string]bool,ca []byte)error{
    unlock,err:=m.lock()
    if err!=nil{return err}
    defer unlock()
    dir:=filepath.Join(m.Root,"apps")
    entries,err:=os.ReadDir(dir)
    if err!=nil{return err}
    for _,item:=range entries {
        if item.IsDir() || !strings.HasSuffix(item.Name(),".caddy"){continue}
        if item.Name()==project+".caddy"{continue}
        if !projectName.MatchString(strings.TrimSuffix(item.Name(),".caddy")){return errors.New("unmanaged Edge site filename")}
        info,err:=item.Info()
        if err!=nil{return err}
        if !info.Mode().IsRegular(){return errors.New("unsafe Edge site file")}
        other,err:=os.ReadFile(filepath.Join(dir,item.Name()))
        if err!=nil{return err}
        listed,err:=hosts(other)
        if err!=nil{return err}
        for _,hostname:=range listed {
            if desired[hostname]{return fmt.Errorf("Edge hostname %s is already owned by %s",hostname,item.Name())}
        }
    }
    if ca!=nil{
        caPath:=filepath.Join(dir,"openbao-ca.pem")
        info,err:=os.Lstat(caPath)
        if err==nil{
            if !info.Mode().IsRegular(){return errors.New("unsafe managed OpenBao CA")}
            existing,err:=os.ReadFile(caPath)
            if err!=nil{return err}
            if !bytes.Equal(existing,ca){return errors.New("managed OpenBao CA differs; explicit renewal required")}
        }else if errors.Is(err,os.ErrNotExist){
            if err:=writeAtomic(caPath,ca,0644);err!=nil{return err}
        }else{return err}
    }
    path:=m.routeFile(project)
    old,err:=os.ReadFile(path)
    existed:=err==nil
    if err!=nil&&!errors.Is(err,os.ErrNotExist){return err}
    if existed {
        if info,e:=os.Lstat(path);e!=nil{return e}else if !info.Mode().IsRegular(){return errors.New("unsafe Edge route file")}
    }
    // The file may have been replaced before a process died or a reload
    // failed. Disk equality is not evidence that Caddy applied the route.
    if (existed&&bytes.Equal(old,next))||(!existed&&len(next)==0){return m.reload(ctx)}
    if len(next)==0 {
        if existed {err=removeRoute(path)}
    }else {
        err=writeAtomic(path,next,0644)
    }
    if err!=nil{return err}
    if err=m.reload(ctx);err==nil{return nil}else{
        var restoreErr error
        if existed {restoreErr=writeAtomic(path,old,0644)}else{restoreErr=removeRoute(path)}
        if restoreErr!=nil{return fmt.Errorf("Edge route update failed: %w; restore: %v",err,restoreErr)}
        if e:=m.reload(ctx);e!=nil{return fmt.Errorf("Edge route update failed: %w; previous configuration reload failed: %v",err,e)}
        return err
    }
}
func (m Manager) Export(ctx context.Context,project string) (json.RawMessage,error) {
    if !projectName.MatchString(project){return nil,errors.New("invalid project")}
    b,err:=os.ReadFile(m.routeFile(project))
    if err!=nil{return nil,err}
    return json.Marshal(string(b))
}
