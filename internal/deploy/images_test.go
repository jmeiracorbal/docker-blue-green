package deploy

import (
    "context"
    "encoding/json"
    "errors"
    "fmt"
    "os"
    "path/filepath"
    "reflect"
    "strings"
    "testing"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
    "github.com/jmeiracorbal/docker-blue-green/internal/hostscope"
    "github.com/jmeiracorbal/docker-blue-green/internal/testfixture"
)

func releaseWithDigest(version,digit string)Release{
    r:=release(version)
    r.Images["api"]="ghcr.io/example/api@sha256:"+strings.Repeat(digit,64)
    return r
}

func removals(calls []string)[]string{
    var out []string
    for _,call:=range calls{
        if strings.HasPrefix(call,"docker image rm --no-prune "){
            out=append(out,strings.TrimPrefix(call,"docker image rm --no-prune "))
        }
    }
    return out
}

// Model the Docker image inventory and exact reference removal, independent
// of the releases submitted to the controller. No repository discovery.
type imageRunner struct{
    fakeRunner
    local map[string]string
    runtime map[string]string
    tags map[string]string
    failRemoval string
    inspectFailure bool
    listingFailure bool
}

func newImageRunner()*imageRunner{
    return &imageRunner{local:map[string]string{},runtime:map[string]string{},tags:map[string]string{}}
}
func (r *imageRunner) add(ref string){
    key,digest,err:=parseImageReference(ref)
    if err!=nil{panic(err)}
    r.local[key]=digest
}
func (r *imageRunner) Run(ctx context.Context,dir string,env []string,bin string,args ...string)error{
    if err:=r.fakeRunner.Run(ctx,dir,env,bin,args...);err!=nil{return err}
    if len(args)>0&&args[0]=="compose"{
        for i,arg:=range args{
            if arg!="pull"{continue}
            values:=map[string]string{}
            for _,entry:=range env{key,value,ok:=strings.Cut(entry,"=");if ok{values[key]=value}}
            if i+2>=len(args)||args[i+1]!="--policy"||args[i+2]!="missing"{return errors.New("pull must use explicit missing policy")}
            raw,err:=fakeResolvedCompose(args,values)
            if err!=nil{return err}
            var model resolvedCompose
            if err:=json.Unmarshal([]byte(raw),&model);err!=nil{return err}
            for _,service:=range args[i+3:]{
                ref:=model.Services[service].Image
                if ref==""{return errors.New("service has no acquired image")}
                r.add(ref)
            }
            break
        }
    }
    if len(args)==4&&args[0]=="image"&&args[1]=="rm"&&args[2]=="--no-prune"{
        if r.failRemoval==args[3]{return errors.New("synthetic removal failure")}
        delete(r.local,args[3])
    }
    return nil
}
func (r *imageRunner) Output(ctx context.Context,dir string,env []string,bin string,args ...string)(string,error){
    if len(args)>=2&&args[0]=="image"&&args[1]=="ls"{
        r.calls=append(r.calls,bin+" "+strings.Join(args," "))
        if r.listingFailure{return "",errors.New("synthetic listing failure")}
        var lines []string
        for _,ref:=range sortedKeys(r.local){lines=append(lines,ref+"\t"+r.local[ref]+"\t<none>")}
        for _,ref:=range sortedKeys(r.tags){
            // A separately tagged repository can protect the same local ID
            // without having the candidate's RepoDigest.
            lines=append(lines,ref+"@<none>\t"+r.tags[ref]+"\tkeep")
        }
        return strings.Join(lines,"\n"),nil
    }
    if strings.Join(args," ")=="ps -aq --no-trunc"{
        r.calls=append(r.calls,bin+" "+strings.Join(args," "))
        return strings.Join(sortedKeys(r.runtime),"\n"),nil
    }
    if len(args)==6&&args[0]=="inspect"&&args[1]=="--type"&&args[2]=="container"{
        if r.inspectFailure{return "",errors.New("synthetic inspection failure")}
        return r.runtime[args[5]],nil
    }
    return r.fakeRunner.Output(ctx,dir,env,bin,args...)
}

func setImageRetention(t *testing.T,root string,n int){
    t.Helper()
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    cfg.Retention=&config.Retention{Images:n}
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
}

func deployImageVersion(t *testing.T,c Controller,runner *imageRunner,version,digit string)Release{
    t.Helper()
    r:=releaseWithDigest(version,digit)
    runner.add(r.Images["api"])
    if err:=c.Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    return r
}

