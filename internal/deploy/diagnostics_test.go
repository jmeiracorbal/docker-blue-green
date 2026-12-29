package deploy

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

type diagnosticRunner struct { inspected bool }
func (r *diagnosticRunner) Run(context.Context,string,[]string,string,...string)error{
	err:=exec.Command("sh","-c","exit 17").Run()
	return errors.Join(err,errors.New("SYNTHETIC_SECRET_MUST_NOT_LEAK"))
}
func (r *diagnosticRunner) Output(_ context.Context,_ string,_ []string,_ string,args ...string)(string,error){
	if strings.HasSuffix(strings.Join(args," "),"ps -a -q"){return strings.Repeat("a",64),nil}
	if len(args)>0&&args[0]=="inspect"{r.inspected=true;return "database\texited\t1\tunhealthy",nil}
	return "",errors.New("SYNTHETIC_SECRET_MUST_NOT_LEAK")
}
func TestComposeFailureIsStructuredAndDoesNotExposeProcessOutput(t *testing.T){
	runner:=&diagnosticRunner{}
	c:=Controller{Runner:runner,SecretOverlay:"private/compose.json"}
	err:=c.run(context.Background(),".","deploy/infrastructure/compose.yml",release("v1"),"blue","up","-d")
	var f *Failure
	if !errors.As(err,&f){t.Fatalf("missing structured diagnostic: %v",err)}
	if strings.Contains(err.Error(),"SYNTHETIC_SECRET")||f.Phase!="infrastructure"||f.Kind!="startup"||f.Operation!="up"||f.ExitCode==nil||*f.ExitCode!=17{t.Fatalf("unsafe or incorrect diagnostic: %v",err)}
	if !runner.inspected||len(f.Services)!=1||f.Services[0].Service!="database"||f.Services[0].ExitCode!=1{t.Fatalf("missing service evidence: %v",err)}
}

func TestFailurePreservesContextIdentityWithoutLeakingCause(t *testing.T) {
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		err := safeFailure(context.Background(), "application", "run", "indeterminate", "failed",
			errors.Join(cause, errors.New("SYNTHETIC_SECRET_MUST_NOT_LEAK")))
		if !errors.Is(err, cause) || strings.Contains(err.Error(), "SYNTHETIC_SECRET") || errors.Unwrap(err) != nil {
			t.Fatalf("unsafe or lost context identity: %v", err)
		}
	}
}
