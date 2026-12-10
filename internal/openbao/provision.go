package openbao

import (
    "context"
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

    "github.com/jmeiracorbal/docker-blue-green/templates"
)

// ProxyProvision contains only infrastructure settings. AppRole credentials are
// read from existing administrator-provisioned files, never passed as CLI flags.
type ProxyProvision struct {
    Project string
    ServerURL string
    DeployUser string
    RoleIDFile string
    SecretIDFile string
}

var identityPattern = regexp.MustCompile(`^[A-Za-z0-9-]{8,128}$`)

func ValidateProvision(p ProxyProvision) error {
    if !projectName.MatchString(p.Project) { return errors.New("invalid project name") }
    if err := ValidateOrigin(p.ServerURL); err != nil { return err }
    if p.DeployUser == "" || strings.ContainsAny(p.DeployUser, "/: \t\n") { return errors.New("deployment user is required") }
    if p.RoleIDFile == "" || p.SecretIDFile == "" || p.RoleIDFile == p.SecretIDFile {
        return errors.New("existing AppRole role ID and secret ID files are required")
    }
    return nil
}

func readIdentity(path string) ([]byte, error) {
    info, err := os.Lstat(path)
    if err != nil { return nil, fmt.Errorf("read AppRole credential: %w", err) }
    if !info.Mode().IsRegular() || info.Mode().Perm() & 0007 != 0 {
        return nil, errors.New("AppRole credential must be a regular file and must not be world-accessible")
    }
    f, err := os.Open(path)
    if err != nil { return nil, err }
    defer f.Close()
    b, err := io.ReadAll(io.LimitReader(f, 256))
    if err != nil { return nil, err }
    b = []byte(strings.TrimSpace(string(b)))
    if !identityPattern.Match(b) { return nil, errors.New("invalid AppRole identifier file") }
    return b, nil
}

// RenderProxy renders one isolated systemd-managed proxy configuration.
// The proxy uses its own AppRole identity; application containers never see it.
func RenderProxy(p ProxyProvision, executable string, groupID int) (string, string, error) {
    if err := ValidateProvision(p); err != nil { return "", "", err }
    if !filepath.IsAbs(executable) || strings.ContainsAny(executable, "\n\r") { return "", "", errors.New("invalid OpenBao executable path") }
    if groupID < 0 { return "", "", errors.New("invalid deployment group") }
    configDir := "/etc/bluegreen/openbao/" + p.Project
    socket, _ := ProxySocketPath(p.Project)
    caSetting := ""
    if p.ServerURL == ManagedOrigin { caSetting = fmt.Sprintf("  ca_cert = %q\n",configDir+"/ca.pem") }
    cfg := fmt.Sprintf(templates.MustString("openbao/proxy.hcl.tmpl"), p.ServerURL, caSetting, configDir+"/role_id", configDir+"/secret_id", socket, p.DeployUser, strconv.Itoa(groupID))
    unit := fmt.Sprintf(templates.MustString("openbao/proxy.service.tmpl"), p.Project, p.DeployUser, executable, configDir, configDir, p.Project)
    return cfg, unit, nil
}

// RenderReconciler checks only the release currently active on this host.
func RenderReconciler(p ProxyProvision, home string) (string, string, error) {
    if err := ValidateProvision(p); err != nil { return "", "", err }
    if !filepath.IsAbs(home) || !regexp.MustCompile(`^[A-Za-z0-9/_.-]+$`).MatchString(home) {
        return "", "", errors.New("unsupported deployment account home directory")
    }
    root := filepath.Join(home, ".local", "share", "docker-blue-green", p.Project)
    service := fmt.Sprintf(templates.MustString("openbao/reconcile.service.tmpl"), p.Project, p.Project, p.Project, root, root, root, p.DeployUser, p.Project, root)
    timer := fmt.Sprintf(templates.MustString("openbao/reconcile.timer.tmpl"), p.Project, p.Project)
    return service, timer, nil
}