func TestImageRetentionKeepsBothSlotsAndAdditionalGenerations(t *testing.T){
    for n:=0;n<=2;n++{
        t.Run(fmt.Sprint(n),func(t *testing.T){
            root:=testRoot(t)
            if n>0{setImageRetention(t,root,n)}
            runner:=newImageRunner()
            c:=Controller{Root:root,Runner:runner}
            unrelated:=releaseWithDigest("unrelated","9").Images["api"]
            runner.add(unrelated)
            for i:=1;i<=4;i++{deployImageVersion(t,c,runner,fmt.Sprintf("v%d",i),fmt.Sprint(i))}
            if len(runner.local)!=3+n{t.Fatalf("incorrect retained inventory: %v",runner.local)}
            for i:=1;i<=4;i++{
                ref:=releaseWithDigest("",fmt.Sprint(i)).Images["api"]
                if _,ok:=runner.local[ref];ok!=(i>=3-n){t.Fatalf("incorrect retention of %s",ref)}
            }
            if _,ok:=runner.local[unrelated];!ok{t.Fatal("removed unrelated repository digest")}
            state:=readTestState(t,root)
            if state.ActiveVersion!="v4"||state.PreviousVersion!="v3"||len(state.ImageInventory.History)!=n||len(state.ImageInventory.Candidates)!=0{
                t.Fatalf("incorrect committed history: %+v",state.ImageInventory)
            }
            if err:=c.Rollback(context.Background(),"demo");err!=nil{t.Fatal(err)}
            if len(runner.local)!=3+n{t.Fatal("rollback advanced image history")}
        })
    }
}

func TestRetentionReducesHistoryAndDoesNotCountRepeatedDigestAsMoreImages(t *testing.T){
    root:=testRoot(t)
    setImageRetention(t,root,2)
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    deployImageVersion(t,c,runner,"v1","1")
    deployImageVersion(t,c,runner,"v2","1")
    deployImageVersion(t,c,runner,"v3","2")
    setImageRetention(t,root,0)
    deployImageVersion(t,c,runner,"v4","2")
    if len(runner.local)!=1{t.Fatalf("duplicate or expired image retained: %v",runner.local)}
    if got:=removals(runner.calls);len(got)!=1||got[0]!=releaseWithDigest("","1").Images["api"]{t.Fatalf("incorrect removal: %v",got)}
    setImageRetention(t,root,3)
    deployImageVersion(t,c,runner,"v5","3")
    if len(readTestState(t,root).ImageInventory.History)!=1{t.Fatal("increasing retention invented deleted history")}
}

func TestImageCleanupFailureIsReportedAfterCommitAndRetried(t *testing.T){
    for _,recover:=range []bool{false,true}{
        t.Run(fmt.Sprint(recover),func(t *testing.T){
            root:=testRoot(t)
            runner:=newImageRunner()
            c:=Controller{Root:root,Runner:runner}
            first:=deployImageVersion(t,c,runner,"v1","1")
            deployImageVersion(t,c,runner,"v2","2")
            third:=releaseWithDigest("v3","3")
            runner.add(third.Images["api"])
            runner.failRemoval=first.Images["api"]
            err:=c.Deploy(context.Background(),third)
            if err==nil||!strings.Contains(err.Error(),"traffic switched; prune old images"){t.Fatalf("missing committed cleanup error: %v",err)}
            state:=readTestState(t,root)
            if state.ActiveVersion!="v3"||state.Pending!=nil||!reflect.DeepEqual(state.ImageInventory.Candidates,[]string{first.Images["api"]}){t.Fatalf("lost durable cleanup work: %+v",state)}
            runner.failRemoval=""
            runner.calls=nil
            if recover{err=c.Recover(context.Background(),"demo")}else{err=c.Deploy(context.Background(),third)}
            if err!=nil{t.Fatal(err)}
            if _,ok:=runner.local[first.Images["api"]];ok{t.Fatal("retry left old image")}
            if callIndex(runner.calls,"up -d --no-build")>=0||callIndex(runner.calls,"--entrypoint")>=0{t.Fatal("cleanup retry redeployed application")}
            if len(readTestState(t,root).ImageInventory.Candidates)!=0{t.Fatal("retry left deletion metadata")}
        })
    }
}

func TestAbandonedImagesAreReconciledWithoutConsumingGeneration(t *testing.T){
    root:=testRoot(t)
    setImageRetention(t,root,1)
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    deployImageVersion(t,c,runner,"v1","1")
    deployImageVersion(t,c,runner,"v2","2")
    failed:=releaseWithDigest("v3","3")
    runner.failOn="up -d --no-build"
    if err:=c.Deploy(context.Background(),failed);err==nil{t.Fatal("expected failure")}
    runner.failOn=""
    if err:=c.Recover(context.Background(),"demo");err!=nil{t.Fatal(err)}
    state:=readTestState(t,root)
    if state.ActiveVersion!="v2"||state.PreviousVersion!=""||len(state.ImageInventory.History)!=1{t.Fatalf("failed deployment counted as committed: %+v",state)}
    if _,ok:=runner.local[failed.Images["api"]];ok{t.Fatal("abandoned image retained")}
}

