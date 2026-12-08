package deploy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type cutoverCrash struct{}

type crashRunner struct {
	fakeRunner
	stateDir string
	operation string
}

func (r *crashRunner) Run(ctx context.Context, dir string, env []string, bin string, args ...string) error {
	if err := r.fakeRunner.Run(ctx,dir,env,bin,args...); err != nil { return err }
	if strings.Contains(strings.Join(args," "), "caddy reload") {
		s,err := readState(r.stateDir)
		if err != nil { return err }
		if s.Phase == phaseSwitching && s.Pending != nil && s.Pending.Operation == r.operation {
			// Model interruption after Caddy accepts the new configuration,
			// but before the final stable state can be written.
			panic(cutoverCrash{})
		}
	}
	return nil
}

func expectCutoverCrash(t *testing.T, run func() error) {
	t.Helper()
	defer func(){
		if _,ok:=recover().(cutoverCrash);!ok { t.Fatal("expected interruption after traffic reload") }
	}()
	if err:=run();err!=nil { t.Fatalf("operation failed before interruption: %v",err) }
}

func readTestState(t *testing.T, root string) State {
	t.Helper()
	s,err:=readState(filepath.Join(root,".bluegreen"))
	if err!=nil { t.Fatal(err) }
	return s
}

func assertRouteSlot(t *testing.T, root, slot string) {
	t.Helper()
	b,err:=os.ReadFile(routeFile(root,"demo"))
	if slot=="" {
		if !os.IsNotExist(err) { t.Fatalf("initial aborted deployment still has a route: %s (%v)",b,err) }
		return
	}
	if err!=nil || !strings.Contains(string(b),"demo-"+slot+"-api:8000") { t.Fatalf("expected %s route: %s (%v)",slot,b,err) }
}

func twoReleases(t *testing.T) (Controller, *fakeRunner, State) {
	t.Helper()
	root:=testRoot(t)
	runner:=&fakeRunner{}
	c:=Controller{Root:root,Runner:runner}
	for _,version:=range []string{"v1","v2"} {
		if err:=c.Deploy(context.Background(),release(version));err!=nil { t.Fatal(err) }
	}
	return c,runner,readTestState(t,root)
}

func TestInterruptedRollbackRestoresCommittedTrafficAndHistory(t *testing.T) {
	c,_,before:=twoReleases(t)
	ctx:=context.Background()
	crash:=&crashRunner{stateDir:filepath.Join(c.Root,".bluegreen"),operation:operationRollback}
	c.Runner=crash
	expectCutoverCrash(t,func()error{return c.Rollback(ctx,"demo")})
	pending:=readTestState(t,c.Root)
	if pending.Phase!=phaseSwitching || pending.Pending==nil || pending.Pending.Operation!=operationRollback ||
		pending.ActiveHash!=before.ActiveHash || pending.PreviousHash!=before.PreviousHash {
		t.Fatalf("rollback did not retain both identities: %+v",pending)
	}
	assertRouteSlot(t,c.Root,"blue")
	runner:=&fakeRunner{}
	c.Runner=runner
	if err:=os.RemoveAll(filepath.Join(c.Root,"deploy"));err!=nil{t.Fatal(err)}
	if err:=c.Recover(ctx,"demo");err!=nil{t.Fatal(err)}
	assertRouteSlot(t,c.Root,"green")
	after:=readTestState(t,c.Root)
	if after.Phase!="" || after.Pending!=nil || after.ActiveHash!=before.ActiveHash || after.PreviousHash!=before.PreviousHash || after.AutoReconcilePaused {
		t.Fatalf("interrupted rollback changed committed history: %+v",after)
	}
	for _,call:=range runner.calls {
		if strings.Contains(call," down ") || strings.Contains(call," pull") {
			t.Fatalf("rollback recovery mutated application containers: %s",call)
		}
	}
	stable:=stateBytes(t,c.Root)
	if err:=c.Recover(ctx,"demo");err!=nil{t.Fatal(err)}
	if stateBytes(t,c.Root)!=stable{t.Fatal("stable recovery rewrote history")}
	if err:=c.Rollback(ctx,"demo");err!=nil{t.Fatal(err)}
	restored:=readTestState(t,c.Root)
	if !restored.AutoReconcilePaused || restored.ActiveHash!=before.PreviousHash{t.Fatal("retry did not complete rollback")}
	stable=stateBytes(t,c.Root)
	if err:=c.Recover(ctx,"demo");err!=nil{t.Fatal(err)}
	if stateBytes(t,c.Root)!=stable{t.Fatal("recovery reversed a committed rollback")}
}

