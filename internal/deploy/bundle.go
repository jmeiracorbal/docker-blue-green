package deploy

import (
    "crypto/sha256"
    "encoding/hex"
    "errors"
    "fmt"
    stdhash "hash"
    "io"
    "os"
    "path/filepath"
    "regexp"
    "sort"
    "strings"
    "syscall"
)

var bundleIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Deployment bundles are stored outside the mutable incoming deploy directory.
// Both active and previous releases must resolve their Compose from an exact
// retained bundle, never from whichever files were most recently uploaded.
func bundleDirectory(root, id string) (string,error) {
    if !bundleIDPattern.MatchString(id) { return "",errors.New("invalid immutable deployment bundle identifier") }
    path:=filepath.Join(root,".bluegreen","bundles",id)
    info,err:=os.Lstat(path)
    if err!=nil{return "",fmt.Errorf("deployment bundle %s unavailable: %w",id,err)}
    if !info.IsDir() || info.Mode()&os.ModeSymlink!=0 {return "",errors.New("deployment bundle must be a real directory")}
    // A retained release must be verified before it can be used for rollback
    // or automatic reconciliation, not only when the bundle was created.
    actual,err:=hashBundleTree(filepath.Join(path,"deploy"))
    if err!=nil{return "",err}
    if actual!=id{return "",errors.New("immutable deployment bundle contents do not match its identity")}
    return path,nil
}

// BundleDigest computes the content identity of a separately authenticated
// historical deployment directory. A digest alone does not prove provenance.
func BundleDigest(sourceRoot string) (string, error) {
    path := filepath.Join(sourceRoot, "deploy")
    info, err := os.Lstat(path)
    if err != nil { return "", err }
    if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 { return "", errors.New("deploy must be a real directory") }
    return hashBundleTree(path)
}

func stageDeploymentBundle(root string) (string, string, error) {
    temp, id, err := prepareDeploymentBundle(root, root, "")
    if err != nil { return "", "", err }
    defer removePreparedBundle(temp)
    dest, _, err := publishDeploymentBundle(root, temp, id)
    if err != nil { return "", "", err }
    return dest, id, nil
}

// prepareDeploymentBundle copies and verifies a bundle before publishing it.
// Migration uses the same storage path and hash algorithm as normal deploys.
func prepareDeploymentBundle(root, sourceRoot, expected string) (string, string, error) {
    source := filepath.Join(sourceRoot, "deploy")
    info, err := os.Lstat(source)
    if err != nil { return "", "", err }
    if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
        return "", "", errors.New("deploy must be a real directory")
    }
    temp, err := newPreparedBundle(root)
    if err != nil { return "", "", err }
    complete := false
    defer func() { if !complete { _ = removePreparedBundle(temp) } }()
    if err := copyBundleTree(source, filepath.Join(temp, "deploy")); err != nil { return "", "", err }
    if err := syncDirectory(temp); err != nil { return "", "", err }
    id, err := BundleDigest(temp)
    if err != nil { return "", "", err }
    if expected != "" && id != expected {
        return "", "", errors.New("historical deployment bundle does not match the expected SHA-256")
    }
    complete = true
    return temp, id, nil
}

// publishDeploymentBundle returns whether this invocation created the bundle.
// A caller may remove a newly published but unreferenced bundle before writing
// state; existing content-addressed bundles must never be removed on failure.
func publishDeploymentBundle(root, temp, id string) (string, bool, error) {
    base := filepath.Join(root, ".bluegreen", "bundles")
    dest := filepath.Join(base, id)
    if _, err := os.Lstat(dest); err == nil {
        path, err := bundleDirectory(root, id)
        if err != nil { return "", false, fmt.Errorf("retained deployment bundle differs from its immutable identity: %w", err) }
        return path, false, nil
    } else if !errors.Is(err, os.ErrNotExist) { return "", false, err }
    if err := os.Rename(temp, dest); err != nil { return "", false, err }
    if err := syncDirectory(base); err != nil { return dest, true, err }
    return dest, true, nil
}

func newPreparedBundle(root string) (string, error) {
    base := filepath.Join(root, ".bluegreen", "bundles")
    if err := os.MkdirAll(base, 0700); err != nil { return "", err }
    if err := os.Chmod(base, 0700); err != nil { return "", err }
    if err := syncDirectory(filepath.Dir(base)); err != nil { return "", err }
    return os.MkdirTemp(base, ".bundle-")
}

func validateBundleEntry(info os.FileInfo) error {
    mode := info.Mode()
    if mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
        return errors.New("special permission bits are forbidden in deployment bundles")
    }
    if !mode.IsDir() && !mode.IsRegular() {
        return errors.New("only regular files and directories are allowed in deployment bundles")
    }
    if mode.IsRegular() {
        if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink != 1 {
            return errors.New("hard links are forbidden in deployment bundles")
        }
    }
    return nil
}

