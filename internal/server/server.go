// Package server provisions a Linux deployment account and project directories.
// The root operation delegates all home-directory writes to the selected user.
package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"flag"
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
	"github.com/jmeiracorbal/docker-blue-green/internal/openbao"
)

var accountPattern = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,30}$`)

func Run(ctx context.Context, args []string, input io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: bluegreen server setup|project|authorize|openbao")
	}
	switch args[0] {
	case "openbao":
		if len(args)>1 && args[1]=="bootstrap" {
			flags:=flag.NewFlagSet("server openbao bootstrap",flag.ContinueOnError)
			flags.SetOutput(out)
			project:=flags.String("project","","project identifier")
			account:=flags.String("user","","deployment user")
			external:=flags.String("external-openbao","","existing HTTPS OpenBao origin")
			recovery:=flags.String("recovery-file","","administrator-managed recovery bundle")
			token:=flags.String("admin-token-file","","protected OpenBao administration token file")
			if err:=flags.Parse(args[2:]);err!=nil{return err}
			if flags.NArg()!=0||*project==""||*account==""||((*recovery=="")==(*token=="")){return errors.New("usage: sudo bluegreen server openbao bootstrap --project NAME --user NAME (--recovery-file FILE | --admin-token-file FILE) [--external-openbao HTTPS_ORIGIN]")}
			if *external!="" && *recovery!=""{return errors.New("external OpenBao requires an administrator token file")}
			cfg,health,err:=openbao.PrepareHost(ctx,*external)
			if err!=nil{return err}
			if cfg.Mode=="managed" {
				if !health.Initialized {
					if *recovery==""{return errors.New("new managed OpenBao requires a protected recovery destination")}
					if err:=openbao.InitializeManaged(ctx,*recovery);err!=nil{return err}
				}else if health.Sealed {
					if *recovery==""{return errors.New("sealed managed OpenBao requires the administrator recovery material")}
					if err:=openbao.UnsealManaged(ctx,*recovery);err!=nil{return err}
				}
			}
			if err:=openbao.EnrollProject(ctx,openbao.ProjectEnrollment{Project:*project,DeployUser:*account,RecoveryFile:*recovery,AdminTokenFile:*token});err!=nil{return err}
			_,err=fmt.Fprintln(out,"OpenBao initialized and project identities provisioned.")
			return err
		}
		if len(args)>1 && args[1]=="enroll" {
			flags:=flag.NewFlagSet("server openbao enroll",flag.ContinueOnError)
			flags.SetOutput(out)
			project:=flags.String("project","","project identifier")
			account:=flags.String("user","","deployment user")
			recovery:=flags.String("recovery-file","","administrator-managed recovery bundle")
			token:=flags.String("admin-token-file","","protected OpenBao administration token file")
			if err:=flags.Parse(args[2:]);err!=nil{return err}
			if flags.NArg()!=0||*project==""||*account==""{return errors.New("usage: sudo bluegreen server openbao enroll --project NAME --user NAME (--recovery-file FILE | --admin-token-file FILE)")}
			if err:=openbao.EnrollProject(ctx,openbao.ProjectEnrollment{Project:*project,DeployUser:*account,RecoveryFile:*recovery,AdminTokenFile:*token});err!=nil{return err}
			_,err:=fmt.Fprintln(out,"OpenBao project identities and read-only proxy provisioned.")
			return err
		}
		if len(args)>1 && (args[1]=="initialize" || args[1]=="unseal") {
			action:=args[1]
			flags:=flag.NewFlagSet("server openbao "+action,flag.ContinueOnError)
			flags.SetOutput(out)
			recovery:=flags.String("recovery-file","","absolute path to protected administrator recovery file")
			if err:=flags.Parse(args[2:]);err!=nil{return err}
			if flags.NArg()!=0||*recovery==""{return fmt.Errorf("usage: sudo bluegreen server openbao %s --recovery-file FILE",action)}
			var err error
			if action=="initialize"{err=openbao.InitializeManaged(ctx,*recovery)}else{err=openbao.UnsealManaged(ctx,*recovery)}
			if err!=nil{return err}
			_,err=fmt.Fprintln(out,"Managed OpenBao initialized and unsealed. Keep recovery material under administrator custody.")
			return err
		}
		flags := flag.NewFlagSet("server openbao", flag.ContinueOnError)
		flags.SetOutput(out)
		external := flags.String("external-openbao", "", "existing HTTPS OpenBao origin")
		if err := flags.Parse(args[1:]); err != nil { return err }
		if flags.NArg() != 0 { return errors.New("usage: sudo bluegreen server openbao [--external-openbao HTTPS_ORIGIN]") }
		cfg, health, err := openbao.PrepareHost(ctx, *external)
		if err != nil { return err }
		_, err = fmt.Fprintf(out, "OpenBao %s: %s (initialized=%t, sealed=%t)\n", cfg.Mode, cfg.Origin, health.Initialized, health.Sealed)
		return err
	case "setup":
		flags := flag.NewFlagSet("server setup", flag.ContinueOnError)
		flags.SetOutput(out)
		name := flags.String("user", "", "dedicated Linux deployment account")
		keyPath := flags.String("public-key-file", "", "CI SSH Ed25519 public key file")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || !accountPattern.MatchString(*name) || *name == "root" || *keyPath == "" {
			return errors.New("usage: sudo bluegreen server setup --user NAME --public-key-file FILE")
		}
		return setup(ctx, *name, *keyPath, out)
	case "authorize":
		if len(args) != 1 {
			return errors.New("usage: bluegreen server authorize (public key on stdin)")
		}
		home, err := currentHome()
		if err != nil {
			return err
		}
		key, err := readPublicKey(input)
		if err != nil {
			return err
		}
		return authorize(home, key)
	case "project":
		flags := flag.NewFlagSet("server project", flag.ContinueOnError)
		flags.SetOutput(out)
		name := flags.String("project", "", "project identifier from deploy/bluegreen.yml")
		email := flags.String("acme-email", "", "shared Edge ACME email (required on a new host)")
		network := flags.String("network", "", "shared Edge network")
		image := flags.String("caddy-image", "", "shared Edge Caddy image")
		httpPort := flags.String("http-port", "", "shared Edge HTTP bind")
		httpsPort := flags.String("https-port", "", "shared Edge HTTPS bind")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || *name == "" {
			return errors.New("usage: bluegreen server project --project NAME [--acme-email EMAIL]")
		}
		home, err := currentHome()
		if err != nil {
			return err
		}
		requested := map[string]string{}
		for k, v := range map[string]string{
			"CADDY_ACME_EMAIL": *email, "DEPLOY_NETWORK": *network,
			"CADDY_IMAGE": *image, "HTTP_PORT": *httpPort, "HTTPS_PORT": *httpsPort,
		} {
			if v != "" {
				requested[k] = v
			}
		}
		runner := deploy.ExecRunner{}
		if err := checkDocker(ctx, runner); err != nil {
			return err
		}
		path, err := prepareProject(ctx, home, *name, requested, runner)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, path)
		return err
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

func setup(ctx context.Context, name, keyPath string, out io.Writer) error {
	if os.Geteuid() != 0 {
		return errors.New("server setup requires root")
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("SSH public key must be a regular file")
	}
	f, err := os.Open(keyPath)
	if err != nil {
		return err
	}
	defer f.Close()
	key, err := readPublicKey(f)
	if err != nil {
		return err
	}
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
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	// Never write user-controlled files with root privileges.
	if err := systemCommand(ctx, strings.NewReader(key+"\n"), "runuser", "-u", name, "--", executable, "server", "authorize"); err != nil {
		return err
	}
	if err := systemCommand(ctx, nil, "runuser", "-u", name, "--", "docker", "--context", "default", "info"); err != nil {
		return err
	}
	if err := systemCommand(ctx, nil, "runuser", "-u", name, "--", "docker", "--context", "default", "compose", "version"); err != nil {
		return err
	}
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
	// Do not append a second, unrestricted copy of a key that already has
	// options or restrictions in the user's authorized_keys file.
	for _, line := range strings.Split(string(old), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		for i := 0; i+1 < len(fields); i++ {
			if fields[i]+" "+fields[i+1] == key {
				return nil
			}
		}
	}
	var next bytes.Buffer
	next.Write(old)
	if len(old) > 0 && old[len(old)-1] != '\n' {
		next.WriteByte('\n')
	}
	next.WriteString(key+"\n")
	return writePrivateFile(path, next.Bytes())
}

func prepareProject(ctx context.Context, home, name string, settings map[string]string, runner edge.Runner) (string, error) {
	if name == "" || name == "edge" {
		return "", errors.New("invalid or reserved project identifier")
	}
	if err := (config.Document{Version: 1, Project: name}).Validate(false); err != nil {
		return "", err
	}
	if err := directory(home, false); err != nil {
		return "", err
	}
	base := home
	for _, part := range []string{".local", "share", "docker-blue-green"} {
		base = filepath.Join(base, part)
		if err := directory(base, true); err != nil {
			return "", err
		}
	}
	unlock, err := lockDirectory(base)
	if err != nil {
		return "", err
	}
	defer unlock()
	root := filepath.Join(base, name)
	if err := directory(root, true); err != nil {
		return "", err
	}
	edgeRoot := edge.Root(root)
	if info, err := os.Lstat(edgeRoot); err == nil {
		if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			return "", errors.New("unsafe existing shared Edge directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	manager := edge.Manager{Root: edgeRoot, Runner: runner}
	if err := manager.PrepareProject(ctx, filepath.Join(root, ".env"), settings); err != nil {
		return "", err
	}
	return root, nil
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
	f, err := os.CreateTemp(filepath.Dir(path), ".authorized-keys-")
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
