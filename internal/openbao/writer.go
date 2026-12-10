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
	"strings"
	"syscall"
	"time"
)

// Writer uses a developer's HTTPS OpenBao session, never the deployment proxy.
type Writer struct {
	http *http.Client
	base string
	token string
	issued bool
}

// WriterCredential is delivered separately from the repository. It grants
// access only to the project writer policy, not administrative access.
type WriterCredential struct {
	Project string `json:"project"`
	Address string `json:"address"`
	RoleID string `json:"role_id"`
	SecretID string `json:"secret_id"`
}

// NewWriter uses only the explicit, repository-declared HTTPS origin.
// Choose one explicit authentication source. No ambient address or login
// session discovery, and never persist credentials in Git.
func NewWriter(address,project string) (*Writer, error) {
	if err:=ValidateOrigin(address);err!=nil{return nil,err}
	if !projectName.MatchString(project){return nil,errors.New("invalid OpenBao writer project")}
	token:=strings.TrimSpace(os.Getenv("BAO_TOKEN"))
	path:=os.Getenv("BAO_TOKEN_PATH")
	credentialPath:=os.Getenv("BAO_WRITER_FILE")
	sources:=0
	for _,v:=range []string{token,path,credentialPath}{if v!=""{sources++}}
	if sources!=1{return nil,errors.New("choose one of BAO_WRITER_FILE, BAO_TOKEN or BAO_TOKEN_PATH")}
	if path!=""{
		raw,err:=readLocalCredential(path)
		if err!=nil{return nil,err}
		token=strings.TrimSpace(string(raw))
	}
	if credentialPath==""&&(token==""||strings.ContainsAny(token," \t\r\n")){return nil,errors.New("invalid project-scoped OpenBao token")}
	transport:=http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig=&tls.Config{MinVersion:tls.VersionTLS12}
	if caPath:=os.Getenv("BAO_CACERT");caPath!=""{
		info,err:=os.Lstat(caPath)
		if err!=nil||!info.Mode().IsRegular(){return nil,errors.New("BAO_CACERT must identify a regular PEM file")}
		caData,err:=os.ReadFile(caPath)
		if err!=nil{return nil,errors.New("cannot read OpenBao CA certificate")}
		pool:=x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caData){return nil,errors.New("invalid OpenBao CA certificate")}
		transport.TLSClientConfig.RootCAs=pool
	}
	writer:=&Writer{
		http:&http.Client{Transport:transport,Timeout:15*time.Second,
			CheckRedirect:func(*http.Request,[]*http.Request)error{return errors.New("OpenBao redirects are forbidden")}},
		base:strings.TrimRight(address,"/"),token:token,
	}
	if credentialPath!=""{
		raw,err:=readLocalCredential(credentialPath)
		if err!=nil{return nil,err}
		var credential WriterCredential
		decoder:=json.NewDecoder(bytes.NewReader(raw));decoder.DisallowUnknownFields()
		if err:=decoder.Decode(&credential);err!=nil||credential.Project!=project||strings.TrimRight(credential.Address,"/")!=writer.base||
			!identityPattern.MatchString(credential.RoleID)||!identityPattern.MatchString(credential.SecretID){
			return nil,errors.New("writer credential does not match the project and configured OpenBao address")
		}
		var trailing any
		if err:=decoder.Decode(&trailing);err!=io.EOF{return nil,errors.New("invalid writer credential document")}
		ctx,cancel:=context.WithTimeout(context.Background(),15*time.Second)
		defer cancel()
		body,err:=json.Marshal(map[string]string{"role_id":credential.RoleID,"secret_id":credential.SecretID})
		if err!=nil{return nil,err}
		req,err:=http.NewRequestWithContext(ctx,http.MethodPost,writer.base+"/v1/auth/approle/login",bytes.NewReader(body))
		if err!=nil{return nil,errors.New("cannot construct writer authentication request")}
		req.Header.Set("Content-Type","application/json")
		data,status,err:=writer.request(req)
		if err!=nil{return nil,err}
		var response struct{Auth struct{ClientToken string `json:"client_token"`} `json:"auth"`}
		if status!=http.StatusOK||json.Unmarshal(data,&response)!=nil||response.Auth.ClientToken==""||strings.ContainsAny(response.Auth.ClientToken," \t\r\n"){
			return nil,errors.New("project writer authentication failed")
		}
		writer.token=response.Auth.ClientToken
		writer.issued=true
	}
	return writer,nil
}