func TestFailedPreparationInvalidatesOverwrittenPreviousSlot(t *testing.T) {
	c,runner,before:=twoReleases(t)
	ctx:=context.Background()
	compose:=filepath.Join(c.Root,"deploy","compose.yml")
	file,err:=os.OpenFile(compose,os.O_APPEND|os.O_WRONLY,0)
	if err!=nil{t.Fatal(err)}
	if _,err:=file.WriteString("\n# third immutable contract\n");err!=nil{file.Close();t.Fatal(err)}
	if err:=file.Close();err!=nil{t.Fatal(err)}
	runner.failOn="up -d --no-build"
	if err:=c.Deploy(ctx,release("v3"));err==nil{t.Fatal("expected preparation failure")}
	pending:=readTestState(t,c.Root)
	if pending.Pending==nil || pending.Phase!=phasePreparing || pending.ActiveHash!=before.ActiveHash ||
		pending.PreviousVersion!="" || pending.PreviousBundle!="" || pending.PreviousHash!="" {
		t.Fatalf("stale rollback history remains: %+v",pending)
	}
	target:=pending.Pending.Target.Bundle
	if target==before.ActiveBundle{t.Fatal("fixture did not create an independent bundle")}
	assertRouteSlot(t,c.Root,"green")
	if err:=os.RemoveAll(filepath.Join(c.Root,"deploy"));err!=nil{t.Fatal(err)}
	runner.failOn=""
	if err:=c.Recover(ctx,"demo");err!=nil{t.Fatal(err)}
	after:=readTestState(t,c.Root)
	if after.Pending!=nil || after.Phase!="" || after.ActiveHash!=before.ActiveHash || after.PreviousVersion!="" {
		t.Fatalf("recovery resurrected invalid history: %+v",after)
	}
	if _,err:=os.Stat(filepath.Join(c.Root,".bluegreen","bundles",target));!os.IsNotExist(err){t.Fatalf("abandoned bundle retained: %v",err)}
	if _,err:=bundleDirectory(c.Root,before.ActiveBundle);err!=nil{t.Fatal(err)}
	if !strings.Contains(strings.Join(runner.calls,"\n"),"down --remove-orphans"){t.Fatal("abandoned application was not removed")}
	if err:=c.Rollback(ctx,"demo");err==nil || !strings.Contains(err.Error(),"no previous release"){t.Fatalf("unsafe rollback result: %v",err)}
	assertRouteSlot(t,c.Root,"green")
}

func TestInterruptedDeployCutoverAndRetryableRecovery(t *testing.T) {
	c,_,before:=twoReleases(t)
	ctx:=context.Background()
	c.Runner=&crashRunner{stateDir:filepath.Join(c.Root,".bluegreen"),operation:operationDeploy}
	expectCutoverCrash(t,func()error{return c.Deploy(ctx,release("v3"))})
	assertRouteSlot(t,c.Root,"blue")
	pending:=readTestState(t,c.Root)
	if pending.Pending==nil || pending.Phase!=phaseSwitching || pending.PreviousVersion!=""{t.Fatalf("missing journal: %+v",pending)}
	beforeState:=stateBytes(t,c.Root)
	runner:=&fakeRunner{failOn:"caddy reload"}
	c.Runner=runner
	if err:=c.Recover(ctx,"demo");err==nil{t.Fatal("recovery ignored reload failure")}
	if stateBytes(t,c.Root)!=beforeState{t.Fatal("failed recovery cleared journal")}
	runner.failOn="down --remove-orphans"
	if err:=c.Recover(ctx,"demo");err==nil{t.Fatal("recovery ignored cleanup failure")}
	assertRouteSlot(t,c.Root,"green")
	if stateBytes(t,c.Root)!=beforeState{t.Fatal("failed cleanup cleared journal")}
	runner.failOn=""
	calls:=len(runner.calls)
	if err:=c.Recover(ctx,"demo");err!=nil{t.Fatal(err)}
	if !strings.Contains(strings.Join(runner.calls[calls:],"\n"),"caddy reload"){t.Fatal("recovery trusted matching route file without Caddy acknowledgement")}
	state:=readTestState(t,c.Root)
	if state.Pending!=nil || state.Phase!="" || state.ActiveHash!=before.ActiveHash || state.PreviousVersion!="" {t.Fatalf("unexpected recovery state: %+v",state)}
	assertRouteSlot(t,c.Root,"green")
	if err:=c.Deploy(ctx,release("v3"));err!=nil{t.Fatal(err)}
	next:=readTestState(t,c.Root)
	if next.ActiveVersion!="v3" || next.PreviousVersion!="v2" || next.Pending!=nil{t.Fatalf("retry failed: %+v",next)}
}

