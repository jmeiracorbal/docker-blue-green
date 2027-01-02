package deploy

import (
    "errors"
    "context"
    "os"
    "path/filepath"
    "strings"
    "testing"
)

func TestDeploymentBundleIsImmutableAndPreservesOriginalFiles(t *testing.T){
    root:=t.TempDir()
    dir:=filepath.Join(root,"deploy")
    if err:=os.MkdirAll(filepath.Join(dir,"infrastructure"),0700);err!=nil{t.Fatal(err)}
    file:=filepath.Join(dir,"compose.yml")
    if err:=os.WriteFile(file,[]byte("version-one"),0600);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(dir,"infrastructure","compose.yml"),[]byte("infrastructure"),0600);err!=nil{t.Fatal(err)}
    first,id1,err:=retainTestBundle(root)
    if err!=nil{t.Fatal(err)}
    again,againID,err:=retainTestBundle(root)
    if err!=nil || first!=again || id1!=againID {t.Fatalf("snapshot not idempotent: %q %q %v",id1,againID,err)}
    if err:=os.WriteFile(file,[]byte("version-two"),0600);err!=nil{t.Fatal(err)}
    second,id2,err:=retainTestBundle(root)
    if err!=nil{t.Fatal(err)}
    if first==second || id1==id2 {t.Fatal("new contract overwrote the old bundle")}
    old,err:=os.ReadFile(filepath.Join(first,"deploy","compose.yml"))
    if err!=nil || string(old)!="version-one"{t.Fatalf("previous bundle mutated: %q %v",old,err)}
    if err:=os.WriteFile(filepath.Join(first,"deploy","compose.yml"),[]byte("tampered"),0600);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(file,[]byte("version-one"),0600);err!=nil{t.Fatal(err)}
    if _,_,err:=retainTestBundle(root);err==nil || !strings.Contains(err.Error(),"differs"){
        t.Fatalf("accepted altered immutable snapshot: %v",err)
    }
    keep:=State{ActiveBundle:id2,PreviousBundle:id1}
    if err:=pruneDeploymentBundles(root,keep,"");err!=nil{t.Fatal(err)}
    if _,err:=os.Stat(second);err!=nil{t.Fatal(err)}
}

func TestDeploymentBundleRejectsSymlinks(t *testing.T){
    root:=t.TempDir()
    dir:=filepath.Join(root,"deploy")
    if err:=os.MkdirAll(dir,0700);err!=nil{t.Fatal(err)}
    if err:=os.Symlink("/etc/passwd",filepath.Join(dir,"conf"));err!=nil{t.Fatal(err)}
    if _,_,err:=retainTestBundle(root);err==nil{t.Fatal("symlink was copied into immutable bundle")}
}

func TestRollbackUsesRetainedComposeAfterApplicationContractChange(t *testing.T){
    root:=testRoot(t)
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    first:=release("v1")
    if err:=c.Deploy(context.Background(),first);err!=nil{t.Fatal(err)}
    previousState,err:=readState(filepath.Join(root,".bluegreen"))
    if err!=nil{t.Fatal(err)}
    if previousState.ActiveBundle==""{t.Fatal("active release has no immutable bundle")}
    path:=filepath.Join(root,"deploy","compose.yml")
    b,err:=os.ReadFile(path)
    if err!=nil{t.Fatal(err)}
    modified:=strings.Replace(string(b),`test: ["CMD", "true"]`,`test: ["CMD-SHELL", "true"]`,1)
    if modified==string(b){t.Fatal("fixture healthcheck not found")}
    if err:=os.WriteFile(path,[]byte(modified),0644);err!=nil{t.Fatal(err)}
    if err:=c.Deploy(context.Background(),release("v2"));err!=nil{t.Fatal(err)}
    updated,err:=readState(filepath.Join(root,".bluegreen"))
    if err!=nil{t.Fatal(err)}
    if updated.ActiveBundle==previousState.ActiveBundle || updated.PreviousBundle!=previousState.ActiveBundle {
        t.Fatalf("bundle history incorrect: %+v",updated)
    }
    // Simulate an interrupted incoming upload removing mutable deploy files.
    if err:=os.RemoveAll(filepath.Join(root,"deploy"));err!=nil{t.Fatal(err)}
    before:=len(runner.calls)
    if err:=c.Rollback(context.Background(),"demo");err!=nil{t.Fatal(err)}
    calls:=strings.Join(runner.calls[before:],"\n")
    if !strings.Contains(calls,"label=com.docker.compose.project=demo-"+previousState.ActiveSlot)||!strings.Contains(calls,"label=com.docker.compose.service=api") {
        t.Fatalf("rollback did not inspect the previous slot identity: %s",calls)
    }
    if strings.Contains(calls," compose ")&&strings.Contains(calls,"/bundles/"){t.Fatal("rollback executed historical Compose")}
    if _,err:=retainedSlotRoot(root,previousState.active("demo"));err!=nil{t.Fatalf("previous contract not authenticated: %v",err)}
    state,err:=readState(filepath.Join(root,".bluegreen"))
    if err!=nil{t.Fatal(err)}
    if state.ActiveBundle!=previousState.ActiveBundle || !state.AutoReconcilePaused {
        t.Fatalf("rollback did not restore the bundle and pause auto reconciliation: %+v",state)
    }
}

