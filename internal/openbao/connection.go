package openbao

import (
    "bytes"
    "context"
    "encoding/base64"
    "encoding/json"
    "errors"
    "io"
    "net/http"
    "os"
    "path/filepath"
    "strings"
    "syscall"
)

const connectionPrefix="bg1."
const invitationTTL="15m"

type connectionCode struct {
    Project string `json:"p"`
    Address string `json:"a"`
    RoleID string `json:"r"`
    Token string `json:"t"`
}
func writerSecretIDPath(project string)string{
    return "auth/approle/role/bluegreen-"+project+"-writer/secret-id"
}
func issueInvitation(ctx context.Context,a *adminClient,project,address,roleID string)(string,error){
    path:=writerSecretIDPath(project)
    raw,status,err:=a.requestWithWrap(ctx,http.MethodPost,path,map[string]any{},invitationTTL)
    if err!=nil{return "",err}
    var response struct{Wrap struct{
        Token string `json:"token"`
        TTL int `json:"ttl"`
        CreationPath string `json:"creation_path"`
    } `json:"wrap_info"`}
    if status!=http.StatusOK||json.Unmarshal(raw,&response)!=nil||response.Wrap.Token==""||response.Wrap.CreationPath!=path||response.Wrap.TTL<=0||response.Wrap.TTL>900{
        return "",errors.New("OpenBao did not return a valid wrapped invitation")
    }
    payload,err:=json.Marshal(connectionCode{Project:project,Address:address,RoleID:roleID,Token:response.Wrap.Token})
    if err!=nil{return "",err}
    return connectionPrefix+base64.RawURLEncoding.EncodeToString(payload),nil
}
func parseConnection(code,project string)(connectionCode,error){
    var c connectionCode
    if !projectName.MatchString(project)||!strings.HasPrefix(code,connectionPrefix)||len(code)>8192{return c,errors.New("invalid server connection code")}
    raw,err:=base64.RawURLEncoding.DecodeString(strings.TrimPrefix(code,connectionPrefix))
    if err!=nil{return c,errors.New("invalid server connection code")}
    d:=json.NewDecoder(bytes.NewReader(raw));d.DisallowUnknownFields()
    if d.Decode(&c)!=nil||c.Project!=project||ValidateOrigin(c.Address)!=nil||!identityPattern.MatchString(c.RoleID)||c.Token==""||strings.ContainsAny(c.Token," \t\r\n"){
        return connectionCode{},errors.New("connection code does not match this project")
    }
    var extra any
    if d.Decode(&extra)!=io.EOF{return connectionCode{},errors.New("invalid server connection code")}
    c.Address=strings.TrimRight(c.Address,"/")
    return c,nil
}

// ConnectionBinding derives a stable public identifier from the writer role.
// The role ID and the mutable HTTPS address are never stored in Git.
func ConnectionBinding(code,project string)(string,error){
    c,err:=parseConnection(code,project)
    if err!=nil{return "",err}
    return BindingID(c.RoleID),nil
}

// Connect checks the native issuance path and consumes the code over trusted
// HTTPS. The per-client credential is never written to the repository.
func Connect(ctx context.Context,code,project,binding string)error{
    c,err:=parseConnection(code,project)
    if err!=nil{return err}
    if ValidateBinding(binding)!=nil||BindingID(c.RoleID)!=binding{return errors.New("connection code belongs to a different project enrollment")}
    client,err:=newWriterHTTP()
    if err!=nil{return err}
    w:=&Writer{http:client,base:c.Address,token:c.Token}
    defer client.CloseIdleConnections()
    exchange:=func(path string,dest any)error{
        req,err:=http.NewRequestWithContext(ctx,http.MethodPost,w.base+"/v1/sys/wrapping/"+path,strings.NewReader("{}"))
        if err!=nil{return errors.New("invalid connection request")}
        req.Header.Set("Content-Type","application/json")
        raw,status,err:=w.request(req)
        if err!=nil{return err}
        if status!=http.StatusOK||json.Unmarshal(raw,dest)!=nil{return errors.New("connection code is invalid, expired or already used")}
        return nil
    }
    var lookup struct{Data struct{CreationPath string `json:"creation_path"`; CreationTTL int `json:"creation_ttl"`} `json:"data"`}
    if err:=exchange("lookup",&lookup);err!=nil{return err}
    if lookup.Data.CreationPath!=writerSecretIDPath(project)||lookup.Data.CreationTTL<=0||lookup.Data.CreationTTL>900{return errors.New("connection code was not issued for this project")}
    var unwrapped struct{Data struct{SecretID string `json:"secret_id"`} `json:"data"`}
    if err:=exchange("unwrap",&unwrapped);err!=nil{return err}
    w.token=""
    if !identityPattern.MatchString(unwrapped.Data.SecretID){return errors.New("invalid unwrapped project identity")}
    credential:=WriterCredential{Project:project,Address:c.Address,RoleID:c.RoleID,SecretID:unwrapped.Data.SecretID}
    if err:=w.authenticate(ctx,credential);err!=nil{return err}
    if err:=w.Close();err!=nil{return err}
    return saveLocalCredential(credential)
}
func credentialPath(binding,project string,create bool)(string,error){
    if ValidateBinding(binding)!=nil||!projectName.MatchString(project){return "",errors.New("invalid project connection")}
    home,err:=os.UserHomeDir()
    if err!=nil||!filepath.IsAbs(home){return "",errors.New("a user home directory is required")}
    root:=home
    for i,part:=range []string{".config","bluegreen","connections"}{
        root=filepath.Join(root,part)
        if create{
            if err:=os.Mkdir(root,0700);err!=nil&&!errors.Is(err,os.ErrExist){return "",err}
        }
        info,err:=os.Lstat(root)
        if err!=nil{return "",errors.New("project is not connected; configure it with a server connection code")}
        st,ok:=info.Sys().(*syscall.Stat_t)
        if !info.IsDir()||!ok||int(st.Uid)!=os.Geteuid()||info.Mode().Perm()&0022!=0||(i>0&&info.Mode().Perm()!=0700){return "",errors.New("unsafe local connection directory")}
    }
    return filepath.Join(root,project+"-"+binding+".json"),nil
}
func saveLocalCredential(credential WriterCredential)error{
    if ValidateOrigin(credential.Address)!=nil||!identityPattern.MatchString(credential.RoleID)||!identityPattern.MatchString(credential.SecretID){return errors.New("invalid project credential")}
    path,err:=credentialPath(BindingID(credential.RoleID),credential.Project,true)
    if err!=nil{return err}
    if _,err:=os.Lstat(path);err==nil{
        if _,err:=readLocalCredential(path);err!=nil{return err}
    }else if !errors.Is(err,os.ErrNotExist){return err}
    raw,err:=json.Marshal(credential)
    if err!=nil{return err}
    file,err:=os.CreateTemp(filepath.Dir(path),".connection-")
    if err!=nil{return err}
    defer os.Remove(file.Name())
    defer file.Close()
    if _,err:=file.Write(raw);err!=nil{return err}
    if err:=file.Sync();err!=nil{return err}
    if err:=file.Close();err!=nil{return err}
    if err:=os.Rename(file.Name(),path);err!=nil{return errors.New("cannot save protected project connection")}
    return syncHostDir(filepath.Dir(path))
}
