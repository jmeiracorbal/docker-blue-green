package openbao

import (
    "context"
    "encoding/base64"
    "encoding/json"
    "encoding/pem"
    "net/http"
    "net/http/httptest"
    "os"
    "path/filepath"
    "sync"
    "testing"
)

func TestConnectionExchange(t *testing.T){
    t.Setenv("HOME",t.TempDir())
    var lock sync.Mutex
    used,wrong,revoked:=false,false,0
    s:=httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){
        lock.Lock();defer lock.Unlock()
        switch r.URL.Path{
        case "/v1/auth/approle/role/bluegreen-myapi-writer/secret-id":
            if r.Header.Get("X-Vault-Wrap-TTL")!="15m"{t.Error("wrong invitation TTL");w.WriteHeader(400);return}
            _=json.NewEncoder(w).Encode(map[string]any{"wrap_info":map[string]any{"token":"temporary-invitation","ttl":900,"creation_path":writerSecretIDPath("myapi")}})
        case "/v1/sys/wrapping/lookup":
            if used||r.Header.Get("X-Vault-Token")!="temporary-invitation"{w.WriteHeader(400);return}
            path:=writerSecretIDPath("myapi")
            if wrong{path=writerSecretIDPath("other")}
            _=json.NewEncoder(w).Encode(map[string]any{"data":map[string]any{"creation_path":path,"creation_ttl":900}})
        case "/v1/sys/wrapping/unwrap":
            if used||wrong||r.Header.Get("X-Vault-Token")!="temporary-invitation"{w.WriteHeader(400);return}
            used=true
            _=json.NewEncoder(w).Encode(map[string]any{"data":map[string]string{"secret_id":"fixture-secret-id"}})
        case "/v1/auth/approle/login":
            var pair map[string]string
            if r.Header.Get("X-Vault-Token")!=""||json.NewDecoder(r.Body).Decode(&pair)!=nil||pair["role_id"]!="fixture-role-id"||pair["secret_id"]!="fixture-secret-id"{w.WriteHeader(403);return}
            _=json.NewEncoder(w).Encode(map[string]any{"auth":map[string]string{"client_token":"temporary-writer"}})
        case "/v1/auth/token/revoke-self":
            if r.Header.Get("X-Vault-Token")!="temporary-writer"{w.WriteHeader(403);return}
            revoked++;w.WriteHeader(204)
        default:w.WriteHeader(404)
        }
    }))
    defer s.Close()
    ca:=filepath.Join(t.TempDir(),"ca.pem")
    if err:=os.WriteFile(ca,pem.EncodeToMemory(&pem.Block{Type:"CERTIFICATE",Bytes:s.Certificate().Raw}),0600);err!=nil{t.Fatal(err)}
    t.Setenv("SSL_CERT_FILE",ca)
    a:=&adminClient{base:s.URL,http:s.Client(),token:"admin"}
    ctx:=context.Background()
    code,err:=issueInvitation(ctx,a,"myapi",s.URL,"fixture-role-id")
    if err!=nil{t.Fatal(err)}
    if _,err:=ConnectionBinding(code,"other");err==nil{t.Fatal("accepted another project")}
    if err:=Connect(ctx,code,"myapi",BindingID("other-role-id"));err==nil{t.Fatal("accepted another server")}
    lock.Lock();wrong=true;lock.Unlock()
    if err:=Connect(ctx,code,"myapi",BindingID("fixture-role-id"));err==nil{t.Fatal("accepted wrong creation path")}
    lock.Lock();wrong=false;lock.Unlock()
    if err:=Connect(ctx,code,"myapi",BindingID("fixture-role-id"));err!=nil{t.Fatal(err)}
    if err:=Connect(ctx,code,"myapi",BindingID("fixture-role-id"));err==nil{t.Fatal("accepted reused invitation")}
    path,err:=credentialPath(BindingID("fixture-role-id"),"myapi",false)
    if err!=nil{t.Fatal(err)}
    info,err:=os.Stat(path)
    if err!=nil||info.Mode().Perm()!=0600{t.Fatal("credential permissions")}
    w,err:=NewWriter(BindingID("fixture-role-id"),"myapi")
    if err!=nil{t.Fatal(err)}
    if err:=w.Close();err!=nil{t.Fatal(err)}
    lock.Lock();defer lock.Unlock()
    if !used||revoked!=2{t.Fatal("missing temporary token revocation")}
}
func TestMalformedConnection(t *testing.T){
    c:=connectionCode{Project:"myapi",Address:"http://unsafe.invalid",RoleID:"fixture-role-id",Token:"secret"}
    b,_:=json.Marshal(c)
    if _,err:=ConnectionBinding(connectionPrefix+base64.RawURLEncoding.EncodeToString(b),"myapi");err==nil{t.Fatal("accepted insecure endpoint")}
}