func TestRuntimeReferencesBlockDeletionAndUnknownEvidenceFailsClosed(t *testing.T){
    root:=testRoot(t)
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    first:=deployImageVersion(t,c,runner,"v1","1")
    deployImageVersion(t,c,runner,"v2","2")
    id:=strings.Repeat("a",64)
    runner.runtime[id]=runner.local[first.Images["api"]]
    third:=releaseWithDigest("v3","3")
    runner.add(third.Images["api"])
    runner.inspectFailure=true
    if err:=c.Deploy(context.Background(),third);err==nil{t.Fatal("accepted unavailable container evidence")}
    if len(removals(runner.calls))!=0{t.Fatal("deleted without evidence")}
    runner.inspectFailure=false
    if err:=c.Recover(context.Background(),"demo");err!=nil{t.Fatal(err)}
    if _,ok:=runner.local[first.Images["api"]];!ok{t.Fatal("removed runtime-referenced image")}
    delete(runner.runtime,id)
    if err:=c.Recover(context.Background(),"demo");err!=nil{t.Fatal(err)}
    if _,ok:=runner.local[first.Images["api"]];ok{t.Fatal("did not reconcile released runtime reference")}
}

func imageSibling(t *testing.T,root,name string,runner *imageRunner)(Controller,Release){
    t.Helper()
    sibling:=filepath.Join(filepath.Dir(root),name)
    if err:=os.MkdirAll(filepath.Join(sibling,"deploy"),0755);err!=nil{t.Fatal(err)}
    app,err:=os.ReadFile(filepath.Join(root,"deploy","compose.yml"))
    if err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(sibling,"deploy","compose.yml"),app,0644);err!=nil{t.Fatal(err)}
    cfg:=config.Document{Version:config.CurrentVersion,Project:name,Routes:[]config.Route{{Host:name+".example.com",Service:"api",Port:8000}}}
    if err:=testfixture.WriteDocument(sibling,cfg);err!=nil{t.Fatal(err)}
    if err:=testfixture.SetIngress(sibling,cfg.Routes);err!=nil{t.Fatal(err)}
    r:=releaseWithDigest("v1","1")
    r.Project=name
    r.Routes=[]Route{{Host:name+".example.com",Service:"api",Port:8000}}
    return Controller{Root:sibling,Runner:runner},r
}

func TestSharedDigestProtectedAcrossProjectsAndReconciledGlobally(t *testing.T){
    root:=testRoot(t)
    runner:=newImageRunner()
    first:=Controller{Root:root,Runner:runner}
    second,r:=imageSibling(t,root,"other",runner)
    old:=deployImageVersion(t,first,runner,"v1","1").Images["api"]
    // An alias in another repository is also protected by digest and image ID.
    alias:="ghcr.io/example/other@sha256:"+strings.Repeat("1",64)
    r.Images["api"]=alias
    runner.add(alias)
    if err:=second.Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    deployImageVersion(t,first,runner,"v2","2")
    deployImageVersion(t,first,runner,"v3","3")
    if _,ok:=runner.local[old];!ok{t.Fatal("deleted digest protected by another project")}
    for i:=4;i<=5;i++{
        r.Version=fmt.Sprintf("v%d",i)
        r.Images["api"]="ghcr.io/example/other@sha256:"+strings.Repeat(fmt.Sprint(i),64)
        runner.add(r.Images["api"])
        if err:=second.Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    }
    if _,ok:=runner.local[old];ok{t.Fatal("global cleanup did not reconcile first project's pending work")}
    if _,ok:=runner.local[alias];ok{t.Fatal("released alias not reconciled")}
}

func TestManagedServerLockPreventsConcurrentProjectMutation(t *testing.T){
    root:=testRoot(t)
    runner:=newImageRunner()
    other,r:=imageSibling(t,root,"other",runner)
    unlock,err:=hostscope.LockDirectory(filepath.Dir(root),false)
    if err!=nil{t.Fatal(err)}
    defer unlock()
    if err:=other.Deploy(context.Background(),r);err==nil||!strings.Contains(err.Error(),"another managed server operation"){t.Fatalf("concurrent operation accepted: %v",err)}
    if len(runner.calls)!=0{t.Fatal("Docker mutation under another project lock")}
}

func TestRemovedInfrastructureServiceRemainsOwnedUntilItsGenerationExpires(t *testing.T){
    root:=testRoot(t)
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    first:=infrastructureMigrationFixture(t,root)
    for _,ref:=range first.Images{runner.add(ref)}
    if err:=c.Deploy(context.Background(),first);err!=nil{t.Fatal(err)}
    old:=first.Images["migrate"]
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    cfg.Lifecycle=nil
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte("services: {}\n"),0644);err!=nil{t.Fatal(err)}
    deployImageVersion(t,c,runner,"v2","2")
    if _,ok:=runner.local[old];!ok{t.Fatal("removed image still referenced by rollback slot")}
    deployImageVersion(t,c,runner,"v3","3")
    if _,ok:=runner.local[old];ok{t.Fatal("removed service image was forgotten")}
}

