package openbao

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Admin operations are deliberately separate from release execution. A
// credential is supplied by the administrator for each authorized operation;
// the engine never persists a management token in its own directories.
type adminClient struct {
	base string
	http *http.Client
	token string
}

func openHostAdmin() (HostConfig, *adminClient, func(), error) {
	var cfg HostConfig
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return cfg, nil, nil, errors.New("OpenBao administration requires Linux and root")
	}
	if err := ensureRootParent(filepath.Dir(hostRoot)); err != nil { return cfg,nil,nil,err }
	if err := ensurePrivateDir(hostRoot,0,0); err != nil { return cfg,nil,nil,err }
	lock, err := os.OpenFile(filepath.Join(hostRoot,"lock"),os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW,0600)
	if err != nil { return cfg,nil,nil,err }
	if err := syscall.Flock(int(lock.Fd()),syscall.LOCK_EX); err != nil { lock.Close(); return cfg,nil,nil,err }
	unlock := func() { syscall.Flock(int(lock.Fd()),syscall.LOCK_UN); lock.Close() }
	raw, err := readRootPrivate(filepath.Join(hostRoot,"host.json"), 4096)
	if err != nil { unlock(); return cfg,nil,nil,err }
	if err := json.Unmarshal(raw,&cfg); err != nil { unlock(); return cfg,nil,nil,errors.New("invalid OpenBao host configuration") }
	if cfg.Mode != "managed" && cfg.Mode != "external" { unlock(); return cfg,nil,nil,errors.New("invalid OpenBao host mode") }
	external := cfg.Origin
	if cfg.Mode == "managed" { external = "" }
	expected, err := hostSelection(external,cfg.PublicHost,cfg.Network)
	if err != nil || expected != cfg { unlock(); return cfg,nil,nil,errors.New("invalid OpenBao host identity") }
	var roots *x509.CertPool
	if cfg.Mode == "managed" {
		ca, err := ensureHostTLS(managedRoot)
		if err != nil { unlock(); return cfg,nil,nil,err }
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM(ca) { unlock(); return cfg,nil,nil,errors.New("invalid managed OpenBao CA") }
	}
	client := &adminClient{base:cfg.Origin,http:&http.Client{
		Transport:&http.Transport{TLSClientConfig:&tls.Config{RootCAs:roots,MinVersion:tls.VersionTLS12}},
		Timeout:30*time.Second,
		CheckRedirect:func(*http.Request,[]*http.Request)error{return errors.New("OpenBao redirects are forbidden")},
	}}
	return cfg,client,func(){client.http.CloseIdleConnections();unlock()},nil
}

func (a *adminClient) request(ctx context.Context, method,path string, body any) ([]byte,int,error) {
    return a.requestWithWrap(ctx,method,path,body,"")
}
func (a *adminClient) requestWithWrap(ctx context.Context,method,path string,body any,ttl string)([]byte,int,error){
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil { return nil,0,errors.New("cannot encode OpenBao administration request") }
		reader = bytes.NewReader(b)
	}
	req,err := http.NewRequestWithContext(ctx,method,a.base+"/v1/"+path,reader)
	if err != nil { return nil,0,errors.New("invalid OpenBao administration request") }
	req.Header.Set("X-Vault-Request","true")
	if ttl!=""{req.Header.Set("X-Vault-Wrap-TTL",ttl)}
	if body != nil { req.Header.Set("Content-Type","application/json") }
	if a.token != "" { req.Header.Set("X-Vault-Token",a.token) }
	res,err:=a.http.Do(req)
	if err != nil { return nil,0,errors.New("OpenBao administration HTTPS request failed") }
	defer res.Body.Close()
	raw,err:=io.ReadAll(io.LimitReader(res.Body,(2<<20)+1))
	if err != nil || len(raw)>2<<20 { return nil,0,errors.New("invalid OpenBao administration response size") }
	return raw,res.StatusCode,nil
}

