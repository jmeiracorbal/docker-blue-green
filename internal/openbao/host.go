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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/jmeiracorbal/docker-blue-green/templates"
)

const (
	ManagedOrigin = "https://127.0.0.1:8200"
	hostRoot = "/etc/bluegreen/openbao-host"
	managedRoot = "/var/lib/bluegreen/openbao"
	serverUID = 10000
)

// HostConfig is host-wide, not a release or project setting. It never contains
// credentials. Changing the backend of an existing host requires a migration.
type HostConfig struct {
	Mode string `json:"mode"`
	Origin string `json:"origin"`
	Network string `json:"network,omitempty"`
}

// HostHealth reports only public initialization and seal state.
type HostHealth struct {
	Initialized bool
	Sealed bool
}

func ValidateOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.ForceQuery ||
		(u.Path != "" && u.Path != "/") {
		return errors.New("OpenBao server must be an HTTPS origin without credentials or path")
	}
	return nil
}

func SelectHost(external string) (HostConfig, error) {
	if external == "" {
		return HostConfig{Mode: "managed", Origin: ManagedOrigin}, nil
	}
	if err := ValidateOrigin(external); err != nil { return HostConfig{}, err }
	external = strings.TrimRight(external, "/")
	if external == ManagedOrigin { return HostConfig{}, errors.New("managed origin is reserved") }
	return HostConfig{Mode: "external", Origin: external}, nil
}

var publicHostPattern=regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
var managedNetworkPattern=regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ValidatePublicHostname validates the future managed ingress name without
// assuming that a backend or a DNS record already exists.
func ValidatePublicHostname(domain string)error{
    if len(domain)>253||!publicHostPattern.MatchString(domain){return errors.New("managed OpenBao requires its lowercase HTTPS DNS hostname")}
    for _,label:=range strings.Split(domain,"."){if len(label)>63{return errors.New("invalid OpenBao DNS label")}}
    return nil
}

// The backend record contains only immutable storage and transport identity.
// The public Caddy hostname belongs exclusively to server configuration.
func hostSelection(external,network string)(HostConfig,error){
    cfg,err:=SelectHost(external)
    if err!=nil{return cfg,err}
    if cfg.Mode=="external"{
        if network!=""{return cfg,errors.New("external OpenBao does not use a managed network")}
        return cfg,nil
    }
    if !managedNetworkPattern.MatchString(network){return cfg,errors.New("managed OpenBao requires the existing shared Edge network")}
    cfg.Network=network
    return cfg,nil
}