func TestUnknownSiblingStateBlocksDeletion(t *testing.T){
    root:=testRoot(t)
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    old:=deployImageVersion(t,c,runner,"v1","1").Images["api"]
    deployImageVersion(t,c,runner,"v2","2")
    sibling:=filepath.Join(filepath.Dir(root),"unknown",".bluegreen")
    if err:=os.MkdirAll(sibling,0700);err!=nil{t.Fatal(err)}
    if err:=os.WriteFile(filepath.Join(sibling,"state.json"),[]byte("{bad state"),0600);err!=nil{t.Fatal(err)}
    third:=releaseWithDigest("v3","3")
    runner.add(third.Images["api"])
    if err:=c.Deploy(context.Background(),third);err==nil{t.Fatal("unverified sibling state accepted")}
    if len(removals(runner.calls))!=0{t.Fatal("deleted images without verifying other projects")}
    if readTestState(t,root).ActiveVersion!="v3"{t.Fatal("maintenance failure reversed traffic")}
    if err:=os.Remove(filepath.Join(sibling,"state.json"));err!=nil{t.Fatal(err)}
    if err:=c.Recover(context.Background(),"demo");err!=nil{t.Fatal(err)}
    if _,ok:=runner.local[old];ok{t.Fatal("verified retry left old image")}
}

func TestAbandonedReleaseDoesNotOwnPreexistingOrUnpulledImages(t *testing.T){
    for _,preexisting:=range []bool{false,true}{
        t.Run(fmt.Sprint(preexisting),func(t *testing.T){
            root:=testRoot(t)
            runner:=newImageRunner()
            c:=Controller{Root:root,Runner:runner}
            deployImageVersion(t,c,runner,"v1","1")
            failed:=releaseWithDigest("v2","2")
            if preexisting{runner.add(failed.Images["api"])}
            // Fail the pull itself, so no reference was acquired by this release.
            runner.failOn="deploy/compose.yml pull --policy missing api"
            if err:=c.Deploy(context.Background(),failed);err==nil{t.Fatal("expected failure")}
            pending:=readTestState(t,root).Pending
            if len(pending.AcquiredImages)!=0||len(pending.PullIntent)!=0{t.Fatal("unobserved acquisition was recorded")}
            runner.failOn=""
            runner.calls=nil
            if err:=c.Recover(context.Background(),"demo");err!=nil{t.Fatal(err)}
            if _,present:=runner.local[failed.Images["api"]];present!=preexisting{t.Fatal("preexisting image ownership changed")}
            if len(removals(runner.calls))!=0{t.Fatal("unowned image deletion attempted")}
        })
    }
}

func TestInterruptedPullRequiresObservedExactReference(t *testing.T){
    root:=testRoot(t)
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    deployImageVersion(t,c,runner,"v1","1")
    failed:=releaseWithDigest("v2","2")
    runner.failOn="deploy/compose.yml pull --policy missing api"
    if err:=c.Deploy(context.Background(),failed);err==nil{t.Fatal("expected failure")}
    state:=readTestState(t,root)
    // Model an interruption after the durable intent and before observation.
    state.Pending.PullIntent=[]string{failed.Images["api"]}
    if err:=saveState(filepath.Join(root,".bluegreen"),state);err!=nil{t.Fatal(err)}
    runner.add(failed.Images["api"])
    runner.failOn=""
    if err:=c.Recover(context.Background(),"demo");err!=nil{t.Fatal(err)}
    if _,present:=runner.local[failed.Images["api"]];present{t.Fatal("observed acquisition not reconciled")}
}

func TestImageReferenceCanonicalizationSeparatesRegistries(t *testing.T){
    digest:="@sha256:"+strings.Repeat("a",64)
    key:=func(value string)string{
        t.Helper()
        k,_,err:=parseImageReference(value+digest)
        if err!=nil{t.Fatal(err)}
        return k
    }
    if key("busybox")!=key("docker.io/library/busybox")||key("index.docker.io/library/busybox")!=key("busybox"){
        t.Fatal("equivalent Docker Hub reference did not normalize")
    }
    if key("docker.io/localhost/app")==key("localhost/app")||key("docker.io/library/app")==key("registry.example.com/library/app"){
        t.Fatal("distinct registries collided")
    }
    if key("localhost:5000/app:latest")!=key("localhost:5000/app"){t.Fatal("digest-qualified tag changed image identity")}
    for _,raw:=range []string{"@sha256:"+strings.Repeat("a",64),"bad reference"+digest,"nginx:latest"}{
        if _,_,err:=parseImageReference(raw);err==nil{t.Fatalf("invalid immutable reference accepted: %s",raw)}
    }
}