func (a *adminClient) get(ctx context.Context,path string,dest any) (bool,error) {
	raw,status,err:=a.request(ctx,http.MethodGet,path,nil)
	if err != nil { return false,err }
	if status == http.StatusNotFound { return false,nil }
	if status != http.StatusOK { return false,fmt.Errorf("OpenBao read %s failed (HTTP %d)",path,status) }
	if err:=json.Unmarshal(raw,dest);err!=nil { return false,fmt.Errorf("invalid OpenBao response for %s",path) }
	return true,nil
}

func (a *adminClient) put(ctx context.Context,path string,body any,dest any) error {
	raw,status,err:=a.request(ctx,http.MethodPost,path,body)
	if err!=nil{return err}
	if status!=http.StatusOK && status!=http.StatusNoContent {
		// Never include OpenBao error bodies: they can contain credentials.
		return fmt.Errorf("OpenBao write %s failed (HTTP %d)",path,status)
	}
	if dest!=nil { if err:=json.Unmarshal(raw,dest);err!=nil{return fmt.Errorf("invalid OpenBao response for %s",path)} }
	return nil
}

func (a *adminClient) status(ctx context.Context) (HostHealth,error) {
	wait,cancel:=context.WithTimeout(ctx,60*time.Second)
	defer cancel()
	var raw []byte
	var status int
	for {
		var err error
		raw,status,err=a.request(wait,http.MethodGet,"sys/health",nil)
		if err!=nil{return HostHealth{},err}
		if status!=http.StatusTooManyRequests{break}
		select{case <-wait.Done():return HostHealth{},errors.New("OpenBao did not elect an active leader");case <-time.After(time.Second):}
	}
	if status!=200 && status!=501 && status!=503 {return HostHealth{},fmt.Errorf("unexpected OpenBao health status: HTTP %d",status)}
	var p struct{Initialized *bool `json:"initialized"`; Sealed *bool `json:"sealed"`}
	if err:=json.Unmarshal(raw,&p);err!=nil||p.Initialized==nil||p.Sealed==nil{return HostHealth{},errors.New("invalid OpenBao health response")}
	return HostHealth{Initialized:*p.Initialized,Sealed:*p.Sealed},nil
}

func readRootPrivate(path string,limit int64)([]byte,error) {
	if !filepath.IsAbs(path) {return nil,errors.New("administrator credential path must be absolute")}
	f,err:=os.OpenFile(path,os.O_RDONLY|syscall.O_NOFOLLOW,0)
	if err!=nil{return nil,err}
	defer f.Close()
	info,err:=f.Stat()
	if err!=nil{return nil,err}
	stat,ok:=info.Sys().(*syscall.Stat_t)
	if !ok||!info.Mode().IsRegular()||info.Mode().Perm()!=0600||stat.Uid!=0||info.Size()>limit {
		return nil,errors.New("administrator credential must be a root-owned regular file with mode 0600")
	}
	raw,err:=io.ReadAll(io.LimitReader(f,limit+1))
	if err!=nil||int64(len(raw))>limit{return nil,errors.New("cannot read administrator credential")}
	return raw,nil
}

func recoveryPath(path string) error {
	if !filepath.IsAbs(path)||filepath.Clean(path)!=path{return errors.New("recovery file must be a clean absolute path")}
	parent:=filepath.Dir(path)
	real,err:=filepath.EvalSymlinks(parent)
	if err!=nil||real!=parent{return errors.New("recovery file directory must not contain symlinks")}
	if parent=="/etc/bluegreen"||strings.HasPrefix(parent,"/etc/bluegreen/")||parent=="/var/lib/bluegreen"||strings.HasPrefix(parent,"/var/lib/bluegreen/") {
		return errors.New("recovery material must remain outside Blue-Green managed directories")
	}
	info,err:=os.Stat(parent)
	if err!=nil{return err}
	stat,ok:=info.Sys().(*syscall.Stat_t)
	if !ok||!info.IsDir()||stat.Uid!=0||info.Mode().Perm()!=0700{return errors.New("recovery directory must be root-owned with mode 0700")}
	return nil
}

