package openbao

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/jmeiracorbal/docker-blue-green/templates"
)

// ProjectEnrollment specifies the administrator's authorization. Exactly one
// credential source is required; neither is retained by the engine.
type ProjectEnrollment struct {
	Project string
	DeployUser string
	RecoveryFile string
	AdminTokenFile string
	WriterFile string
}

type projectRole struct {
	Name string `json:"name"`
	RoleID string `json:"role_id"`
	SecretID string `json:"secret_id"`
}
type projectEnrollmentState struct {
	Project string `json:"project"`
	DeployUser string `json:"deploy_user"`
	Origin string `json:"origin"`
	Reader projectRole `json:"reader"`
	Writer projectRole `json:"writer"`
}

func rolePolicy(project string,writer bool)string {
	if writer {return fmt.Sprintf(templates.MustString("openbao/writer-policy.hcl.tmpl"),project)}
	return fmt.Sprintf(templates.MustString("openbao/reader-policy.hcl.tmpl"),project,project,project)
}

func randomIdentity()(string,error) {
	var b [32]byte
	if _,err:=rand.Read(b[:]);err!=nil{return "",err}
	return hex.EncodeToString(b[:]),nil
}

func (a *adminClient) ensureMounts(ctx context.Context)error {
	var mounts struct{Data map[string]struct {
		Type string `json:"type"`
		Options map[string]string `json:"options"`
	} `json:"data"`}
	ok,err:=a.get(ctx,"sys/mounts",&mounts)
	if err!=nil{return err}
	if !ok||mounts.Data==nil{return errors.New("OpenBao mount inventory unavailable")}
	if m,ok:=mounts.Data["kv/"];ok {
		if m.Type!="kv"||m.Options["version"]!="2"{return errors.New("OpenBao kv mount must be KV v2")}
	}else if err:=a.put(ctx,"sys/mounts/kv",map[string]any{"type":"kv","options":map[string]string{"version":"2"}},nil);err!=nil{return err}
	var auth struct{Data map[string]struct{Type string `json:"type"`} `json:"data"`}
	ok,err=a.get(ctx,"sys/auth",&auth)
	if err!=nil{return err}
	if !ok||auth.Data==nil{return errors.New("OpenBao authentication inventory unavailable")}
	if m,ok:=auth.Data["approle/"];ok {
		if m.Type!="approle"{return errors.New("OpenBao approle mount has the wrong type")}
	}else if err:=a.put(ctx,"sys/auth/approle",map[string]string{"type":"approle"},nil);err!=nil{return err}
	return nil
}

func (a *adminClient) ensurePolicy(ctx context.Context,name,policy string)error {
	var result struct{Data struct{Policy string `json:"policy"`} `json:"data"`}
	path:="sys/policies/acl/"+name
	exists,err:=a.get(ctx,path,&result)
	if err!=nil{return err}
	if exists {
		if strings.TrimSpace(result.Data.Policy)!=strings.TrimSpace(policy){return errors.New("existing OpenBao project policy differs: "+name)}
		return nil
	}
	return a.put(ctx,path,map[string]string{"policy":policy},nil)
}