func TestInventoryCannotMoveToAnotherDaemon(t *testing.T){
    root:=testRoot(t)
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    deployImageVersion(t,c,runner,"v1","1")
    state:=readTestState(t,root)
    state.ImageInventory.DaemonID="different-daemon"
    if err:=saveState(filepath.Join(root,".bluegreen"),state);err!=nil{t.Fatal(err)}
    runner.calls=nil
    if err:=c.Deploy(context.Background(),releaseWithDigest("v2","2"));err==nil{t.Fatal("accepted foreign inventory")}
    if len(runner.calls)!=0{t.Fatal("foreign daemon inventory reached deployment")}
}


func TestExternalInfrastructureSharesReleaseGenerationRetention(t *testing.T){
    for _,retain:=range []int{0,1,2}{
        t.Run(fmt.Sprint(retain),func(t *testing.T){
            root:=testRoot(t)
            if retain!=0{setImageRetention(t,root,retain)}
            runner:=newImageRunner()
            c:=Controller{Root:root,Runner:runner}
            var external []string
            for n:=1;n<=4;n++{
                image:=fmt.Sprintf("postgres:%d-alpine",15+n)
                compose:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  database:\n    image: "+image+"\n"
                if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(compose),0644);err!=nil{t.Fatal(err)}
                r:=deployImageVersion(t,c,runner,fmt.Sprintf("v%d",n),fmt.Sprint(n))
                state:=readTestState(t,root)
                expected,err:=fakeRegistryImage(image)
                if err!=nil{t.Fatal(err)}
                if state.ActiveExternalImages["database"]!=expected{t.Fatalf("external image missing from committed identity: %+v",state.ActiveExternalImages)}
                if _,ok:=runner.local[expected];!ok{t.Fatal("external image was not acquired")}
                if _,err:=retainedSlotRoot(root,state.active(r.Project));err!=nil{t.Fatal(err)}
                if _,err:=os.Stat(filepath.Join(root,".bluegreen",infrastructureImageLockName));!os.IsNotExist(err){t.Fatal("native image lock survived committed cleanup")}
                external=append(external,expected)
            }
            if len(runner.local)!=2*(2+retain){t.Fatalf("incorrect combined image retention: %v",runner.local)}
            for i,ref:=range external{
                _,ok:=runner.local[ref]
                if ok!=(i>=2-retain){t.Fatalf("incorrect external generation retention: %s",ref)}
            }
            state:=readTestState(t,root)
            if len(state.ImageInventory.History)!=retain{t.Fatal("external images created separate historical generations")}
            if err:=c.Rollback(context.Background(),"demo");err!=nil{t.Fatal(err)}
            if len(runner.local)!=2*(2+retain){t.Fatal("rollback changed combined image retention")}
        })
    }
}

func TestExternalImageEvidenceIsBoundToCommittedIdentity(t *testing.T){
    root:=testRoot(t)
    compose:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  database:\n    image: postgres:17-alpine\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(compose),0644);err!=nil{t.Fatal(err)}
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    release:=deployImageVersion(t,c,runner,"v1","1")
    state:=readTestState(t,root)
    runner.calls=nil
    if err:=c.Deploy(context.Background(),release);err!=nil{t.Fatal(err)}
    if callIndex(runner.calls,"--resolve-image-digests")>=0||callIndex(runner.calls," pull --policy missing ")>=0{t.Fatal("same-release retry resolved or acquired images again")}
    state.ActiveExternalImages["database"]="docker.io/library/postgres@sha256:"+strings.Repeat("f",64)
    if err:=saveState(filepath.Join(root,".bluegreen"),state);err!=nil{t.Fatal(err)}
    runner.calls=nil
    if err:=c.Recover(context.Background(),"demo");err==nil{t.Fatal("tampered external identity was accepted")}
    if len(removals(runner.calls))!=0{t.Fatal("removed images using tampered identity")}
}


func TestExternalResolutionFailureNeverFallsBackToTagPull(t *testing.T){
    root:=testRoot(t)
    compose:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  database:\n    image: postgres:17-alpine\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(compose),0644);err!=nil{t.Fatal(err)}
    runner:=&fakeRunner{failOn:"config --resolve-image-digests"}
    c:=Controller{Root:root,Runner:runner}
    if err:=c.Deploy(context.Background(),release("v1"));err==nil{t.Fatal("unresolved external tag was accepted")}
    if callIndex(runner.calls," pull --policy missing ")>=0||callIndex(runner.calls,"infrastructure/compose.yml"," up ")>=0{
        t.Fatal("unresolved external image reached acquisition or startup")
    }
    state:=readTestState(t,root)
    if state.Pending!=nil||state.ActiveVersion!=""{t.Fatal("failed resolution changed committed state")}
    if _,err:=os.Stat(filepath.Join(root,".bluegreen",infrastructureImageLockName));!os.IsNotExist(err){t.Fatal("failed resolution left an image lock")}
}

