package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jmeiracorbal/docker-blue-green/internal/testfixture"
)

func testKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	_ = binary.Write(&wire, binary.BigEndian, uint32(11))
	wire.WriteString("ssh-ed25519")
	_ = binary.Write(&wire, binary.BigEndian, uint32(len(public)))
	wire.Write(public)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(wire.Bytes())
}

func TestReadPublicKey(t *testing.T) {
	key := testKey(t)
	got, err := readPublicKey(strings.NewReader(key + " ci@example.com\n"))
	if err != nil || got != key {
		t.Fatalf("public key: %q, %v", got, err)
	}
	for _, invalid := range []string{
		"ssh-ed25519 invalid", "ssh-rsa AAAA", "restrict " + key,
		key + "\n" + key, "-----BEGIN OPENSSH PRIVATE KEY-----",
		strings.Repeat("x", 4097),
	} {
		if _, err := readPublicKey(strings.NewReader(invalid)); err == nil {
			t.Fatalf("accepted malformed public key")
		}
	}
}

func TestAuthorizeReconcilesManagedKeyAndPreservesIndependentKeys(t *testing.T){
    home:=t.TempDir()
    first,second,independent:=testKey(t),testKey(t),testKey(t)
    ssh:=filepath.Join(home,".ssh")
    if err:=os.Mkdir(ssh,0700);err!=nil{t.Fatal(err)}
    path:=filepath.Join(ssh,"authorized_keys")
    unrelated:="restrict "+independent+"\n"
    if err:=os.WriteFile(path,[]byte(unrelated),0600);err!=nil{t.Fatal(err)}
    for _,key:=range []string{first,second,second}{
        if err:=authorize(home,key);err!=nil{t.Fatal(err)}
    }
    b,err:=os.ReadFile(path)
    if err!=nil||string(b)!=unrelated+second+" bluegreen-managed-ci\n"{t.Fatalf("unexpected keys: %s (%v)",b,err)}
    info,err:=os.Stat(path)
    if err!=nil||info.Mode().Perm()!=0600{t.Fatal("unexpected key permissions")}
    if err:=authorize(home,independent);err==nil{t.Fatal("bypassed independent key restrictions")}
    after,_:=os.ReadFile(path)
    if !bytes.Equal(b,after){t.Fatal("independent key was modified")}
}

func TestAuthorizeRejectsSymlink(t *testing.T) {
	home := t.TempDir()
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(home, ".ssh", "authorized_keys")); err != nil {
		t.Fatal(err)
	}
	if err := authorize(home, testKey(t)); err == nil {
		t.Fatal("accepted symlink")
	}
	b, _ := os.ReadFile(target)
	if string(b) != "unchanged" {
		t.Fatal("modified symlink target")
	}
}

type edgeRunner struct {
	calls []string
	fail bool
}

func (r *edgeRunner) Run(_ context.Context, _ string, _ []string, name string, args ...string) error {
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	if r.fail {
		return errors.New("simulated Docker failure")
	}
	return nil
}

func (r *edgeRunner) Output(_ context.Context,dir string,_ []string,_ string,args ...string)(string,error){
    if value,err,handled:=testfixture.HostScopeOutput(dir,args);handled{return value,err}
    return "",errors.New("unexpected host scope query")
}

func TestPrepareProjectRequiresConfiguredHost(t *testing.T){
    ctx:=context.Background()
    home:=t.TempDir()
    runner:=&edgeRunner{}
    settings:=map[string]string{"CADDY_ACME_EMAIL":"admin@example.invalid","HTTP_PORT":"18080","HTTPS_PORT":"18443"}
    if _,err:=prepareProject(home,"first");err==nil{t.Fatal("project implicitly configured the host")}
    if len(runner.calls)!=0{t.Fatal("unexpected Docker operations")}
    project:=filepath.Join(home,".local","share","docker-blue-green","first")
    if _,err:=os.Stat(project);!errors.Is(err,os.ErrNotExist){t.Fatal("created project on an unconfigured host")}
    if err:=prepareHostEdge(ctx,home,settings,runner);err!=nil{t.Fatal(err)}
    calls:=len(runner.calls)
    if calls==0{t.Fatal("host configuration did not provision Edge")}
    root,err:=prepareProject(home,"first")
    if err!=nil{t.Fatal(err)}
    path:=filepath.Join(root,".env")
    original,err:=os.ReadFile(path)
    if err!=nil{t.Fatal(err)}
    if !strings.Contains(string(original),"CADDY_ACME_EMAIL=admin@example.invalid"){t.Fatal("shared settings missing")}
    extra:=append(append([]byte{},original...),[]byte("APP_MODE=production\n")...)
    if err:=os.WriteFile(path,extra,0600);err!=nil{t.Fatal(err)}
    if _,err:=prepareProject(home,"first");err!=nil{t.Fatal(err)}
    after,err:=os.ReadFile(path)
    if err!=nil||!bytes.Equal(after,extra){t.Fatal("existing project environment overwritten")}
    second,err:=prepareProject(home,"second")
    if err!=nil{t.Fatal(err)}
    other,err:=os.ReadFile(filepath.Join(second,".env"))
    if err!=nil{t.Fatal(err)}
    firstNetwork:=envValue(t,original,"DEPLOY_NETWORK")
    secondNetwork:=envValue(t,other,"DEPLOY_NETWORK")
    if firstNetwork==secondNetwork||!strings.HasSuffix(firstNetwork,"-ingress-first")||!strings.HasSuffix(secondNetwork,"-ingress-second"){
        t.Fatalf("projects must not share an ingress network: %s %s",firstNetwork,secondNetwork)
    }
    if strings.Replace(string(other),secondNetwork,firstNetwork,1)!=string(original){t.Fatal("second project did not reuse host settings")}
    if len(runner.calls)!=calls{t.Fatal("project registration reconciled Edge")}
    conflict:=strings.Replace(string(original),"HTTP_PORT=18080","HTTP_PORT=19080",1)
    if conflict==string(original){t.Fatal("test fixture did not contain HTTP port")}
    if err:=os.WriteFile(filepath.Join(second,".env"),[]byte(conflict),0600);err!=nil{t.Fatal(err)}
    if _,err:=prepareProject(home,"second");err==nil{t.Fatal("accepted conflicting project environment")}
    if err:=prepareHostEdge(ctx,home,map[string]string{"HTTP_PORT":"19080"},runner);err==nil{t.Fatal("accepted conflicting host settings")}
    if err:=os.WriteFile(filepath.Join(second,".env"),other,0600);err!=nil{t.Fatal(err)}
    if err:=prepareHostEdge(ctx,home,map[string]string{"CADDY_ACME_EMAIL":"new@example.invalid"},runner);err!=nil{t.Fatal(err)}
    changed,err:=os.ReadFile(path)
    if err!=nil||!strings.Contains(string(changed),"CADDY_ACME_EMAIL=new@example.invalid")||!strings.Contains(string(changed),"APP_MODE=production"){t.Fatal("project projection did not preserve application settings")}
    if _,err:=prepareProject(home,"first");err!=nil{t.Fatal(err)}
    for _,name:=range []string{"edge","bluegreen-openbao","../outside","","invalid/name"}{
        if _,err:=prepareProject(home,name);err==nil{t.Fatalf("accepted invalid project %q",name)}
    }
}

