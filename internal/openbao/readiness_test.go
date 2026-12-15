package openbao

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestProxyReadinessRequiresExpectedPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status int
		wantError bool
	}{
		{"reader", `{"data":{"policies":["bluegreen-first-reader"],"id":"private-token"}}`, 200, false},
		{"wrong project", `{"data":{"policies":["bluegreen-second-reader"],"id":"private-token"}}`, 200, true},
		{"writer", `{"data":{"policies":["bluegreen-first-writer"]}}`, 200, true},
		{"extra policy", `{"data":{"policies":["bluegreen-first-reader","root"]}}`, 200, true},
		{"not authenticated", `{"errors":["private-token"]}`, 403, true},
		{"invalid response", "private-token", 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := socketServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/auth/token/lookup-self" ||
					r.Header.Get("X-Vault-Request") != "true" || r.Header.Get("X-Vault-Token") != "" {
					t.Error("unexpected proxy authentication request")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			if err := os.Chmod(socket, 0600); err != nil { t.Fatal(err) }
			err := probeProxy(context.Background(), socket, "first", os.Getuid(), os.Getgid())
			if (err != nil) != tc.wantError { t.Fatalf("unexpected probe result: %v", err) }
			if err != nil && strings.Contains(err.Error(), "private-token") { t.Fatal("probe leaked token") }
		})
	}
}

func TestProxyReadinessRejectsInsecureSocket(t *testing.T) {
	socket := socketServer(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("insecure socket must not be queried")
	})
	if err := os.Chmod(socket, 0666); err != nil { t.Fatal(err) }
	if err := probeProxy(context.Background(), socket, "first", os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("accepted insecure socket")
	}
}