func TestInitialInterruptedCutoverRemovesUncommittedRoute(t *testing.T) {
	root:=testRoot(t)
	ctx:=context.Background()
	c:=Controller{Root:root,Runner:&crashRunner{stateDir:filepath.Join(root,".bluegreen"),operation:operationDeploy}}
	expectCutoverCrash(t,func()error{return c.Deploy(ctx,release("v1"))})
	assertRouteSlot(t,root,"blue")
	c.Runner=&fakeRunner{}
	if err:=c.Recover(ctx,"demo");err!=nil{t.Fatal(err)}
	assertRouteSlot(t,root,"")
	s:=readTestState(t,root)
	if s.ActiveVersion!="" || s.PreviousVersion!="" || s.Phase!="" || s.Pending!=nil{t.Fatalf("invented initial release: %+v",s)}
	if err:=c.Recover(ctx,"demo");err!=nil{t.Fatal(err)}
	if err:=c.Deploy(ctx,release("v1"));err!=nil{t.Fatal(err)}
	assertRouteSlot(t,root,"blue")
}

func TestRollbackRejectsDifferentRuntimeImageWithoutChangingState(t *testing.T) {
	c,runner,_:=twoReleases(t)
	before:=stateBytes(t,c.Root)
	runner.badIdentity=true
	if err:=c.Rollback(context.Background(),"demo");err==nil || !strings.Contains(err.Error(),"different image"){t.Fatalf("rollback identity failure: %v",err)}
	if stateBytes(t,c.Root)!=before{t.Fatal("invalid rollback modified state")}
	assertRouteSlot(t,c.Root,"green")
}

func TestRecoveryRejectsWrongProjectAndLegacyIncompleteState(t *testing.T) {
	c,runner,before:=twoReleases(t)
	ctx:=context.Background()
	pending:=before
	pending.Pending=&transition{Operation:operationRollback,Target:before.previous("demo")}
	pending.Phase=phaseSwitching
	dir:=filepath.Join(c.Root,".bluegreen")
	if err:=saveState(dir,pending);err!=nil{t.Fatal(err)}
	saved:=stateBytes(t,c.Root)
	count:=len(runner.calls)
	if err:=c.Recover(ctx,"different");err==nil{t.Fatal("accepted different project")}
	if len(runner.calls)!=count || stateBytes(t,c.Root)!=saved{t.Fatal("wrong project changed runtime or state")}
	// Pre-transaction versions did not persist a complete pending target.
	// Their interrupted state is not silently interpreted as a new journal.
	if err:=os.WriteFile(filepath.Join(dir,"state.json"),[]byte("{\"phase\":\"switching\",\"pending_slot\":\"blue\",\"pending_version\":\"v3\"}\n"),0600);err!=nil{t.Fatal(err)}
	if err:=c.Recover(ctx,"demo");err==nil{t.Fatal("accepted incomplete legacy state")}
	if len(runner.calls)!=count{t.Fatal("incompatible state changed runtime")}
}


func TestMalformedStableStateCannotTriggerDockerOrPrune(t *testing.T) {
    c,runner,stable:=twoReleases(t)
    ctx:=context.Background()
    dir:=filepath.Join(c.Root,".bluegreen")
    statePath:=filepath.Join(dir,"state.json")
    activeBundle:=stable.ActiveBundle
    count:=len(runner.calls)
    malformed:=stable
    malformed.PreviousSlot=stable.ActiveSlot
    if err:=saveState(dir,malformed);err!=nil{t.Fatal(err)}
    if err:=c.Recover(ctx,"demo");err==nil{t.Fatal("accepted colliding persisted slots")}
    if err:=c.Deploy(ctx,release("v3"));err==nil{t.Fatal("deployed with colliding persisted slots")}
    malformed=State{ActiveBundle:activeBundle}
    if err:=saveState(dir,malformed);err!=nil{t.Fatal(err)}
    if err:=c.Recover(ctx,"demo");err==nil{t.Fatal("accepted incomplete active identity")}
    if err:=os.WriteFile(statePath,[]byte("null\n"),0600);err!=nil{t.Fatal(err)}
    if err:=c.Recover(ctx,"demo");err==nil{t.Fatal("accepted null state")}
    if len(runner.calls)!=count{t.Fatal("invalid state changed Docker or Caddy")}
    if _,err:=bundleDirectory(c.Root,activeBundle);err!=nil{t.Fatal("invalid state pruned retained bundle")}
}
