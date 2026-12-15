// Package server provisions a Linux deployment account and project directories.
// The root operation delegates all home-directory writes to the selected user.
package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/jmeiracorbal/docker-blue-green/internal/config"
	"github.com/jmeiracorbal/docker-blue-green/internal/deploy"
	"github.com/jmeiracorbal/docker-blue-green/internal/edge"
)

var accountPattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,30}$`)

func Run(ctx context.Context, args []string, input io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: bluegreen server configure|invite|openbao")
	}
	switch args[0] {
	case "configure":
        return configureServer(ctx,args[1:],input,out)
    case "invite":
        return inviteProject(ctx,args[1:],out)
    case "openbao":
        return runOpenBao(ctx,args[1:],out)
	default:
		return fmt.Errorf("unknown server command %q", args[0])
	}
}

func currentHome() (string, error) {
	if os.Geteuid() == 0 {
		return "", errors.New("run this command as the dedicated deployment account, not root")
	}
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(u.HomeDir) || u.HomeDir == "/" {
		return "", errors.New("deployment account has no valid home")
	}
	return u.HomeDir, nil
}

func setup(ctx context.Context, name, key string, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("server configuration requires root")
	}
	if normalized,err:=readPublicKey(strings.NewReader(key));err!=nil||normalized!=key{return errors.New("invalid CI public key")}
	if _, err := user.LookupGroup("docker"); err != nil {
		return errors.New("Docker group not available; install Docker Engine first")
	}
	u, err := user.Lookup(name)
	if err != nil {
		var unknown user.UnknownUserError
		if !errors.As(err, &unknown) {
			return err
		}
		if err := systemCommand(ctx, nil, "useradd", "--create-home", "--shell", "/bin/bash", "--", name); err != nil {
			return err
		}
		u, err = user.Lookup(name)
		if err != nil {
			return err
		}
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil || uid < 1000 || uid == 65534 || !filepath.IsAbs(u.HomeDir) || u.HomeDir == "/" {
		return errors.New("refusing to provision a privileged or system account")
	}
	groups, err := u.GroupIds()
	if err != nil {
		return err
	}
	group, err := user.LookupGroup("docker")
	if err != nil {
		return err
	}
	member := false
	for _, gid := range groups {
		member = member || gid == group.Gid
	}
	if !member {
		if err := systemCommand(ctx, nil, "usermod", "--append", "--groups", "docker", "--", name); err != nil {
			return err
		}
	}
	// Never write user-controlled files with root privileges.
	if err := asDeploymentUser(ctx,name,strings.NewReader(key+"\n"),out,"authorize");err!=nil{return err}
	_, err = fmt.Fprintf(out, "Deployment account %s is ready; Docker access is equivalent to root.\n", name)
	return err
}

func systemCommand(ctx context.Context, input io.Reader, binary string, args ...string) error {
	// Resolve privileged utilities only from system-owned directories.
	for _, dir := range []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
		path := filepath.Join(dir, binary)
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("invalid system executable %s", path)
		}
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C"}
		cmd.Stdin = input
		result, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s failed: %w: %s", binary, err, strings.TrimSpace(string(result)))
		}
		return nil
	}
	return fmt.Errorf("required system command %s is missing", binary)
}

func checkDocker(ctx context.Context, runner deploy.ExecRunner) error {
	if os.Getenv("DOCKER_HOST") != "" || os.Getenv("DOCKER_CONTEXT") != "" {
		return errors.New("server provisioning requires the local default Docker context")
	}
	name, err := runner.Output(ctx, "", os.Environ(), "docker", "context", "show")
	if err != nil {
		return err
	}
	if name != "default" {
		return errors.New("server provisioning requires the default Docker context")
	}
	endpoint, err := runner.Output(ctx, "", os.Environ(), "docker", "context", "inspect", "default", "--format", "{{.Endpoints.docker.Host}}")
	if err != nil {
		return err
	}
	if endpoint != "unix:///var/run/docker.sock" {
		return errors.New("server provisioning requires the local Docker socket")
	}
	if err := runner.Run(ctx, "", os.Environ(), "docker", "info"); err != nil {
		return err
	}
	return runner.Run(ctx, "", os.Environ(), "docker", "compose", "version")
}

// readPublicKey accepts a single unrestricted Ed25519 public key, not a
// private key, authorized_keys option, certificate or multiline input.
func readPublicKey(r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, 4097))
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(data))
	if len(data) > 4096 || strings.ContainsAny(line, "\r\n\x00") {
		return "", errors.New("expected one SSH Ed25519 public key")
	}
	fields := strings.Fields(line)
	if len(fields) < 2 || fields[0] != "ssh-ed25519" {
		return "", errors.New("expected one SSH Ed25519 public key")
	}
	wire, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil || len(wire) != 51 ||
		binary.BigEndian.Uint32(wire[:4]) != 11 || string(wire[4:15]) != "ssh-ed25519" ||
		binary.BigEndian.Uint32(wire[15:19]) != 32 {
		return "", errors.New("invalid Ed25519 public key encoding")
	}
	return fields[0] + " " + base64.StdEncoding.EncodeToString(wire), nil
}

func authorize(home, key string) error {
	if err := directory(home, false); err != nil {
		return err
	}
	ssh := filepath.Join(home, ".ssh")
	if err := directory(ssh, true); err != nil {
		return err
	}
	unlock, err := lockDirectory(ssh)
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(ssh, "authorized_keys")
	old, err := readPrivateFile(path)
	if err != nil {
		return err
	}
	// Exactly one managed key is reconciled. Independent authorizations are
    // preserved, and a restricted/unmanaged copy is never bypassed.
    const marker="bluegreen-managed-ci"
    next:=[]string{}
    managed:=0
    for _,line:=range strings.Split(strings.TrimSuffix(string(old),"\n"),"\n"){
        if line==""{continue}
        fields:=strings.Fields(line)
        if len(fields)==3&&fields[0]=="ssh-ed25519"&&fields[2]==marker{
            managed++
            if managed>1{return errors.New("multiple managed CI authorizations")}
            if _,err:=readPublicKey(strings.NewReader(line));err!=nil{return err}
            continue
        }
        for i:=0;i+1<len(fields)&&!strings.HasPrefix(fields[0],"#");i++{
            if fields[i]+" "+fields[i+1]==key{return errors.New("CI key is already independently authorized; refusing to bypass its policy")}
        }
        next=append(next,line)
    }
    next=append(next,key+" "+marker)
    content:=[]byte(strings.Join(next,"\n")+"\n")
    if bytes.Equal(content,old){return nil}
    return writePrivateFile(path,content)
}

// prepareHostEdge is the only provisioning entry point for shared Edge.
func prepareHostEdge(ctx context.Context,home string,settings map[string]string,runner edge.Runner)error{
    base,err:=prepareBase(home,true)
    if err!=nil{return err}
    unlock,err:=lockDirectory(base)
    if err!=nil{return err}
    defer unlock()
    root:=filepath.Join(base,"edge")
    if err:=directory(root,true);err!=nil{return err}
    return (edge.Manager{Root:root,Runner:runner}).PrepareHost(ctx,settings)
}

// prepareProject copies the established host contract. It never creates or
// reconciles Edge and cannot supply host-level overrides.
func prepareProject(home,name string)(string,error){
    if name==""||name=="edge"||name=="bluegreen-openbao"{return "",errors.New("invalid or reserved project identifier")}
    if err:=(config.Document{Version:1,Project:name}).Validate(false);err!=nil{return "",err}
    base,err:=prepareBase(home,false)
    if err!=nil{return "",fmt.Errorf("shared Edge is not configured: %w",err)}
    unlock,err:=lockDirectory(base)
    if err!=nil{return "",err}
    defer unlock()
    edgeRoot:=filepath.Join(base,"edge")
    if err:=directory(edgeRoot,false);err!=nil{return "",fmt.Errorf("shared Edge is not configured: %w",err)}
    manager:=edge.Manager{Root:edgeRoot}
    if _,err:=manager.Network();err!=nil{return "",err}
    root:=filepath.Join(base,name)
    if err:=directory(root,true);err!=nil{return "",err}
    if err:=manager.PrepareProject(filepath.Join(root,".env"));err!=nil{return "",err}
    return root,nil
}

func directory(path string, create bool) error {
	if create {
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return fmt.Errorf("unsafe directory %s", path)
	}
	return nil
}

func lockDirectory(path string) (func(), error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

func readPrivateFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() > 1<<20 {
		return nil, fmt.Errorf("unsafe existing file %s", path)
	}
	return os.ReadFile(path)
}

func writePrivateFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".bluegreen-private-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func prepareBase(home string,create bool)(string,error){
	if err := directory(home, false); err != nil {
		return "", err
	}
	base := home
	for _, part := range []string{".local", "share", "docker-blue-green"} {
		base = filepath.Join(base, part)
		if err := directory(base, create); err != nil {
			return "", err
		}
	}
	return base,nil
}