func TestInterruptedExternalAcquisitionReusesResolvedDigest(t *testing.T){
    root:=testRoot(t)
    compose:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  database:\n    image: postgres:17-alpine\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(compose),0644);err!=nil{t.Fatal(err)}
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    r:=releaseWithDigest("v1","1")
    // Fail the acquisition, rather than resolution, after the journal
    // records its exact digest. The same release must not resolve again.
    runner.failOn="pull --policy missing database"
    if err:=c.Deploy(context.Background(),r);err==nil{t.Fatal("expected interrupted acquisition")}
    state:=readTestState(t,root)
    if state.Pending==nil{t.Fatal("missing durable acquisition intent")}
    digest:=state.Pending.Target.ExternalImages["database"]
    if digest==""{t.Fatal("missing resolved digest")}
    runner.failOn=""
    if err:=c.Recover(context.Background(),"demo");err!=nil{t.Fatal(err)}
    recovered:=readTestState(t,root).ImageInventory.Recovered
    if recovered==nil||recovered.ExternalImages["database"]!=digest{t.Fatal("explicit recovery discarded resolved digest")}
    runner.failOn="config --resolve-image-digests"
    runner.calls=nil
    if err:=c.Deploy(context.Background(),r);err!=nil{t.Fatal(err)}
    if callIndex(runner.calls,"--resolve-image-digests")>=0{t.Fatal("retry re-resolved external tag")}
    if readTestState(t,root).ActiveExternalImages["database"]!=digest{t.Fatal("retry changed the journaled digest")}
    if _,err:=os.Stat(filepath.Join(root,".bluegreen",infrastructureImageLockName));!os.IsNotExist(err){t.Fatal("recovery left an image lock")}
}

func TestCurrentImageEvidenceCannotBeInterpretedAsHistorical(t *testing.T){
    root:=testRoot(t)
    raw:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  database:\n    image: postgres:17-alpine\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(raw),0644);err!=nil{t.Fatal(err)}
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    deployImageVersion(t,c,runner,"v1","1")
    state:=readTestState(t,root)
    if state.ActiveImageEvidenceVersion!=currentImageEvidenceVersion{t.Fatal("missing explicit evidence version")}
    original:=state
    state.ActiveExternalImages=nil
    state.ActiveImageEvidenceVersion=historicalImageEvidenceVersion
    if err:=saveState(filepath.Join(root,".bluegreen"),state);err!=nil{t.Fatal(err)}
    if err:=c.Recover(context.Background(),"demo");err==nil{t.Fatal("stripped current evidence accepted as historical")}
    state=original
    state.ActiveExternalImages=nil
    state.ActiveHash=deploymentIdentity(state.active("demo").Release,state.ActiveSecretRevision,state.ActiveBundle,currentImageEvidenceVersion,nil)
    if err:=saveState(filepath.Join(root,".bluegreen"),state);err!=nil{t.Fatal(err)}
    if err:=c.Recover(context.Background(),"demo");err==nil{t.Fatal("incomplete current image set accepted")}
}

func TestExternalOneOffUsesUnifiedInventoryAndNeverStartsPersistently(t *testing.T){
    root:=testRoot(t)
    raw:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  task:\n    image: busybox:1.36.1\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(raw),0644);err!=nil{t.Fatal(err)}
    cfg,err:=config.Load(root)
    if err!=nil{t.Fatal(err)}
    cfg.Lifecycle=&config.Lifecycle{OneOffServices:[]string{"task"},BeforeStart:[]config.LifecycleStep{{Service:"task",Entrypoint:"true",TimeoutSeconds:30}}}
    if err:=testfixture.WriteDocument(root,cfg);err!=nil{t.Fatal(err)}
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    deployImageVersion(t,c,runner,"v1","1")
    state:=readTestState(t,root)
    ref:=state.ActiveExternalImages["task"]
    if ref==""{t.Fatal("external task not inventoried")}
    if _,ok:=runner.local[ref];!ok{t.Fatal("external task was not acquired")}
    if callIndex(runner.calls,"infrastructure/compose.yml"," pull --policy missing task")<0||
        callIndex(runner.calls,"infrastructure/compose.yml"," run --rm --no-deps -T --pull never --entrypoint true task")<0{
        t.Fatal("missing unified acquisition or explicit one-off execution")
    }
    if callIndex(runner.calls,"infrastructure/compose.yml"," up -d ")>=0{t.Fatal("external one-off started persistently")}
}

