package deploy

import (
    "bytes"
    "context"
    "crypto/sha256"
    "encoding/hex"
    "encoding/json"
    "errors"
    "fmt"
    "os"
    "path/filepath"
    "sort"
    "strconv"
    "strings"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
    "github.com/jmeiracorbal/docker-blue-green/internal/openbao"
)

// SecretResolver is injected only for tests. Production uses the local,
// project-scoped OpenBao Proxy and never accepts an endpoint from the release.
type SecretResolver func(context.Context, string, openbao.Manifest) ([]openbao.Resolved, error)

type secretSnapshot struct {
    manifest openbao.Manifest
    values []openbao.Resolved
    revision string
    infrastructure map[string]bool
}

func (c Controller) loadSecrets(ctx context.Context, root string, r Release) (*secretSnapshot, error) {
    cfg, err := config.Load(root)
    if err != nil { return nil, err }
    if err := cfg.Validate(true); err != nil { return nil, err }
    if cfg.Project != r.Project { return nil, errors.New("release project does not match deploy/bluegreen.yml") }
    manifest, enabled := cfg.Secrets()
    if !enabled { return nil, nil }
    infrastructure,err:=config.InfrastructureServiceNames(root)
    if err!=nil{return nil,err}
    built,err:=config.InfrastructureBuildServices(root)
    if err!=nil{return nil,err}
    for _,ref:=range manifest.Secrets {
        _,released:=r.Images[ref.Service]
        app:=released && !built[ref.Service]
        shared:=infrastructure[ref.Service]
        if app==shared || (shared && ref.Environment==""){
            return nil,fmt.Errorf("invalid OpenBao delivery target %q",ref.Service)
        }
    }
    var values []openbao.Resolved
    if c.SecretResolver != nil {
        values, err = c.SecretResolver(ctx,r.Project,manifest)
    } else {
        if err:=openbao.ValidateProjectBinding(r.Project,cfg.OpenBao.Binding);err!=nil{return nil,err}
        var client *openbao.Client
        client, err = openbao.NewClient(r.Project)
        if err == nil { values,err=client.Resolve(ctx,r.Project,manifest) }
    }
    if err != nil { return nil,err }
    if len(values) != len(manifest.Secrets) { return nil,errors.New("OpenBao resolver returned an incomplete secret set") }
    versions:=make([]string,0,len(values))
    seen:=make(map[string]bool,len(values))
    for _, value := range values {
        if value.Version<1 || len(value.Data)==0 { return nil,errors.New("OpenBao resolver returned an invalid secret") }
        key:=value.Reference.Service+"/"+value.Reference.Name
        if seen[key] { return nil,errors.New("OpenBao resolver returned duplicate references") }
        seen[key]=true
        matched:=false
        for _, ref:=range manifest.Secrets { if ref==value.Reference { matched=true;break } }
        if !matched { return nil,errors.New("OpenBao resolver returned an unexpected reference") }
        versions=append(versions,key+"/"+value.Reference.Path+"/"+value.Reference.Field+"@"+strconv.Itoa(value.Version))
    }
    sort.Strings(versions)
    // KV v2 versions, not secret values, participate in deployment identity.
    versionManifest,err:=json.Marshal(struct{
        Manifest openbao.Manifest
        Versions []string
    }{manifest,versions})
    if err!=nil{return nil,err}
    digest:=sha256.Sum256(versionManifest)
    return &secretSnapshot{manifest:manifest,values:values,revision:hex.EncodeToString(digest[:]),infrastructure:infrastructure},nil
}

func releaseHashForRevision(r Release, revision string) string {
    if revision==""{return hash(r)}
    h:=sha256.Sum256([]byte(hash(r)+":"+revision))
    return hex.EncodeToString(h[:])
}