type recoveryBundle struct {
	Keys []string `json:"keys_base64"`
	RootToken string `json:"root_token"`
}

func validateRecovery(b recoveryBundle) error {
	if len(b.Keys)!=5||strings.TrimSpace(b.RootToken)==""||strings.ContainsAny(b.RootToken," \r\n\t"){return errors.New("invalid OpenBao recovery material")}
	seen:=map[string]bool{}
	for _,key:=range b.Keys {
		if len(key)<16||strings.ContainsAny(key," \t\r\n")||seen[key]{return errors.New("invalid OpenBao recovery shares")}
		seen[key]=true
	}
	return nil
}

func readRecovery(path string)(recoveryBundle,error) {
	var b recoveryBundle
	if err:=recoveryPath(path);err!=nil{return b,err}
	raw,err:=readRootPrivate(path,64<<10)
	if err!=nil{return b,err}
	if err:=json.Unmarshal(raw,&b);err!=nil{return b,errors.New("invalid recovery document")}
	return b,validateRecovery(b)
}

// InitializeManaged creates the Shamir shares exactly once. The administrator
// explicitly designates a protected recovery destination before initialization.
// No root token or share is printed, passed in argv, or stored in engine state.
func InitializeManaged(ctx context.Context,path string)error {
	if err:=recoveryPath(path);err!=nil{return err}
	cfg,a,close,err:=openHostAdmin()
	if err!=nil{return err}
	defer close()
	if cfg.Mode!="managed"{return errors.New("external OpenBao initialization is not managed by Blue-Green")}
	health,err:=a.status(ctx)
	if err!=nil{return err}
	if health.Initialized{return errors.New("OpenBao is already initialized; use the existing recovery material")}
	f,err:=os.OpenFile(path,os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW,0600)
	if err!=nil{return fmt.Errorf("cannot reserve recovery file: %w",err)}
	defer f.Close()
	if err:=f.Sync();err!=nil{return err}
	if err:=syncHostDir(filepath.Dir(path));err!=nil{return err}
	var b recoveryBundle
	if err:=a.put(ctx,"sys/init",map[string]int{"secret_shares":5,"secret_threshold":3},&b);err!=nil {
		return fmt.Errorf("initialization outcome must be inspected; reserved recovery file was retained: %w",err)
	}
	if err:=validateRecovery(b);err!=nil{return err}
	raw,err:=json.MarshalIndent(b,"","  ")
	if err!=nil{return err}
	if _,err:=f.Write(append(raw,'\n'));err!=nil{return errors.New("critical: could not persist recovery material; do not reinitialize or destroy OpenBao")}
	if err:=f.Sync();err!=nil{return errors.New("critical: recovery file sync failed; do not reinitialize or destroy OpenBao")}
	if err:=f.Close();err!=nil{return err}
	return unseal(ctx,a,b)
}

// UnsealManaged is an explicit operator action, also required after a host
// restart. A sealed instance never triggers an automatic reset or new init.
func UnsealManaged(ctx context.Context,path string)error {
	b,err:=readRecovery(path)
	if err!=nil{return err}
	cfg,a,close,err:=openHostAdmin()
	if err!=nil{return err}
	defer close()
	if cfg.Mode!="managed"{return errors.New("external OpenBao unseal is not managed by Blue-Green")}
	return unseal(ctx,a,b)
}

func unseal(ctx context.Context,a *adminClient,b recoveryBundle)error {
	health,err:=a.status(ctx)
	if err!=nil{return err}
	if !health.Initialized{return errors.New("OpenBao is not initialized")}
	if !health.Sealed{return nil}
	for _,key:=range b.Keys[:3] {
		var result struct{Sealed *bool `json:"sealed"`}
		if err:=a.put(ctx,"sys/unseal",map[string]string{"key":key},&result);err!=nil{return err}
		if result.Sealed==nil{return errors.New("invalid OpenBao unseal response")}
		if !*result.Sealed{return nil}
	}
	return errors.New("OpenBao remains sealed; verify recovery shares")
}