func TestRemovedServerCommandsRejected(t *testing.T){
    for _,args:=range [][]string{{"setup"},{"project"},{"edge"},{"authorize"},{"openbao","ingress"},{"openbao","bootstrap"}}{
        if err:=Run(context.Background(),args,strings.NewReader(""),&bytes.Buffer{});err==nil||(!strings.Contains(err.Error(),"unknown server command")&&!strings.Contains(err.Error(),"usage: bluegreen server openbao unseal")){t.Fatalf("obsolete server command was not rejected by the public dispatcher: %v (%v)",args,err)}
    }
}

func TestPrepareProjectRejectsSymlinkDirectory(t *testing.T) {
	home := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(home, ".local")); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareProject(home, "demo"); err == nil {
		t.Fatal("accepted redirected home directory")
	}
}

func TestPrepareHostEdgeRetry(t *testing.T){
    home:=t.TempDir()
    runner:=&edgeRunner{fail:true}
    settings:=map[string]string{"CADDY_ACME_EMAIL":"admin@example.invalid"}
    if err:=prepareHostEdge(context.Background(),home,settings,runner);err==nil{t.Fatal("host provisioning ignored Docker failure")}
    runner.fail=false
    if err:=prepareHostEdge(context.Background(),home,settings,runner);err!=nil{t.Fatal(err)}
    if _,err:=prepareProject(home,"demo");err!=nil{t.Fatal(err)}
}

func TestServerDesiredConfigurationAndPendingState(t *testing.T){
    applied:=serverSpec{User:"deploy",PublicKey:testKey(t),ACMEEmail:"admin@example.invalid",Hostname:"bao.example.invalid",RecoveryFile:"/root/recovery.json"}
    state:=serverState{Applied:&applied}
    path:=filepath.Join(t.TempDir(),"server.json")
    if err:=saveServerState(path,state);err!=nil{t.Fatal(err)}
    loaded,err:=loadServerState(path)
    if err!=nil||loaded.Applied==nil||*loaded.Applied!=applied{t.Fatalf("state round trip: %v",err)}
    next,err:=desiredServerSpec([]string{"--openbao-domain","new.example.invalid","--acme-email","new@example.invalid"},strings.NewReader(""),&bytes.Buffer{},loaded)
    if err!=nil||next.Hostname!="new.example.invalid"||next.ACMEEmail!="new@example.invalid"||next.PublicKey!=applied.PublicKey||next.User!=applied.User{t.Fatalf("desired state: %+v %v",next,err)}
    if _,err:=desiredServerSpec([]string{"--user","other"},strings.NewReader(""),&bytes.Buffer{},loaded);err==nil{t.Fatal("accepted implicit account migration")}
    if _,err:=desiredServerSpec([]string{"--external-openbao","https://external.example.invalid","--admin-token-file","/root/token"},strings.NewReader(""),&bytes.Buffer{},loaded);err==nil{t.Fatal("accepted implicit backend migration")}
    loaded.Pending=&next
    if err:=saveServerState(path,loaded);err!=nil{t.Fatal(err)}
    resumed,err:=loadServerState(path)
    if err!=nil||resumed.Pending==nil||*resumed.Pending!=next||*resumed.Applied!=applied{t.Fatal("pending transaction not persisted")}
}

func envValue(t *testing.T,env []byte,key string) string {
    t.Helper()
    for _,line:=range strings.Split(string(env),"\n") {
        if value,ok:=strings.CutPrefix(line,key+"=");ok{return value}
    }
    t.Fatalf("%s missing from project environment",key)
    return ""
}