// PrepareHost starts a persistent, TLS-protected single-node OpenBao instance
// or verifies an explicitly selected external instance. Initialization and
// credential provisioning are separate administrative operations. In particular
// this function never initializes with a root token or unseal keys in logs.
func PrepareHost(ctx context.Context, external, network string) (HostConfig, HostHealth, error) {
	cfg, err := hostSelection(external,network)
	if err != nil { return cfg, HostHealth{}, err }
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return cfg, HostHealth{}, errors.New("OpenBao host provisioning requires Linux and root")
	}
	if err := ensureRootParent(filepath.Dir(hostRoot)); err != nil { return cfg, HostHealth{}, err }
	if err := ensurePrivateDir(hostRoot, 0, 0); err != nil { return cfg, HostHealth{}, err }
	lock, err := os.OpenFile(filepath.Join(hostRoot, "lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil { return cfg, HostHealth{}, err }
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil { return cfg, HostHealth{}, err }
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	path := filepath.Join(hostRoot, "host.json")
	existing, err := os.Lstat(path)
	if err == nil {
		if !existing.Mode().IsRegular() || existing.Mode().Perm() != 0600 || existing.Sys().(*syscall.Stat_t).Uid != 0 {
			return cfg, HostHealth{}, errors.New("unsafe OpenBao host configuration")
		}
		raw, err := os.ReadFile(path)
		if err != nil { return cfg, HostHealth{}, err }
		var saved HostConfig
		if err := decodeHostConfig(raw, &saved); err != nil || saved != cfg {
			return cfg, HostHealth{}, errors.New("OpenBao host backend already configured differently; explicit migration required")
		}
	} else if !errors.Is(err, os.ErrNotExist) { return cfg, HostHealth{}, err }

	if cfg.Mode == "external" {
		health, err := readHealth(ctx, cfg.Origin, nil)
		if err != nil { return cfg, health, err }
		if !health.Initialized || health.Sealed { return cfg, health, errors.New("external OpenBao must be initialized and unsealed") }
		if err := saveHost(path, cfg); err != nil { return cfg, health, err }
		return cfg, health, nil
	}

	// Do not adopt a container belonging to an independently managed instance.
	// Record the selected backend before creating managed resources, so an
	// interrupted installation cannot silently switch to an external backend.
	if existing == nil {
		if _, err := os.Lstat(managedRoot); !errors.Is(err, os.ErrNotExist) {
			return cfg, HostHealth{}, errors.New("existing managed OpenBao directory requires explicit administration")
		}
		out, err := dockerHost(ctx, "ps", "-aq", "--filter", "label=com.docker.compose.project=bluegreen-openbao")
		if err != nil { return cfg, HostHealth{}, err }
		if strings.TrimSpace(string(out)) != "" {
			return cfg, HostHealth{}, errors.New("existing OpenBao Compose project requires explicit administration")
		}
	}
	if err := saveHost(path, cfg); err != nil { return cfg, HostHealth{}, err }
	if err := ensureRootParent(filepath.Dir(managedRoot)); err != nil { return cfg, HostHealth{}, err }
	if err := ensurePrivateDir(managedRoot, 0, 0); err != nil { return cfg, HostHealth{}, err }
	if err := ensurePrivateDir(filepath.Join(managedRoot, "data"), serverUID, serverUID); err != nil { return cfg, HostHealth{}, err }
	if err := writeHostFile(filepath.Join(managedRoot, "compose.yml"), []byte(fmt.Sprintf(templates.MustString("openbao/compose.yml"),cfg.Network+"-openbao")), 0600, 0, 0); err != nil { return cfg, HostHealth{}, err }
	if err := writeHostFile(filepath.Join(managedRoot, "server.hcl"), []byte(templates.MustString("openbao/server.hcl")), 0444, 0, 0); err != nil { return cfg, HostHealth{}, err }
	ca, err := ensureHostTLS(managedRoot)
	if err != nil { return cfg, HostHealth{}, err }
	if _, err := dockerHost(ctx, "compose", "--project-name", "bluegreen-openbao", "-f", filepath.Join(managedRoot, "compose.yml"), "up", "-d", "--no-recreate"); err != nil {
		return cfg, HostHealth{}, err
	}
	wait, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for {
		health, err := readHealth(wait, cfg.Origin, ca)
		if err == nil { return cfg, health, nil }
		select {
		case <-wait.Done(): return cfg, HostHealth{}, errors.New("managed OpenBao did not become reachable over trusted TLS")
		case <-time.After(time.Second):
		}
	}
}

func dockerHost(ctx context.Context, args ...string) ([]byte, error) {
	for _, key := range []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG"} {
		if os.Getenv(key) != "" { return nil, errors.New("OpenBao provisioning requires the default local Docker context") }
	}
	args = append([]string{"--host", "unix:///var/run/docker.sock"}, args...)
	cmd := exec.CommandContext(ctx, "/usr/bin/docker", args...)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil { return nil, fmt.Errorf("OpenBao Docker operation failed: %w: %s", err, strings.TrimSpace(string(out))) }
	return out, nil
}

func saveHost(path string, cfg HostConfig) error {
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil { return err }
	return writeHostFile(path, append(raw, '\n'), 0600, 0, 0)
}

// The root-owned parents must be traversable but not writable by
// unprivileged accounts.
func ensureRootParent(path string) error {
	if path != "/etc/bluegreen" && path != "/var/lib/bluegreen" {
		return errors.New("unexpected OpenBao parent directory")
	}
	return ensureHostDir(path, 0755, 0, 0)
}

