package server

import (
    "bytes"
    "encoding/json"
    "errors"
    "fmt"
    "io"
    "net"
    "os"
    "path/filepath"
    "syscall"

    "github.com/jmeiracorbal/docker-blue-green/internal/edge"
)

const serverStatePath="/etc/bluegreen/server.json"

// serverSpec is the sole administrative source of desired configuration.
// It contains public data and protected credential locations, never tokens.
type serverSpec struct {
    User string `json:"deployment_user"`
    PublicKey string `json:"ci_public_key"`
    ACMEEmail string `json:"acme_email"`
    HTTPPort string `json:"edge_http_port,omitempty"`
    HTTPSPort string `json:"edge_https_port,omitempty"`
    Hostname string `json:"openbao_hostname,omitempty"`
    External string `json:"external_openbao,omitempty"`
    RecoveryFile string `json:"recovery_file,omitempty"`
    AdminTokenFile string `json:"admin_token_file,omitempty"`
}

// edgePorts returns the host ports of the Edge, with the defaults a server
// uses unless an isolated environment asks otherwise.
func (s serverSpec) edgePorts()(string,string){
    http,https:=s.HTTPPort,s.HTTPSPort
    if http==""{http=edge.DefaultHTTPPort}
    if https==""{https=edge.DefaultHTTPSPort}
    return http,https
}

func (s serverSpec) origin()string{
    if s.Hostname!=""{
        // The public origin carries the port only when the Edge does not
        // publish the standard HTTPS port.
        if _,https:=s.edgePorts();https!=edge.DefaultHTTPSPort{return "https://"+net.JoinHostPort(s.Hostname,https)}
        return "https://"+s.Hostname
    }
    return s.External
}

// Pending is a durable transaction marker, not a second configuration path.
// Enrollment is blocked until every component converges and Applied commits.
type serverState struct{
    Applied *serverSpec `json:"applied,omitempty"`
    Pending *serverSpec `json:"pending,omitempty"`
}

func lockServer()(func(),error){
    if os.Geteuid()!=0{return nil,errors.New("server administration requires root")}
    dir:=filepath.Dir(serverStatePath)
    if err:=os.Mkdir(dir,0755);err==nil{
        if err:=os.Chmod(dir,0755);err!=nil{return nil,err}
    }else if !errors.Is(err,os.ErrExist){return nil,err}
    info,err:=os.Lstat(dir)
    if err!=nil{return nil,err}
    st,ok:=info.Sys().(*syscall.Stat_t)
    if !ok||!info.IsDir()||info.Mode().Perm()!=0755||st.Uid!=0||st.Gid!=0{return nil,errors.New("unsafe server configuration directory")}
    file,err:=os.OpenFile(filepath.Join(dir,"server.lock"),os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW,0600)
    if err!=nil{return nil,err}
    info,err=file.Stat()
    if err!=nil{file.Close();return nil,err}
    st,ok=info.Sys().(*syscall.Stat_t)
    if !ok||!info.Mode().IsRegular()||info.Mode().Perm()!=0600||st.Uid!=0||st.Gid!=0{file.Close();return nil,errors.New("unsafe server configuration lock")}
    if err:=syscall.Flock(int(file.Fd()),syscall.LOCK_EX);err!=nil{file.Close();return nil,err}
    return func(){_ = syscall.Flock(int(file.Fd()),syscall.LOCK_UN);_ = file.Close()},nil
}

func loadServerState(path string)(serverState,error){
    var state serverState
    file,err:=os.OpenFile(path,os.O_RDONLY|syscall.O_NOFOLLOW,0)
    if errors.Is(err,os.ErrNotExist){return state,nil}
    if err!=nil{return state,err}
    defer file.Close()
    info,err:=file.Stat()
    if err!=nil{return state,err}
    st,ok:=info.Sys().(*syscall.Stat_t)
    if !ok||!info.Mode().IsRegular()||info.Mode().Perm()!=0600||int(st.Uid)!=os.Geteuid()||int(st.Gid)!=os.Getegid()||info.Size()>64<<10{return state,errors.New("unsafe server configuration")}
    raw,err:=io.ReadAll(io.LimitReader(file,(64<<10)+1))
    if err!=nil{return state,err}
    if len(raw)>64<<10{return state,errors.New("server configuration is too large")}
    decoder:=json.NewDecoder(bytes.NewReader(raw))
    decoder.DisallowUnknownFields()
    if err:=decoder.Decode(&state);err!=nil{return state,errors.New("invalid server configuration")}
    var extra any
    if decoder.Decode(&extra)!=io.EOF||(state.Applied==nil&&state.Pending==nil){return state,errors.New("invalid server configuration state")}
    for _,spec:=range []*serverSpec{state.Applied,state.Pending}{
        if spec!=nil{
            if err:=validateServerSpec(*spec);err!=nil{return state,fmt.Errorf("invalid stored server configuration: %w",err)}
        }
    }
    return state,nil
}

func saveServerState(path string,state serverState)error{
    raw,err:=json.MarshalIndent(state,"","  ")
    if err!=nil{return err}
    // writePrivateFile stages, fsyncs, replaces atomically and syncs the directory.
    return writePrivateFile(path,append(raw,'\n'))
}