func copyBundleTree(src,dest string) error {
    var dirs []struct{path string; mode os.FileMode}
    err:=filepath.WalkDir(src,func(path string,d os.DirEntry,err error)error{
        if err!=nil{return err}
        info,err:=os.Lstat(path)
        if err!=nil{return err}
        if err:=validateBundleEntry(info);err!=nil{return err}
        rel,err:=filepath.Rel(src,path)
        if err!=nil{return err}
        target:=filepath.Join(dest,rel)
        if info.IsDir(){
            if err:=os.Mkdir(target,0700);err!=nil{return err}
            dirs=append(dirs,struct{path string; mode os.FileMode}{path:target,mode:info.Mode().Perm()})
            return nil
        }
        if !info.Mode().IsRegular(){return fmt.Errorf("unsupported deployment bundle entry: %s",path)}
        sourceFile,err:=os.Open(path)
        if err!=nil{return err}
        targetFile,err:=os.OpenFile(target,os.O_CREATE|os.O_EXCL|os.O_WRONLY,0600)
        if err!=nil{sourceFile.Close();return err}
        _,copyErr:=io.Copy(targetFile,sourceFile)
        closeSrcErr:=sourceFile.Close()
        if copyErr!=nil{targetFile.Close();return copyErr}
        if closeSrcErr!=nil{targetFile.Close();return closeSrcErr}
        if err:=targetFile.Chmod(info.Mode().Perm());err!=nil{targetFile.Close();return err}
        if err:=targetFile.Sync();err!=nil{targetFile.Close();return err}
        return targetFile.Close()
    })
    if err!=nil{return err}
    for i:=len(dirs)-1;i>=0;i--{
        if err:=os.Chmod(dirs[i].path,dirs[i].mode);err!=nil{return err}
        if err:=syncDirectory(dirs[i].path);err!=nil{return err}
    }
    return nil
}

func hashBundleTree(src string)(string,error){
    h:=sha256.New()
    err:=filepath.WalkDir(src,func(path string,d os.DirEntry,err error)error{
        if err!=nil{return err}
        info,err:=os.Lstat(path)
        if err!=nil{return err}
        if err:=validateBundleEntry(info);err!=nil{return err}
        rel,err:=filepath.Rel(src,path)
        if err!=nil{return err}
        if info.IsDir(){
            writeBundleHeader(h,"dir",rel,info.Mode().Perm(),0)
            return nil
        }
        if !info.Mode().IsRegular(){return fmt.Errorf("nonregular deployment bundle entry: %s",path)}
        writeBundleHeader(h,"file",rel,info.Mode().Perm(),info.Size())
        f,err:=os.Open(path)
        if err!=nil{return err}
        _,err=io.Copy(h,f)
        closeErr:=f.Close()
        if err!=nil{return err}
        return closeErr
    })
    if err!=nil{return "",err}
    return hex.EncodeToString(h.Sum(nil)),nil
}

func writeBundleHeader(h stdhash.Hash,kind,path string,mode os.FileMode,size int64){
    fmt.Fprintf(h,"%d:%s:%d:%s:%o:%d:",len(kind),kind,len(path),path,mode,size)
}

func syncDirectory(path string)error{
    f,err:=os.Open(path)
    if err!=nil{return err}
    if err:=f.Sync();err!=nil{f.Close();return err}
    return f.Close()
}

func pruneDeploymentBundles(root string,s State,protected string)error{
    base:=filepath.Join(root,".bluegreen","bundles")
    entries,err:=os.ReadDir(base)
    if errors.Is(err,os.ErrNotExist){return nil}
    if err!=nil{return err}
    keep:=map[string]bool{s.ActiveBundle:true,s.PreviousBundle:true}
    var obsolete []string
    for _,entry:=range entries{
        if !bundleIDPattern.MatchString(entry.Name()) && !strings.HasPrefix(entry.Name(),".bundle-"){continue}
        if !entry.IsDir(){return fmt.Errorf("unsafe deployment bundle entry %s",entry.Name())}
        if filepath.Join(base,entry.Name())==protected{continue}
        if !keep[entry.Name()]{obsolete=append(obsolete,entry.Name())}
    }
    sort.Strings(obsolete)
    for _,id:=range obsolete{
        if err:=removePreparedBundle(filepath.Join(base,id));err!=nil{return err}
    }
    return syncDirectory(base)
}

// removePreparedBundle only operates on an engine-owned temporary or newly
// published, unreferenced tree. Source directory permissions may be read-only.
func removePreparedBundle(path string) error {
    if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) { return nil } else if err != nil { return err }
    if err := filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
        if err != nil { return err }
        if d.IsDir() { return os.Chmod(p, 0700) }
        return nil
    }); err != nil { return err }
    return os.RemoveAll(path)
}
