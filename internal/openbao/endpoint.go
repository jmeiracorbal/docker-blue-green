package openbao

import (
    "context"
    "crypto/tls"
    "crypto/x509"
    "encoding/json"
    "errors"
    "net/http"
    "os"
    "path/filepath"
    "strings"
    "time"
)

// VerifyPublicEndpoint proves that the trusted public HTTPS endpoint reaches
// the same backend as the local administrator. The challenge is non-secret,
// short-lived, and the only credential sent publicly is its wrapping token.
func VerifyPublicEndpoint(ctx context.Context,account,recovery,token,origin string)error{
    if err:=ValidateOrigin(origin);err!=nil{return err}
    cfg,a,close,err:=openHostAdmin()
    if err!=nil{return err}
    defer close()
    if err:=authorizeHost(cfg,a,hostAuthorization{DeployUser:account,RecoveryFile:recovery,AdminTokenFile:token});err!=nil{return err}
    nonce,err:=randomIdentity()
    if err!=nil{return err}
    raw,status,err:=a.requestWithWrap(ctx,http.MethodPost,"sys/wrapping/wrap",map[string]string{"challenge":nonce},"120s")
    if err!=nil{return err}
    var response struct{Wrap struct{
        Token string `json:"token"`
        CreationPath string `json:"creation_path"`
    } `json:"wrap_info"`}
    if status!=http.StatusOK||json.Unmarshal(raw,&response)!=nil||response.Wrap.Token==""||response.Wrap.CreationPath!="sys/wrapping/wrap"{
        return errors.New("OpenBao did not issue an endpoint verification challenge")
    }
    wait,cancel:=context.WithTimeout(ctx,90*time.Second)
    defer cancel()
    for {
        roots,err:=publicRoots(ctx,cfg.Mode=="managed")
        if err!=nil{return err}
        client:=&http.Client{Transport:&http.Transport{TLSClientConfig:&tls.Config{RootCAs:roots,MinVersion:tls.VersionTLS12}},
            Timeout:5*time.Second,CheckRedirect:func(*http.Request,[]*http.Request)error{return errors.New("OpenBao redirects are forbidden")}}
        pub:=&adminClient{base:origin,http:client,token:response.Wrap.Token}
        raw,status,err:=pub.request(wait,http.MethodPost,"sys/wrapping/lookup",map[string]string{})
        if err==nil&&status==http.StatusOK{
            var lookup struct{Data struct{CreationPath string `json:"creation_path"`} `json:"data"`}
            if json.Unmarshal(raw,&lookup)!=nil||lookup.Data.CreationPath!="sys/wrapping/wrap"{
                client.CloseIdleConnections()
                return errors.New("public OpenBao endpoint returned an unexpected challenge")
            }
            raw,status,err=pub.request(wait,http.MethodPost,"sys/wrapping/unwrap",map[string]string{})
            client.CloseIdleConnections()
            var result struct{Data map[string]string `json:"data"`}
            if err!=nil||status!=http.StatusOK||json.Unmarshal(raw,&result)!=nil||result.Data["challenge"]!=nonce{
                return errors.New("public OpenBao endpoint did not prove its backend identity")
            }
            return nil
        }
        client.CloseIdleConnections()
        select{
        case <-wait.Done():return errors.New("public OpenBao endpoint is not reachable over trusted HTTPS or does not reach the configured backend")
        case <-time.After(time.Second):
        }
    }
}

// System roots and the managed Caddy local issuer form one trust pool. The
// latter exists only when Caddy serves certificates from its own local PKI.
func publicRoots(ctx context.Context,managed bool)(*x509.CertPool,error){
    roots,err:=x509.SystemCertPool()
    if err!=nil{return nil,err}
    if !managed{return roots,nil}
    raw,err:=dockerHost(ctx,"volume","inspect","--format","{{.Mountpoint}}","bluegreen-edge_caddy_data")
    if err!=nil{return nil,err}
    mount:=strings.TrimSpace(string(raw))
    if !filepath.IsAbs(mount)||mount=="/"||strings.ContainsAny(mount,"\r\n"){return nil,errors.New("invalid managed Edge data volume")}
    ca,err:=os.ReadFile(filepath.Join(mount,"caddy","pki","authorities","local","root.crt"))
    if errors.Is(err,os.ErrNotExist){return roots,nil}
    if err!=nil{return nil,err}
    if !roots.AppendCertsFromPEM(ca){return nil,errors.New("invalid managed Edge issuer")}
    return roots,nil
}
