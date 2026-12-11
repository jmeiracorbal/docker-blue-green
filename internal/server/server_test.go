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

func TestAuthorizePreservesExistingKeysAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	first, second := testKey(t), testKey(t)
	if err := authorize(home, first); err != nil {
		t.Fatal(err)
	}
	if err := authorize(home, second); err != nil {
		t.Fatal(err)
	}
	if err := authorize(home, first); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".ssh", "authorized_keys")
	b, err := os.ReadFile(path)
	if err != nil || string(b) != first+"\n"+second+"\n" {
		t.Fatalf("unexpected keys: %s (%v)", b, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("unexpected key permissions: %v", err)
	}
	restricted := "restrict,command=\"true\" " + first + "\n"
	if err := os.WriteFile(path, []byte(restricted), 0600); err != nil {
		t.Fatal(err)
	}
	if err := authorize(home, first); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	if string(b) != restricted {
		t.Fatal("an existing restricted key was bypassed")
	}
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
    if err!=nil||!bytes.Equal(other,original){t.Fatal("second project did not reuse host settings")}
    if len(runner.calls)!=calls{t.Fatal("project registration reconciled Edge")}
    conflict:=strings.Replace(string(original),"HTTP_PORT=18080","HTTP_PORT=19080",1)
    if conflict==string(original){t.Fatal("test fixture did not contain HTTP port")}
    if err:=os.WriteFile(filepath.Join(second,".env"),[]byte(conflict),0600);err!=nil{t.Fatal(err)}
    if _,err:=prepareProject(home,"second");err==nil{t.Fatal("accepted conflicting project environment")}
    if err:=prepareHostEdge(ctx,home,map[string]string{"HTTP_PORT":"19080"},runner);err==nil{t.Fatal("accepted conflicting host settings")}
    for _,name:=range []string{"edge","bluegreen-openbao","../outside","","invalid/name"}{
        if _,err:=prepareProject(home,name);err==nil{t.Fatalf("accepted invalid project %q",name)}
    }
}

func TestRemovedServerCommandsRejected(t *testing.T){
    for _,args:=range [][]string{{"setup"},{"project"},{"edge"},{"authorize"},{"openbao","ingress"},{"openbao","bootstrap"}}{
        if err:=Run(context.Background(),args,&bytes.Buffer{});err==nil||(!strings.Contains(err.Error(),"unknown server command")&&!strings.Contains(err.Error(),"usage: bluegreen server openbao unseal")){t.Fatalf("obsolete server command was not rejected by the public dispatcher: %v (%v)",args,err)}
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