func TestProjectAndStateDirectorySymlinksAreRejected(t *testing.T){
    root:=testRoot(t)
    alias:=filepath.Join(filepath.Dir(root),"alias")
    if err:=os.Symlink(root,alias);err!=nil{t.Fatal(err)}
    runner:=newImageRunner()
    if err:=(Controller{Root:alias,Runner:runner}).Deploy(context.Background(),release("v1"));err==nil{t.Fatal("accepted a symbolic project root")}
    target:=t.TempDir()
    stateDir:=filepath.Join(root,".bluegreen")
    if err:=os.Symlink(target,stateDir);err!=nil{t.Fatal(err)}
    if err:=(Controller{Root:root,Runner:runner}).Deploy(context.Background(),release("v1"));err==nil{t.Fatal("accepted a symbolic state directory")}
    if len(runner.calls)!=0{t.Fatal("unsafe root reached Docker")}
}

type orphanTestRunner struct{
    *imageRunner
    id,project,service,workingDir string
    present,running bool
}
func (r *orphanTestRunner) Output(ctx context.Context,dir string,env []string,bin string,args ...string)(string,error){
    command:=strings.Join(args," ")
    if command=="ps -aq --no-trunc --filter label=com.docker.compose.project="+r.project{
        r.calls=append(r.calls,"docker "+command)
        if r.present{return r.id,nil}
        return "",nil
    }
    if len(args)==6&&args[0]=="inspect"&&strings.Contains(args[4],"project.working_dir")&&args[5]==r.id{
        r.calls=append(r.calls,"docker "+command)
        return fmt.Sprintf("%s\t%s\t%s\tFalse\t%t",r.project,r.service,r.workingDir,r.running),nil
    }
    return r.imageRunner.Output(ctx,dir,env,bin,args...)
}
func (r *orphanTestRunner) Run(ctx context.Context,dir string,env []string,bin string,args ...string)error{
    if err:=r.imageRunner.Run(ctx,dir,env,bin,args...);err!=nil{return err}
    if strings.Join(args," ")=="container stop "+r.id{r.running=false}
    if strings.Join(args," ")=="container rm "+r.id{
        if r.running{return errors.New("attempted to remove a running container")}
        r.present=false
        delete(r.runtime,r.id)
    }
    return nil
}

func TestObsoleteInfrastructureRetiresOnlyAfterBothSlotsReleaseIt(t *testing.T){
    root:=testRoot(t)
    runner:=&orphanTestRunner{imageRunner:newImageRunner(),id:strings.Repeat("a",64),project:"demo-infrastructure",service:"database"}
    c:=Controller{Root:root,Runner:runner}
    raw:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  database:\n    image: postgres:17-alpine\n"
    infra:=filepath.Join(root,"deploy","infrastructure","compose.yml")
    if err:=os.WriteFile(infra,[]byte(raw),0644);err!=nil{t.Fatal(err)}
    deployImageVersion(t,c,runner.imageRunner,"v1","1")
    // The deploy helper uses the controller's actual runner.
    state:=readTestState(t,root)
    old:=state.ActiveExternalImages["database"]
    runner.workingDir=filepath.Join(root,".bluegreen","bundles",state.ActiveBundle,"deploy","infrastructure")
    runner.present,runner.running=true,true
    runner.runtime[runner.id]=runner.local[old]
    if err:=os.WriteFile(infra,[]byte("services: {}\n"),0644);err!=nil{t.Fatal(err)}
    deployImageVersion(t,c,runner.imageRunner,"v2","2")
    if !runner.present{t.Fatal("removed infrastructure needed by previous slot")}
    deployImageVersion(t,c,runner.imageRunner,"v3","3")
    if runner.present{t.Fatal("obsolete infrastructure was not retired")}
    if _,ok:=runner.local[old];ok{t.Fatal("orphaned infrastructure prevented image cleanup")}
}

func TestEmptyDeclaredImageSetStillValidatesEffectiveCompose(t *testing.T){
    root:=testRoot(t)
    runner:=&remoteTestRunner{model:`{"name":"demo-infrastructure","services":{"hidden":{"image":"busybox:1.36.1"}}}`}
    c:=Controller{Root:root,Runner:runner}
    r:=release("v1")
    if _,err:=c.resolvedRuntimeTargets(context.Background(),root,filepath.Join(root,"deploy","infrastructure","compose.yml"),r,infrastructureScope(r),nil,true);err==nil{
        t.Fatal("accepted hidden service with empty declared image set")
    }
}