func ensurePrivateDir(path string, uid, gid int) error {
	return ensureHostDir(path, 0700, uid, gid)
}

// Create with restrictive permissions first, then set the exact intended mode.
// The installer uses umask 0077; mkdir alone cannot grant group traversal.
// Existing directories must already match the contract and are never changed.
func ensureHostDir(path string, mode os.FileMode, uid, gid int) error {
	if err := os.Mkdir(path, 0700); err == nil {
		if err := os.Chown(path, uid, gid); err != nil {
			return err
		}
		if err := os.Chmod(path, mode); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode() != mode|os.ModeDir || int(stat.Uid) != uid || int(stat.Gid) != gid {
		return fmt.Errorf("unsafe OpenBao directory: %s", path)
	}
	return nil
}

func writeHostFile(path string, content []byte, mode os.FileMode, uid, gid int) error {
	verify := func() error {
		info, err := os.Lstat(path)
		if err != nil { return err }
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != mode || int(stat.Uid) != uid || int(stat.Gid) != gid {
			return fmt.Errorf("unsafe OpenBao file: %s", path)
		}
		raw, err := os.ReadFile(path)
		if err != nil { return err }
		if !bytes.Equal(raw, content) { return fmt.Errorf("existing OpenBao configuration differs: %s", path) }
		return nil
	}
	if err := verify(); err == nil { return nil } else if !errors.Is(err, os.ErrNotExist) { return err }
	file, err := os.CreateTemp(filepath.Dir(path), ".openbao-")
	if err != nil { return err }
	defer os.Remove(file.Name())
	defer file.Close()
	if err := file.Chown(uid, gid); err != nil { return err }
	if err := file.Chmod(mode); err != nil { return err }
	if _, err := file.Write(content); err != nil { return err }
	if err := file.Sync(); err != nil { return err }
	if err := file.Close(); err != nil { return err }
	if err := os.Link(file.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) { return verify() }
		return err
	}
	return syncHostDir(filepath.Dir(path))
}

func syncHostDir(path string) error {
	d, err := os.Open(path)
	if err != nil { return err }
	defer d.Close()
	return d.Sync()
}

func readHealth(ctx context.Context, origin string, ca []byte) (HostHealth, error) {
	var pool *x509.CertPool
	if ca != nil {
		pool = x509.NewCertPool()
		if !pool.AppendCertsFromPEM(ca) { return HostHealth{}, errors.New("invalid managed OpenBao CA") }
	}
	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		Timeout: 5*time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("OpenBao redirects are forbidden") },
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/v1/sys/health", nil)
	if err != nil { return HostHealth{}, err }
	res, err := client.Do(req)
	if err != nil { return HostHealth{}, errors.New("cannot reach OpenBao over trusted HTTPS") }
	defer res.Body.Close()
	switch res.StatusCode {
	case 200, 501, 503:
	default: return HostHealth{}, fmt.Errorf("unexpected OpenBao health status: HTTP %d", res.StatusCode)
	}
	var payload struct {
		Initialized *bool `json:"initialized"`
		Sealed *bool `json:"sealed"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&payload); err != nil || payload.Initialized == nil || payload.Sealed == nil {
		return HostHealth{}, errors.New("invalid OpenBao health response")
	}
	if (res.StatusCode == 200 && (!*payload.Initialized || *payload.Sealed)) || (res.StatusCode == 501 && *payload.Initialized) || (res.StatusCode == 503 && !*payload.Sealed) {
		return HostHealth{}, errors.New("inconsistent OpenBao health response")
	}
	return HostHealth{Initialized: *payload.Initialized, Sealed: *payload.Sealed}, nil
}

func decodeHostConfig(raw []byte,cfg *HostConfig)error{
    decoder:=json.NewDecoder(bytes.NewReader(raw))
    decoder.DisallowUnknownFields()
    if err:=decoder.Decode(cfg);err!=nil{return errors.New("invalid OpenBao backend record")}
    var extra any
    if decoder.Decode(&extra)!=io.EOF{return errors.New("invalid trailing OpenBao backend data")}
    return nil
}
