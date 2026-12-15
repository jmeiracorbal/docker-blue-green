package openbao

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jmeiracorbal/docker-blue-green/templates"
)

// Host authorization retains only the account and protected administrator
// credential location, never the administrator credential itself.
type hostAuthorization struct{
    DeployUser string
    RecoveryFile string
    AdminTokenFile string
}
func authorizeHost(cfg HostConfig,a *adminClient,p hostAuthorization)error{
    if (p.RecoveryFile=="")== (p.AdminTokenFile==""){return errors.New("provide exactly one administrator credential file")}
    if p.RecoveryFile!=""{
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
    return nil
}
// ReconcileProjects checks the backend, its mounts and every already enrolled
// project's policies, identity, proxy and timer without issuing writer credentials.
func ReconcileProjects(ctx context.Context,account,recovery,token string)error{
    cfg,a,close,err:=openHostAdmin()
    if err!=nil{return err}
    defer close()
    p:=hostAuthorization{DeployUser:account,RecoveryFile:recovery,AdminTokenFile:token}
    if err:=authorizeHost(cfg,a,p);err!=nil{return err}
    health,err:=a.status(ctx)
    if err!=nil{return err}
    if !health.Initialized||health.Sealed{return errors.New("OpenBao must be initialized and unsealed")}
    if err:=a.ensureMounts(ctx);err!=nil{return err}
    dir:=filepath.Join(hostRoot,"projects")
    entries,err:=os.ReadDir(dir)
    if errors.Is(err,os.ErrNotExist){return nil}
    if err!=nil{return err}
    if err:=ensurePrivateDir(dir,0,0);err!=nil{return err}
    uid,gid,err:=deploymentIDs(account)
    if err!=nil{return err}
    for _,entry:=range entries{
        project:=strings.TrimSuffix(entry.Name(),".json")
        if entry.IsDir()||entry.Name()!=project+".json"||!projectName.MatchString(project){return errors.New("unexpected project enrollment entry")}
        raw,err:=readRootPrivate(filepath.Join(dir,entry.Name()),64<<10)
        if err!=nil{return err}
        var state projectEnrollmentState
        if err:=decodeEnrollment(raw,&state);err!=nil{return err}
        if err:=reconcileEnrollment(ctx,a,cfg,state,project,account,uid,gid);err!=nil{return fmt.Errorf("reconcile project %s: %w",project,err)}
    }
    return nil
}

func deploymentIDs(account string)(int,int,error){
    u,err:=user.Lookup(account)
    if err!=nil{return 0,0,errors.New("deployment account does not exist")}
    uid,err:=strconv.Atoi(u.Uid)
    if err!=nil||uid<1000||uid==65534{return 0,0,errors.New("invalid deployment account")}
    gid,err:=strconv.Atoi(u.Gid)
    if err!=nil{return 0,0,err}
    return uid,gid,nil
}
func ManagedCA()([]byte,error){return ensureHostTLS(managedRoot)}

type projectRole struct {
	Name string `json:"name"`
	RoleID string `json:"role_id"`
}
type readerRole struct {
    projectRole
    SecretID string `json:"secret_id"`
}
type projectEnrollmentState struct {
	Project string `json:"project"`
	DeployUser string `json:"deploy_user"`
	Origin string `json:"origin"`
	Reader readerRole `json:"reader"`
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
	return nil
}

// ensureReaderSecretID is exclusively used by the runtime proxy. Writer
// SecretIDs are generated by OpenBao only when issuing invitations.
func (a *adminClient) ensureReaderSecretID(ctx context.Context,role readerRole)error{
    if !identityPattern.MatchString(role.SecretID){return errors.New("invalid reader identity")}
    path:="auth/approle/role/"+role.Name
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

// InviteProject enrolls the runtime identity and issues a new wrapped writer
// SecretID. Repeating an invitation never replaces the reader identity.
func InviteProject(ctx context.Context,project,account,recovery,token,origin string)(string,error){
    if !projectName.MatchString(project)||project=="bluegreen-openbao"||project=="edge"{return "",errors.New("invalid project identifier")}
    cfg,a,close,err:=openHostAdmin()
    if err!=nil{return "",err}
    defer close()
    p:=hostAuthorization{DeployUser:account,RecoveryFile:recovery,AdminTokenFile:token}
    if ValidateOrigin(origin)!=nil||(cfg.Mode=="external"&&origin!=cfg.Origin){return "",errors.New("invalid enrolled server endpoint")}
    uid,gid,err:=deploymentIDs(account)
    if err!=nil{return "",err}
    if err:=authorizeHost(cfg,a,p);err!=nil{return "",err}
    health,err:=a.status(ctx)
    if err!=nil{return "",err}
    if !health.Initialized||health.Sealed{return "",errors.New("OpenBao must be initialized and unsealed")}
	// Enrollment state is private to the administrator and never part of a
	// release. Project credentials are published only after remote verification.
	enrollmentDir:=filepath.Join(hostRoot,"projects")
	if err:=ensurePrivateDir(enrollmentDir,0,0);err!=nil{return "",err}
	path:=filepath.Join(enrollmentDir,project+".json")
	state:=projectEnrollmentState{Project:project,DeployUser:p.DeployUser,Origin:cfg.Origin}
	if raw,err:=readRootPrivate(path,64<<10);err==nil {
		if err:=decodeEnrollment(raw,&state);err!=nil||state.Project!=project||state.DeployUser!=p.DeployUser||state.Origin!=cfg.Origin {
			return "",errors.New("existing project enrollment differs")
		}
	}else if !errors.Is(err,os.ErrNotExist){return "",err}else{
		for _,role:=range []*projectRole{&state.Reader.projectRole,&state.Writer}{
			suffix:="reader"
			if role==&state.Writer{suffix="writer"}
			role.Name="bluegreen-"+project+"-"+suffix
			for _,api:=range []string{"sys/policies/acl/","auth/approle/role/"}{
				_,status,err:=a.request(ctx,http.MethodGet,api+role.Name,nil)
				if err!=nil{return "",err}
				if status!=http.StatusNotFound{return "",fmt.Errorf("cannot adopt existing or inaccessible OpenBao identity %s (HTTP %d)",role.Name,status)}
			}
			role.RoleID,err=randomIdentity()
			if err!=nil{return "",err}
		}
        state.Reader.SecretID,err=randomIdentity()
        if err!=nil{return "",err}
		raw,err:=json.MarshalIndent(state,"","  ")
		if err!=nil{return "",err}
		if err:=writeHostFile(path,append(raw,'\n'),0600,0,0);err!=nil{return "",err}
	}
    if err:=reconcileEnrollment(ctx,a,cfg,state,project,account,uid,gid);err!=nil{return "",err}
    return issueInvitation(ctx,a,project,origin,state.Writer.RoleID)
}

func reconcileEnrollment(ctx context.Context,a *adminClient,cfg HostConfig,state projectEnrollmentState,project,account string,uid,gid int)error{
    if state.Project!=project||state.DeployUser!=account||state.Origin!=cfg.Origin{return errors.New("existing project enrollment differs")}
    for i,role:=range []projectRole{state.Reader.projectRole,state.Writer}{
        suffix:="reader"
        if i==1{suffix="writer"}
        if role.Name!="bluegreen-"+project+"-"+suffix||!identityPattern.MatchString(role.RoleID){return errors.New("invalid saved OpenBao enrollment identity")}
        if err:=a.ensurePolicy(ctx,role.Name,rolePolicy(project,i==1));err!=nil{return err}
        if err:=a.ensureRole(ctx,role);err!=nil{return err}
    }
    if err:=a.ensureReaderSecretID(ctx,state.Reader);err!=nil{return err}
    return provisionProxy(ctx,cfg,state,uid,gid)
}

func publishProjectIdentities(cfg HostConfig,state projectEnrollmentState,gid int)error {
	// The root-owned enrollment record remains authoritative and makes
	// interrupted provisioning repeatable without minting new credentials.
	// The proxy uses its project identity; the writer is authorized separately.
	if err:=ensureRootParent("/etc/bluegreen");err!=nil{return err}
	parent:="/etc/bluegreen/openbao"
	if err := ensureHostDir(parent, 0755, 0, 0); err != nil {
		return err
	}
	dir := filepath.Join(parent, state.Project)
	if err := ensureHostDir(dir, 0750, 0, gid); err != nil {
		return err
	}
	// writeHostFile verifies owner, group, permissions and bytes and refuses
	// to silently replace any existing identity.
	for _,f:=range []struct{name,value string}{
		{"role_id",state.Reader.RoleID},{"secret_id",state.Reader.SecretID},
		{"binding",BindingID(state.Writer.RoleID)},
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

// Reject an enrollment document containing obsolete writer credentials;
// this unreleased format has no compatibility or migration path.
func decodeEnrollment(raw []byte,state *projectEnrollmentState)error{
    decoder:=json.NewDecoder(bytes.NewReader(raw))
    decoder.DisallowUnknownFields()
    if err:=decoder.Decode(state);err!=nil{return errors.New("invalid project enrollment")}
    var extra any
    if decoder.Decode(&extra)!=io.EOF{return errors.New("invalid trailing enrollment data")}
    return nil
}