func (a *adminClient) ensureRole(ctx context.Context,role projectRole)error {
	path:="auth/approle/role/"+role.Name
	var result struct{Data struct {
		BindSecretID bool `json:"bind_secret_id"`
		SecretIDNumUses int `json:"secret_id_num_uses"`
		SecretIDTTL int `json:"secret_id_ttl"`
		TokenPolicies []string `json:"token_policies"`
		TokenNoDefaultPolicy bool `json:"token_no_default_policy"`
		TokenTTL int `json:"token_ttl"`
		TokenMaxTTL int `json:"token_max_ttl"`
	} `json:"data"`}
	exists,err:=a.get(ctx,path,&result)
	if err!=nil{return err}
	if !exists {
		if err:=a.put(ctx,path,map[string]any{
			"bind_secret_id":true,"secret_id_num_uses":0,"secret_id_ttl":0,
			"token_policies":[]string{role.Name},"token_no_default_policy":true,
			"token_ttl":900,"token_max_ttl":3600,"token_type":"service",
		},nil);err!=nil{return err}
		if err:=a.put(ctx,path+"/role-id",map[string]string{"role_id":role.RoleID},nil);err!=nil{return err}
	}else {
		d:=result.Data
		if !d.BindSecretID||d.SecretIDNumUses!=0||d.SecretIDTTL!=0||!d.TokenNoDefaultPolicy||d.TokenTTL!=900||d.TokenMaxTTL!=3600||len(d.TokenPolicies)!=1||d.TokenPolicies[0]!=role.Name {
			return errors.New("existing OpenBao project role differs: "+role.Name)
		}
	}
	var identity struct{Data struct{RoleID string `json:"role_id"`} `json:"data"`}
	found,err:=a.get(ctx,path+"/role-id",&identity)
	if err!=nil{return err}
	if !found||identity.Data.RoleID!=role.RoleID{return errors.New("OpenBao role identity differs; explicit recovery required")}
	// Lookup permits retries without generating a new secret ID. The
	// generated identity is retained in the enrollment record before writes.
	_,status,err:=a.request(ctx,http.MethodPost,path+"/secret-id/lookup",map[string]string{"secret_id":role.SecretID})
	if err!=nil{return err}
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusNoContent:
		return a.put(ctx,path+"/custom-secret-id",map[string]string{"secret_id":role.SecretID},nil)
	default:
		return fmt.Errorf("OpenBao secret ID lookup failed (HTTP %d)",status)
	}
}

// EnrollProject creates or verifies a project-specific reader and writer
// identity. Both use the same host-selected OpenBao and a single KV mount.
// Administrative access is required only here, never by deploy/reconcile.
func EnrollProject(ctx context.Context,p ProjectEnrollment)error {
	if !projectName.MatchString(p.Project)||p.Project=="bluegreen-openbao"{return errors.New("invalid project identifier")}
	if err:=recoveryPath(p.WriterFile);err!=nil{return fmt.Errorf("writer credential destination: %w",err)}
	if (p.RecoveryFile=="")== (p.AdminTokenFile==""){return errors.New("provide exactly one administrator credential file")}
	account,err:=user.Lookup(p.DeployUser)
	if err!=nil{return errors.New("deployment account does not exist")}
	uid,err:=strconv.Atoi(account.Uid)
	if err!=nil||uid<1000||uid==65534{return errors.New("invalid deployment account")}
	gid,err:=strconv.Atoi(account.Gid)
	if err!=nil{return err}
	cfg,a,close,err:=openHostAdmin()
	if err!=nil{return err}
	defer close()
	if p.RecoveryFile!="" {
		if cfg.Mode!="managed"{return errors.New("recovery bundle can only authorize managed OpenBao")}
		b,err:=readRecovery(p.RecoveryFile)
		if err!=nil{return err}
		a.token=b.RootToken
	}else{
		raw,err:=readRootPrivate(p.AdminTokenFile,16<<10)
		if err!=nil{return err}
		a.token=strings.TrimSpace(string(raw))
		if a.token==""||strings.ContainsAny(a.token," \t\r\n"){return errors.New("invalid administrator token")}
	}
	defer func(){a.token=""}()
	health,err:=a.status(ctx)
	if err!=nil{return err}
	if !health.Initialized||health.Sealed{return errors.New("OpenBao must be initialized and unsealed")}
	if err:=a.ensureMounts(ctx);err!=nil{return err}

	// Enrollment state is private to the administrator and never part of a
	// release. Project credentials are published only after remote verification.
	enrollmentDir:=filepath.Join(hostRoot,"projects")
	if err:=ensurePrivateDir(enrollmentDir,0,0);err!=nil{return err}
	path:=filepath.Join(enrollmentDir,p.Project+".json")
	state:=projectEnrollmentState{Project:p.Project,DeployUser:p.DeployUser,Origin:cfg.Origin}
	if raw,err:=readRootPrivate(path,64<<10);err==nil {
		if err:=json.Unmarshal(raw,&state);err!=nil||state.Project!=p.Project||state.DeployUser!=p.DeployUser||state.Origin!=cfg.Origin {
			return errors.New("existing project enrollment differs")
		}
	}else if !errors.Is(err,os.ErrNotExist){return err}else{
		for _,role:=range []*projectRole{&state.Reader,&state.Writer}{
			suffix:="reader"
			if role==&state.Writer{suffix="writer"}
			role.Name="bluegreen-"+p.Project+"-"+suffix
			for _,api:=range []string{"sys/policies/acl/","auth/approle/role/"}{
				_,status,err:=a.request(ctx,http.MethodGet,api+role.Name,nil)
				if err!=nil{return err}
				if status!=http.StatusNotFound{return fmt.Errorf("cannot adopt existing or inaccessible OpenBao identity %s (HTTP %d)",role.Name,status)}
			}
			role.RoleID,err=randomIdentity()
			if err!=nil{return err}
			role.SecretID,err=randomIdentity()
			if err!=nil{return err}
		}
		raw,err:=json.MarshalIndent(state,"","  ")
		if err!=nil{return err}
		if err:=writeHostFile(path,append(raw,'\n'),0600,0,0);err!=nil{return err}
	}
	for i,role:=range []projectRole{state.Reader,state.Writer}{
		suffix:="reader"
		if i==1{suffix="writer"}
		if role.Name!="bluegreen-"+p.Project+"-"+suffix||!identityPattern.MatchString(role.RoleID)||!identityPattern.MatchString(role.SecretID){return errors.New("invalid saved OpenBao enrollment identity")}
		if err:=a.ensurePolicy(ctx,role.Name,rolePolicy(p.Project,i==1));err!=nil{return err}
		if err:=a.ensureRole(ctx,role);err!=nil{return err}
	}
	if err:=publishProjectIdentities(cfg,state,gid);err!=nil{return err}
	dir:=filepath.Join("/etc/bluegreen/openbao",p.Project)
	if err:=ProvisionProxy(ProxyProvision{Project:p.Project,ServerURL:cfg.Origin,DeployUser:p.DeployUser,RoleIDFile:filepath.Join(dir,"role_id"),SecretIDFile:filepath.Join(dir,"secret_id")});err!=nil{return err}
	credential:=WriterCredential{Project:p.Project,Address:cfg.ClientOrigin(),RoleID:state.Writer.RoleID,SecretID:state.Writer.SecretID}
	raw,err:=json.MarshalIndent(credential,"","  ")
	if err!=nil{return err}
	return writeHostFile(p.WriterFile,append(raw,'\n'),0600,0,0)
}

