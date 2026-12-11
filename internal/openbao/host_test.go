package openbao

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

func TestHostDirectoryPermissionsUnderInstallerUmask(t *testing.T) {
	previous := syscall.Umask(0077)
	defer syscall.Umask(previous)
	root := t.TempDir()
	uid, gid := os.Getuid(), os.Getgid()
	parent := filepath.Join(root, "parent")
	project := filepath.Join(parent, "project")
	for _, dir := range []struct {
		path string
		mode os.FileMode
	}{
		{parent, 0755},
		{project, 0750},
		{filepath.Join(root, "private"), 0700},
	} {
		if err := ensureHostDir(dir.path, dir.mode, uid, gid); err != nil {
			t.Fatal(err)
		}
		if err := ensureHostDir(dir.path, dir.mode, uid, gid); err != nil {
			t.Fatalf("repeated provisioning: %v", err)
		}
		info, err := os.Lstat(dir.path)
		if err != nil || info.Mode().Perm() != dir.mode {
			t.Fatalf("unexpected directory permissions: %v, %v", info, err)
		}
	}
	if err := os.Chmod(project, 0700); err != nil {
		t.Fatal(err)
	}
	if err := ensureHostDir(project, 0750, uid, gid); err == nil {
		t.Fatal("accepted a directory with divergent permissions")
	}
	info, err := os.Lstat(project)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("changed permissions on an existing directory")
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}
	if err := ensureHostDir(link, 0755, uid, gid); err == nil {
		t.Fatal("accepted a symlink")
	}
}