func readLocalCredential(path string)([]byte,error){
	f,err:=os.OpenFile(path,os.O_RDONLY|syscall.O_NOFOLLOW,0)
	if err!=nil{return nil,errors.New("cannot open protected OpenBao credential")}
	defer f.Close()
	info,err:=f.Stat()
	if err!=nil||!info.Mode().IsRegular()||info.Mode().Perm()!=0600||info.Size()>16<<10{
		return nil,errors.New("OpenBao credential must be a regular file with mode 0600")
	}
	stat,ok:=info.Sys().(*syscall.Stat_t)
	if !ok||int(stat.Uid)!=os.Geteuid(){return nil,errors.New("OpenBao credential must be owned by the current user")}
	raw,err:=io.ReadAll(io.LimitReader(f,(16<<10)+1))
	if err!=nil||len(raw)>16<<10{return nil,errors.New("cannot read protected OpenBao credential")}
	return raw,nil
}

// Close revokes only the short-lived token issued by this import, never a
// token supplied by an operator. Report failed revocation explicitly.
func (w *Writer) Close()error{
	defer w.http.CloseIdleConnections()
	if !w.issued{return nil}
	ctx,cancel:=context.WithTimeout(context.Background(),10*time.Second)
	defer cancel()
	req,err:=http.NewRequestWithContext(ctx,http.MethodPost,w.base+"/v1/auth/token/revoke-self",strings.NewReader("{}"))
	if err!=nil{return errors.New("cannot construct writer token revocation")}
	req.Header.Set("Content-Type","application/json")
	_,status,err:=w.request(req)
	w.token=""
	w.issued=false
	if err!=nil||status!=http.StatusNoContent&&status!=http.StatusOK{return errors.New("temporary writer token revocation failed; token expires automatically")}
	return nil
}

// PutFields writes a single KV v2 object with CAS. Existing unrelated fields
// are preserved, so an import cannot accidentally delete another field.
// Returns false when all imported fields already have identical values.
func (w *Writer) PutFields(ctx context.Context, project, mount, secretPath string, values map[string]string, allowUpdate bool) (bool, error) {
	reference := Reference{Service: "app", Name: "import", Path: secretPath, Field: "value"}
	if err := (Manifest{Mount: mount, Secrets: []Reference{reference}}).Validate(project); err != nil {
		return false, err
	}
	if len(values) == 0 || len(values) > 512 {
		return false, errors.New("OpenBao import requires 1 to 512 fields")
	}
	for name, value := range values {
		if !fieldName.MatchString(name) || value == "" {
			return false, errors.New("invalid or empty OpenBao import field")
		}
	}
	path := "/v1/" + mount + "/data/projects/" + project + "/" + secretPath
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, w.base+path, nil)
	if err != nil { return false, errors.New("cannot construct OpenBao read request") }
	data, status, err := w.request(request)
	if err != nil { return false, err }
	version := 0
	merged := make(map[string]string, len(values))
	switch status {
	case http.StatusNotFound:
		// The first version must use CAS=0.
	case http.StatusOK:
		var current struct {
			Data struct {
				Data map[string]string `json:"data"`
				Metadata struct { Version int `json:"version"` } `json:"metadata"`
			} `json:"data"`
		}
		if err := json.Unmarshal(data, &current); err != nil ||
			current.Data.Metadata.Version <= 0 || current.Data.Data == nil {
			return false, errors.New("invalid OpenBao KV v2 data response")
		}
		version = current.Data.Metadata.Version
		for key, value := range current.Data.Data { merged[key] = value }
	default:
		return false, fmt.Errorf("OpenBao KV read failed (HTTP %d)", status)
	}
	changed := status == http.StatusNotFound
	for key, value := range values {
		if previous, exists := merged[key]; !exists || previous != value {
			changed = true
		}
		merged[key] = value
	}
	if !changed { return false, nil }
	if version != 0 && !allowUpdate {
		return false, errors.New("OpenBao fields differ; rerun with --update to authorize the new version")
	}
	body, err := json.Marshal(struct {
		Data map[string]string `json:"data"`
		Options struct { CAS int `json:"cas"` } `json:"options"`
	}{Data: merged, Options: struct { CAS int `json:"cas"` }{CAS: version}})
	if err != nil { return false, errors.New("cannot encode OpenBao KV request") }
	write, err := http.NewRequestWithContext(ctx, http.MethodPost, w.base+path, bytes.NewReader(body))
	if err != nil { return false, errors.New("cannot construct OpenBao write request") }
	write.Header.Set("Content-Type", "application/json")
	_, status, err = w.request(write)
	if err != nil { return false, err }
	if status != http.StatusOK && status != http.StatusNoContent {
		return false, fmt.Errorf("OpenBao CAS write rejected (HTTP %d)", status)
	}
	return true, nil
}

func (w *Writer) request(req *http.Request) ([]byte, int, error) {
	if w.token!=""{req.Header.Set("X-Vault-Token",w.token)}
	req.Header.Set("X-Vault-Request", "true")
	res, err := w.http.Do(req)
	if err != nil { return nil, 0, errors.New("cannot reach the authenticated OpenBao HTTPS endpoint") }
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if err != nil || len(data) > 2<<20 {
		return nil, 0, errors.New("invalid or oversized OpenBao response")
	}
	return data, res.StatusCode, nil
}