func publishProjectIdentities(cfg HostConfig,state projectEnrollmentState,gid int)error {
	// The root-owned enrollment record remains authoritative and makes
	// interrupted provisioning repeatable without minting new credentials.
	// The proxy uses its project identity; the writer is authorized separately.
	if err:=ensureRootParent("/etc/bluegreen");err!=nil{return err}
	parent:="/etc/bluegreen/openbao"
	if err:=os.Mkdir(parent,0755);err!=nil&&!errors.Is(err,os.ErrExist){return err}
	info,err:=os.Lstat(parent)
	if err!=nil{return err}
	if !info.IsDir()||info.Mode().Perm()&0022!=0||info.Sys().(*syscall.Stat_t).Uid!=0{return errors.New("unsafe project identity parent")}
	dir:=filepath.Join(parent,state.Project)
	if err:=os.Mkdir(dir,0750);err==nil {
		if err:=os.Chown(dir,0,gid);err!=nil{return err}
	}else if !errors.Is(err,os.ErrExist){return err}
	info,err=os.Lstat(dir)
	if err!=nil{return err}
	stat,ok:=info.Sys().(*syscall.Stat_t)
	if !ok||!info.IsDir()||info.Mode().Perm()!=0750||stat.Uid!=0||int(stat.Gid)!=gid{return errors.New("unsafe project identity directory")}
	// writeHostFile verifies owner, group, permissions and bytes and refuses
	// to silently replace any existing identity.
	for _,f:=range []struct{name,value string}{
		{"role_id",state.Reader.RoleID},{"secret_id",state.Reader.SecretID},
		{"origin",cfg.Origin},{"client_origin",cfg.ClientOrigin()},
	}{
		if err:=writeHostFile(filepath.Join(dir,f.name),[]byte(f.value),0640,0,gid);err!=nil{return err}
	}
	if cfg.Mode=="managed" {
		ca,err:=ensureHostTLS(managedRoot)
		if err!=nil{return err}
		if err:=writeHostFile(filepath.Join(dir,"ca.pem"),ca,0640,0,gid);err!=nil{return err}
	}
	return nil
}