// ProvisionProxy sets up a project-specific Linux systemd unit. The OpenBao
// server, AppRole and its strictly scoped policy must exist beforehand.
func ProvisionProxy(p ProxyProvision) error {
    if err := ValidateProvision(p); err != nil { return err }
    if os.Geteuid() != 0 { return errors.New("proxy setup requires root privileges (sudo)") }
    if _, err := os.Stat("/run/systemd/system"); err != nil { return errors.New("systemd is required to manage OpenBao Proxy") }
    executable, err := installProxyExecutable(context.Background())
    if err != nil { return err }
    account, err := user.Lookup(p.DeployUser)
    if err != nil { return fmt.Errorf("deployment user does not exist: %w", err) }
    uid, err := strconv.Atoi(account.Uid)
    if err != nil || uid < 1000 || uid == 65534 { return errors.New("invalid deployment account") }
    gid, err := strconv.Atoi(account.Gid)
    if err != nil || gid < 0 { return errors.New("invalid deployment group") }
    reconcileUnit, reconcileTimer, err := RenderReconciler(p, account.HomeDir)
    if err != nil { return err }
    role, err := readIdentity(p.RoleIDFile)
    if err != nil { return err }
    secret, err := readIdentity(p.SecretIDFile)
    if err != nil { return err }
    cfg, unit, err := RenderProxy(p, executable, gid)
    if err != nil { return err }
    configDir := "/etc/bluegreen/openbao/" + p.Project
    unitFile := "/etc/systemd/system/bluegreen-openbao-" + p.Project + ".service"
    reconcileUnitFile := "/etc/systemd/system/bluegreen-secrets-" + p.Project + ".service"
    reconcileTimerFile := "/etc/systemd/system/bluegreen-secrets-" + p.Project + ".timer"
    content := []struct{ path string; value []byte; mode os.FileMode }{
        {configDir+"/role_id", role, 0640},
        {configDir+"/secret_id", secret, 0640},
        {configDir+"/proxy.hcl", []byte(cfg), 0640},
        {unitFile, []byte(unit), 0644},
        {reconcileUnitFile, []byte(reconcileUnit), 0644},
        {reconcileTimerFile, []byte(reconcileTimer), 0644},
    }
    if p.ServerURL==ManagedOrigin {
        ca,err:=ensureHostTLS(managedRoot)
        if err!=nil{return err}
        content=append(content,struct{path string;value []byte;mode os.FileMode}{configDir+"/ca.pem",ca,0640})
    }
    // Enrollment and the proxy share the same directory and file contract.
    // Never repair permissions or ownership on existing paths implicitly.
    if err := ensureRootParent("/etc/bluegreen"); err != nil { return err }
    if err := ensureHostDir("/etc/bluegreen/openbao", 0755, 0, 0); err != nil { return err }
    if err := ensureHostDir(configDir, 0750, 0, gid); err != nil { return err }
    for _, f := range content {
        ownerGroup := 0
        if filepath.Dir(f.path) == configDir { ownerGroup = gid }
        if err := writeHostFile(f.path, f.value, f.mode, 0, ownerGroup); err != nil { return err }
    }
    proxyUnit := "bluegreen-openbao-"+p.Project+".service"
    timerUnit := "bluegreen-secrets-"+p.Project+".timer"
    if err := runSystemctl("daemon-reload"); err != nil { return err }
    if err := runSystemctl("enable", "--now", proxyUnit); err != nil { return err }
    // A successful systemctl start is not evidence that OpenBao parsed its
    // configuration, opened its socket, and completed project auto-auth.
    if err := waitProxyReady(context.Background(), p.Project, uid, gid); err != nil {
        return fmt.Errorf("%w; %s", err, unitState(proxyUnit))
    }
    if err := runSystemctl("enable", "--now", timerUnit); err != nil { return err }
    if err := runSystemctl("is-active", "--quiet", timerUnit); err != nil {
        return fmt.Errorf("%w; %s", err, unitState(timerUnit))
    }
    return nil
}


func runSystemctl(args ...string) error {
    cmd := exec.Command("/usr/bin/systemctl", args...)
    output, err := cmd.CombinedOutput()
    if err != nil {
        return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
    }
    return nil
}

// Include only systemd state fields, never process environments or responses
// containing OpenBao tokens.
func unitState(unit string) string {
    out, err := exec.Command("/usr/bin/systemctl", "show", "--property=ActiveState,SubState,Result,ExecMainCode,ExecMainStatus,NRestarts", unit).Output()
    if err != nil { return unit + ": state unavailable" }
    return unit + ": " + strings.Join(strings.Fields(string(out)), " ")
}