func TestChangingActiveComposeRequiresNewReleaseVersion(t *testing.T){
    root:=testRoot(t)
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    r:=release("v1")
    if err:=c.Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    compose:=filepath.Join(root,"deploy","compose.yml")
    f,err:=os.OpenFile(compose,os.O_APPEND|os.O_WRONLY,0)
    if err!=nil{t.Fatal(err)}
    if _,err:=f.WriteString("\n# changed release contract\n");err!=nil{f.Close();t.Fatal(err)}
    if err:=f.Close();err!=nil{t.Fatal(err)}
    if err:=c.Deploy(context.Background(),r);err==nil || !strings.Contains(err.Error(),"publish a new version"){
        t.Fatalf("changing the active release was allowed: %v",err)
    }
}

func TestAutomaticReconciliationUsesActiveBundleWhenIncomingFilesAreAbsent(t *testing.T){
    root:=testRoot(t)
    openbaoFixture(t,root)
    c:=Controller{Root:root,Runner:&fakeRunner{},SecretResolver:secretResolver(1)}
    ctx:=context.Background()
    if err:=c.Deploy(ctx,release("v1"));err!=nil{t.Fatal(err)}
    first,err:=readState(filepath.Join(root,".bluegreen"))
    if err!=nil{t.Fatal(err)}
    if err:=os.RemoveAll(filepath.Join(root,"deploy"));err!=nil{t.Fatal(err)}
    c.SecretResolver=secretResolver(2)
    if err:=c.ReconcileSecrets(ctx,"demo");err!=nil{t.Fatal(err)}
    after,err:=readState(filepath.Join(root,".bluegreen"))
    if err!=nil{t.Fatal(err)}
    if after.ActiveBundle!=first.ActiveBundle || after.ActiveSecretRevision==first.ActiveSecretRevision {
        t.Fatalf("automatic reconciliation lost release identity: before=%+v, after=%+v",first,after)
    }
}

func TestLegacyActiveReleaseWithoutBundleFailsClosed(t *testing.T){
    root:=testRoot(t)
    previous:=release("v1")
    state:=State{ActiveVersion:"v1",ActiveSlot:"blue",ActiveHash:"previous",ActiveImages:previous.Images,ActiveRoutes:previous.Routes}
    if err:=saveState(filepath.Join(root,".bluegreen"),state);err!=nil{t.Fatal(err)}
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    if err:=c.Deploy(context.Background(),release("v2"));err==nil || !strings.Contains(err.Error(),"migration"){
        t.Fatalf("accepted replacement of legacy unversioned state: %v",err)
    }
    if len(runner.calls)!=0{t.Fatal("performed external operations before rejecting unversioned state")}
}

func TestSameVersionCannotReplaceImmutableOCIImageDigests(t *testing.T){
    root:=testRoot(t)
    runner:=&fakeRunner{}
    c:=Controller{Root:root,Runner:runner}
    if err:=c.Deploy(context.Background(),release("v1"));err!=nil{t.Fatal(err)}
    altered:=release("v1")
    altered.Images["api"]="ghcr.io/example/api@sha256:"+strings.Repeat("b",64)
    if err:=c.Deploy(context.Background(),altered);err==nil || !strings.Contains(err.Error(),"different OCI digests"){
        t.Fatalf("same version accepted a different OCI image: %v",err)
    }
}

func TestBundlePreservesReadOnlySourceDirectories(t *testing.T){
    root:=t.TempDir()
    dir:=filepath.Join(root,"deploy","config")
    if err:=os.MkdirAll(dir,0755);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(dir,"settings.json"),[]byte("{}"),0444);err!=nil{t.Fatal(err)}
    if err:=os.Chmod(dir,0555);err!=nil{t.Fatal(err)}
    snapshot,_,err:=retainTestBundle(root)
    if err!=nil{t.Fatal(err)}
    info,err:=os.Stat(filepath.Join(snapshot,"deploy","config"))
    if err!=nil{t.Fatal(err)}
    if info.Mode().Perm()!=0555{t.Fatalf("lost source permissions: %o",info.Mode().Perm())}
    // TempDir cleanup requires traversal/write access even when the copied
    // fixture intentionally models a read-only source directory.
    if err:=os.Chmod(dir,0755);err!=nil{t.Fatal(err)}
    if err:=os.Chmod(filepath.Join(snapshot,"deploy","config"),0755);err!=nil{t.Fatal(err)}
}

// Exercise the same prepare/publish operations used by deployment.
func retainTestBundle(root string) (dest, identity string, result error) {
	temp, id, err := prepareDeploymentBundle(root, root, "")
	if err != nil { return "", "", err }
	defer func() { result = errors.Join(result, removePreparedBundle(temp)) }()
	dest, _, err = publishDeploymentBundle(root, temp, id)
	return dest, id, err
}
