package openbao

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSelectHost(t *testing.T) {
	managed, err := SelectHost("")
	if err != nil || managed.Mode != "managed" || managed.Origin != ManagedOrigin {
		t.Fatalf("managed selection: %+v %v", managed, err)
	}
	external, err := SelectHost("https://bao.example.invalid/")
	if err != nil || external.Mode != "external" || external.Origin != "https://bao.example.invalid" {
		t.Fatalf("external selection: %+v %v", external, err)
	}
	for _, origin := range []string{"http://bao.example.invalid", "https://user:pass@bao.example.invalid", "https://bao.example.invalid/v1", "https://bao.example.invalid?token=x", "https://bao.example.invalid/#fragment", ManagedOrigin} {
		if _, err := SelectHost(origin); err == nil {
			t.Errorf("accepted invalid external origin %q", origin)
		}
	}
}

func TestManagedHostTLSHealth(t *testing.T) {
	ca, cert, key, err := newHostTLS()
	if err != nil { t.Fatal(err) }
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil { t.Fatal(err) }
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sys/health" || r.Header.Get("X-Vault-Token") != "" {
			t.Error("unexpected health request")
		}
		w.WriteHeader(501)
		_ = json.NewEncoder(w).Encode(map[string]bool{"initialized": false, "sealed": true})
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	defer server.Close()
	health, err := readHealth(context.Background(), server.URL, ca)
	if err != nil || health.Initialized || !health.Sealed {
		t.Fatalf("managed health: %+v %v", health, err)
	}
	if _, err := readHealth(context.Background(), server.URL, nil); err == nil || !strings.Contains(err.Error(), "trusted HTTPS") {
		t.Fatal("accepted untrusted server certificate")
	}
}
