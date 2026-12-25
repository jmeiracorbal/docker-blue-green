//go:build provision

package provision

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

type object = map[string]any

// bao talks to the managed OpenBao the way a project does: through the
// loopback listener with the project's own CA, and through the public
// ingress with the Edge's local CA.
type bao struct {
	h            *host
	internal     *http.Client
	public       *http.Client
	publicOrigin string
	codes        map[string]string
}

const internalOrigin = "https://127.0.0.1:8200"

func (h *host) client(caPEM []byte) *http.Client {
	pool := x509.NewCertPool()
	h.require(pool.AppendCertsFromPEM(caPEM), "invalid CA bundle")
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
	}
}

func (b *bao) request(path string, body any, token string, public bool) (int, object) {
	b.h.t.Helper()
	var payload io.Reader
	method := http.MethodGet
	if body != nil {
		raw, err := json.Marshal(body)
		b.h.require(err == nil, "encode request: %v", err)
		payload, method = bytes.NewReader(raw), http.MethodPost
	}
	origin, client := internalOrigin, b.internal
	if public {
		origin, client = b.publicOrigin, b.public
	}
	req, err := http.NewRequest(method, origin+"/v1/"+path, payload)
	b.h.require(err == nil, "build request: %v", err)
	req.Header.Set("X-Vault-Request", "true")
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	resp, err := client.Do(req)
	b.h.require(err == nil, "request %s: %v", path, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	b.h.require(err == nil, "read response: %v", err)
	result := object{}
	if resp.StatusCode/100 == 2 && len(raw) > 0 {
		b.h.require(json.Unmarshal(raw, &result) == nil, "invalid JSON from %s", path)
	}
	return resp.StatusCode, result
}

func field(o object, keys ...string) string {
	var current any = o
	for _, key := range keys {
		m, ok := current.(object)
		if !ok {
			return ""
		}
		current = m[key]
	}
	s, _ := current.(string)
	return s
}

func (b *bao) login(project string, writer bool) string {
	b.h.t.Helper()
	var pair object
	if writer {
		code := b.codes[project]
		b.h.require(strings.HasPrefix(code, "bg1."), "invalid connection code for %s", project)
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(code[4:], "="))
		b.h.require(err == nil, "decode connection code: %v", err)
		var connection struct {
			P string `json:"p"`
			A string `json:"a"`
			T string `json:"t"`
			R string `json:"r"`
		}
		b.h.require(json.Unmarshal(raw, &connection) == nil, "invalid connection payload")
		b.h.require(connection.P == project && connection.A == b.publicOrigin,
			"connection code names %q at %q, want %q at %q", connection.P, connection.A, project, b.publicOrigin)
		status, response := b.request("sys/wrapping/lookup", object{}, connection.T, true)
		b.h.require(status == 200 && field(response, "data", "creation_path") == "auth/approle/role/bluegreen-"+project+"-writer/secret-id",
			"unexpected invitation wrapper")
		status, response = b.request("sys/wrapping/unwrap", object{}, connection.T, true)
		b.h.require(status == 200, "invitation could not be unwrapped")
		pair = object{"role_id": connection.R, "secret_id": field(response, "data", "secret_id")}
		replay, _ := b.request("sys/wrapping/unwrap", object{}, connection.T, true)
		b.h.require(replay != 200, "invitation replay accepted")
		b.h.require(!b.h.exists("/etc/bluegreen/openbao/"+project+"/writer_secret_id"), "writer identity leaked to runtime")
	} else {
		dir := "/etc/bluegreen/openbao/" + project
		pair = object{"role_id": b.h.cat(dir + "/role_id"), "secret_id": b.h.cat(dir + "/secret_id")}
	}
	status, payload := b.request("auth/approle/login", pair, "", writer)
	b.h.require(status == 200, "AppRole authentication failed")
	return field(payload, "auth", "client_token")
}

// enrollment validates the actual enrolled identities and their isolation.
// It never logs tokens or secret values.
func (h *host) enrollment(publicCA string, codes map[string]string) {
	h.section("OpenBao project identities and isolation")
	internalCA := []byte(h.cat("/etc/bluegreen/openbao/first/ca.pem"))
	publicPEM := []byte(h.cat(publicCA))
	b := &bao{h: h, internal: h.client(internalCA), public: h.client(publicPEM),
		publicOrigin: "https://bao.localhost:" + h.httpsPort, codes: codes}

	writer := b.login("first", true)
	reader := b.login("first", false)
	other := b.login("second", true)
	in := func(status int, allowed ...int) bool {
		for _, a := range allowed {
			if status == a {
				return true
			}
		}
		return false
	}
	status, _ := b.request("sys/health", nil, "", true)
	h.require(status == 404, "public admin route exposed")
	status, _ = b.request("sys/mounts", nil, writer, true)
	h.require(status == 404, "public mount API exposed")
	status, _ = b.request("sys/wrapping/wrap", object{}, writer, true)
	h.require(status == 404, "public invitation issuance exposed")

	path := "kv/data/projects/first/env/backend"
	buf := make([]byte, 16)
	_, err := rand.Read(buf)
	h.require(err == nil, "random value: %v", err)
	value := hex.EncodeToString(buf)
	body := object{"data": object{"TOKEN": value}, "options": object{"cas": 0}}
	status, _ = b.request(path, body, writer, true)
	h.require(in(status, 200, 204), "writer failed: %d", status)
	status, response := b.request(path, nil, reader, false)
	h.require(status == 200 && field(response, "data", "data", "TOKEN") == value, "reader failed: %d", status)
	status, _ = b.request(path, body, reader, false)
	h.require(status == 403, "reader could write: %d", status)
	status, _ = b.request(path, nil, other, true)
	h.require(status == 403, "cross-project read allowed: %d", status)
	status, _ = b.request("kv/data/projects/second/env/backend", body, writer, true)
	h.require(status == 403, "cross-project write allowed: %d", status)
	status, _ = b.request("kv/data/projects/first/other", body, writer, true)
	h.require(status == 404, "writer scope too broad: %d", status)
	status, _ = b.request("auth/token/revoke-self", object{}, writer, true)
	h.require(in(status, 200, 204), "writer token not revoked: %d", status)
	status, _ = b.request("auth/token/revoke-self", object{}, other, true)
	h.require(in(status, 200, 204), "other token not revoked: %d", status)
}