func TestObsoleteInfrastructureWithoutOwnershipEvidenceFailsClosed(t *testing.T){
    root:=testRoot(t)
    runner:=&orphanTestRunner{imageRunner:newImageRunner(),id:strings.Repeat("a",64),project:"demo-infrastructure",service:"database",workingDir:filepath.Join(root,"deploy","infrastructure"),present:true,running:true}
    c:=Controller{Root:root,Runner:runner}
    p:=imageProject{root:root,project:"demo",state:State{ActiveVersion:"v1"},persistentServices:map[string]bool{}}
    if err:=c.reconcileInfrastructureContainers(context.Background(),p);err==nil{t.Fatal("unverified container ownership accepted")}
    if !runner.present||!runner.running||callIndex(runner.calls,"docker container stop")>=0||callIndex(runner.calls,"docker container rm")>=0{
        t.Fatal("unverified container was mutated")
    }
}

func TestIdenticalSlotResolutionsAreOneGeneration(t *testing.T){
    r:=release("v1")
    digest:="docker.io/library/postgres@sha256:"+strings.Repeat("a",64)
    bundle:=strings.Repeat("b",64)
    first:=slotRecord{Release:r,Bundle:bundle,Slot:"blue",ImageEvidenceVersion:currentImageEvidenceVersion,ExternalImages:map[string]string{"database":digest}}
    second:=first
    second.Slot="green"
    second.SecretRevision=strings.Repeat("c",64)
    if generationIdentity(first)!=generationIdentity(second){t.Fatal("secret rotation created another image generation")}
    if deploymentIdentity(r,"",bundle,currentImageEvidenceVersion,nil)!=deploymentIdentity(r,"",bundle,currentImageEvidenceVersion,map[string]string{}){
        t.Fatal("empty resolved map changed the persisted identity")
    }
    state:=State{
        ActiveVersion:r.Version,ActiveImages:r.Images,ActiveRoutes:r.Routes,ActiveBundle:bundle,ActiveExternalImages:first.ExternalImages,
        PreviousVersion:r.Version,PreviousImages:r.Images,PreviousRoutes:r.Routes,PreviousBundle:bundle,PreviousExternalImages:map[string]string{"database":digest},
    }
    refs,found,err:=state.externalResolution("",r,bundle)
    if err!=nil||!found||refs["database"]!=digest{t.Fatalf("identical slots did not share a resolution: %v",err)}
    state.PreviousExternalImages["database"]="docker.io/library/postgres@sha256:"+strings.Repeat("d",64)
    if _,_,err:=state.externalResolution("",r,bundle);err==nil{t.Fatal("accepted conflicting resolutions for the same release")}
}

func TestRecoveredSecretRotationDoesNotDuplicateActiveResolution(t *testing.T){
    root:=testRoot(t)
    raw:="name: \"${PROJECT_NAME}-infrastructure\"\nservices:\n  database:\n    image: postgres:17-alpine\n"
    if err:=os.WriteFile(filepath.Join(root,"deploy","infrastructure","compose.yml"),[]byte(raw),0644);err!=nil{t.Fatal(err)}
    openbaoFixture(t,root)
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner,SecretResolver:secretResolver(1)}
    r:=deployImageVersion(t,c,runner,"v1","1")
    before:=readTestState(t,root)
    c.SecretResolver=secretResolver(2)
    // Fail actual startup, rather than read-only contract resolution.
    runner.failOn=" up -d --no-build"
    if err:=c.ReconcileSecrets(context.Background(),r.Project);err==nil{t.Fatal("expected interrupted secret rotation")}
    runner.failOn=""
    if err:=c.Recover(context.Background(),r.Project);err!=nil{t.Fatal(err)}
    after:=readTestState(t,root)
    if after.ImageInventory.Recovered!=nil{t.Fatal("duplicated the active release's external resolution")}
    if after.ActiveHash!=before.ActiveHash||after.ActiveExternalImages["database"]!=before.ActiveExternalImages["database"]{
        t.Fatal("recovery changed the active resolution")
    }
}

func TestRetentionProtectsIndependentTagUntilRemoved(t *testing.T){
    root:=testRoot(t)
    runner:=newImageRunner()
    c:=Controller{Root:root,Runner:runner}
    old:=deployImageVersion(t,c,runner,"v1","1").Images["api"]
    runner.tags["other.example.com/independent"]=runner.local[old]
    deployImageVersion(t,c,runner,"v2","2")
    deployImageVersion(t,c,runner,"v3","3")
    if _,present:=runner.local[old];!present{t.Fatal("removed an independently tagged image")}
    if len(readTestState(t,root).ImageInventory.Candidates)!=1{t.Fatal("protected candidate was lost")}
    delete(runner.tags,"other.example.com/independent")
    if err:=c.Recover(context.Background(),"demo");err!=nil{t.Fatal(err)}
    if _,present:=runner.local[old];present{t.Fatal("retention did not reconcile after tag removal")}
}