// stageSecretOverlay materializes a versioned, project-private snapshot.
// Files must persist on the Docker host for restart and rollback. The source
// directory is 0700; leaf files are 0444 because Compose bind mounts do not
// support UID remapping, and application UIDs vary.
func stageSecretOverlay(root,slot string,snapshot *secretSnapshot) (string,error) {
    if snapshot==nil{return "",nil}
    dir:=filepath.Join(root,".bluegreen","secrets",slot,snapshot.revision)
    if err:=os.MkdirAll(dir,0700);err!=nil{return "",err}
    if err:=os.Chmod(dir,0700);err!=nil{return "",err}
    services:=map[string]map[string]any{}
    infraServices:=map[string]map[string]any{}
    topSecrets:=map[string]any{}
    for _,v:=range snapshot.values {
        if v.Reference.Environment!="" {
            if bytes.IndexByte(v.Data,0)>=0{return "",errors.New("OpenBao environment value contains NUL")}
            target:=services
            if snapshot.infrastructure[v.Reference.Service]{target=infraServices}
            item:=target[v.Reference.Service]
            if item==nil{item=map[string]any{};target[v.Reference.Service]=item}
            environment,ok:=item["environment"].(map[string]string)
            if !ok{environment=map[string]string{};item["environment"]=environment}
            // Compose interpolates even quoted JSON values. Escape every
            // literal dollar so no host variable or command is evaluated.
            environment[v.Reference.Environment]=strings.ReplaceAll(string(v.Data),"$","$$")
            continue
        }
        serviceDir:=filepath.Join(dir,v.Reference.Service)
        if err:=os.MkdirAll(serviceDir,0700);err!=nil{return "",err}
        if err:=os.Chmod(serviceDir,0700);err!=nil{return "",err}
        secretFile:=filepath.Join(serviceDir,v.Reference.Name)
        if err:=writeSecretOnce(secretFile,v.Data);err!=nil{return "",err}
        if err:=syncDirectory(serviceDir);err!=nil{return "",err}
        source:=v.Reference.Service+"_"+v.Reference.Name
        topSecrets[source]=map[string]any{"file":secretFile}
        item,ok:=services[v.Reference.Service]
        if !ok {item=map[string]any{};services[v.Reference.Service]=item}
        items,_:=item["secrets"].([]any)
        item["secrets"]=append(items,map[string]string{
            "source":source,
            "target":v.Reference.Name,
        })
    }
    overlay:=map[string]any{"services":services,"secrets":topSecrets}
    data,err:=json.MarshalIndent(overlay,"","  ")
    if err!=nil{return "",err}
    path:=filepath.Join(dir,"compose.json")
    if err:=writeSnapshotOnce(path,append(data,'\n'),0600);err!=nil{return "",err}
    infraData,err:=json.MarshalIndent(map[string]any{"services":infraServices},"","  ")
    if err!=nil{return "",err}
    if err:=writeSnapshotOnce(filepath.Join(dir,"infrastructure.json"),append(infraData,'\n'),0600);err!=nil{return "",err}
    // Sync every newly created directory entry before the transaction can
    // reference this snapshot. No secret values enter the persisted journal.
    for _,p:=range []string{dir,filepath.Dir(dir),filepath.Join(root,".bluegreen","secrets"),filepath.Join(root,".bluegreen")} {
        if err:=syncDirectory(p);err!=nil{return "",err}
    }
    return path,nil
}

func writeSecretOnce(path string,data []byte) error {
    return writeSnapshotOnce(path,data,0444)
}
func writeSnapshotOnce(path string,data []byte,mode os.FileMode) error {
    verifyExisting:=func() error {
        info,err:=os.Lstat(path)
        if err!=nil{return err}
        if !info.Mode().IsRegular() || info.Mode().Perm()!=mode {return fmt.Errorf("unsafe secret snapshot: %s",path)}
        existing,err:=os.ReadFile(path)
        if err!=nil{return err}
        if !bytes.Equal(existing,data) {return fmt.Errorf("existing snapshot differs at %s",path)}
        return nil
    }
    if err:=verifyExisting();err==nil{return nil}else if !errors.Is(err,os.ErrNotExist){return err}
    tmp,err:=os.CreateTemp(filepath.Dir(path),".snapshot-")
    if err!=nil{return err}
    defer os.Remove(tmp.Name())
    if err:=tmp.Chmod(mode);err!=nil{tmp.Close();return err}
    if _,err:=tmp.Write(data);err!=nil{tmp.Close();return err}
    if err:=tmp.Sync();err!=nil{tmp.Close();return err}
    if err:=tmp.Close();err!=nil{return err}
    // Hard-link creation exposes the completed file atomically, without
    // replacing an already-mounted secret inode from another deployment.
    if err:=os.Link(tmp.Name(),path);errors.Is(err,os.ErrExist){return verifyExisting()}else if err!=nil{return err}
    return nil
}

// pruneSnapshots keeps the current and rollback-ready versions only.
// An interrupted deployment is recovered before any pruning is attempted.
func pruneSnapshots(root string,s State) error {
    keep:=map[string]string{
        s.ActiveSlot:s.ActiveSecretRevision,
        s.PreviousSlot:s.PreviousSecretRevision,
    }
    for _,slot:=range []string{"blue","green"} {
        base:=filepath.Join(root,".bluegreen","secrets",slot)
        entries,err:=os.ReadDir(base)
        if errors.Is(err,os.ErrNotExist){continue}
        if err!=nil{return err}
        for _,entry:=range entries {
            if !entry.IsDir() || entry.Name()==keep[slot] {continue}
            if err:=os.RemoveAll(filepath.Join(base,entry.Name()));err!=nil{return err}
        }
        if err:=syncDirectory(base);err!=nil{return err}
    }
    return nil
}

func (s *secretSnapshot) hasInfrastructureEnvironment()bool{
    for _,v:=range s.values{
        if s.infrastructure[v.Reference.Service]&&v.Reference.Environment!=""{return true}
    }
    return false
}

// An automatic application-secret reconciliation must not restart shared
// stateful services or rotate database credentials under the active slot.
func checkAutomaticInfrastructureEnvironment(active,next string)error{
    if active==""||next==""{return errors.New("shared environment requires an explicit deployment")}
    previous,err:=os.ReadFile(filepath.Join(filepath.Dir(active),"infrastructure.json"))
    if err!=nil{return errors.New("active shared environment snapshot is unavailable")}
    updated,err:=os.ReadFile(filepath.Join(filepath.Dir(next),"infrastructure.json"))
    if err!=nil{return errors.New("new shared environment snapshot is unavailable")}
    if !bytes.Equal(previous,updated){return errors.New("shared infrastructure environment changed; explicit deployment required")}
    return nil
}
