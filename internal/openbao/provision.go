package openbao

import (
    "context"
    "errors"
    "fmt"
    "os"
    "os/exec"
    "os/user"
    "path/filepath"
    "regexp"
    "strconv"
    "strings"

    "github.com/jmeiracorbal/docker-blue-green/templates"
)

// proxyProvision is derived exclusively from the host's recorded enrollment.
type proxyProvision struct {
    Project string
    ServerURL string
    DeployUser string
}

var identityPattern = regexp.MustCompile(`^[A-Za-z0-9-]{8,128}$`)

func validateProvision(p proxyProvision) error {
    if !projectName.MatchString(p.Project) { return errors.New("invalid project name") }
    if err := ValidateOrigin(p.ServerURL); err != nil { return err }
    if p.DeployUser == "" || strings.ContainsAny(p.DeployUser, "/: \t\n") { return errors.New("deployment user is required") }

    return nil
}

// renderProxy renders one isolated systemd-managed proxy configuration.
// The proxy uses its own AppRole identity; application containers never see it.
func renderProxy(p proxyProvision, executable string, groupID int) (string, string, error) {
    if err := validateProvision(p); err != nil { return "", "", err }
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

// renderReconciler checks only the release currently active on this host.
func renderReconciler(p proxyProvision, home string) (string, string, error) {
    if err := validateProvision(p); err != nil { return "", "", err }
    if !filepath.IsAbs(home) || !regexp.MustCompile(`^[A-Za-z0-9/_.-]+$`).MatchString(home) {
        return "", "", errors.New("unsupported deployment account home directory")
    }
    root := filepath.Join(home, ".local", "share", "docker-blue-green", p.Project)
    service := fmt.Sprintf(templates.MustString("openbao/reconcile.service.tmpl"), p.Project, p.Project, p.Project, root, root, root, p.DeployUser, p.Project, root, root)
    timer := fmt.Sprintf(templates.MustString("openbao/reconcile.timer.tmpl"), p.Project, p.Project)
    return service, timer, nil
}

// provisionProxy publishes the enrolled identity and starts its runtime units.
// The host enrollment is the only provisioning authority.
func provisionProxy(ctx context.Context, cfg HostConfig, state projectEnrollmentState, uid, gid int) error {
    p:=proxyProvision{Project:state.Project,ServerURL:cfg.Origin,DeployUser:state.DeployUser}
    if err := validateProvision(p); err != nil { return err }
    if os.Geteuid() != 0 { return errors.New("proxy setup requires root privileges (sudo)") }
    if _, err := os.Stat("/run/systemd/system"); err != nil { return errors.New("systemd is required to manage OpenBao Proxy") }
    executable, err := installProxyExecutable(ctx)
    if err != nil { return err }
    account, err := user.Lookup(p.DeployUser)
    if err != nil { return fmt.Errorf("deployment user does not exist: %w", err) }
    reconcileUnit, reconcileTimer, err := renderReconciler(p, account.HomeDir)
    if err != nil { return err }
    proxyConfig, unit, err := renderProxy(p, executable, gid)
    if err != nil { return err }
    configDir := "/etc/bluegreen/openbao/" + p.Project
    unitFile := "/etc/systemd/system/bluegreen-openbao-" + p.Project + ".service"
    reconcileUnitFile := "/etc/systemd/system/bluegreen-secrets-" + p.Project + ".service"
    reconcileTimerFile := "/etc/systemd/system/bluegreen-secrets-" + p.Project + ".timer"
    content := []struct{ path string; value []byte; mode os.FileMode }{
        {configDir+"/proxy.hcl", []byte(proxyConfig), 0640},
        {unitFile, []byte(unit), 0644},
        {reconcileUnitFile, []byte(reconcileUnit), 0644},
        {reconcileTimerFile, []byte(reconcileTimer), 0644},
    }
    if err := publishProjectIdentities(cfg,state,gid); err != nil { return err }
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
    if err := waitProxyReady(ctx, p.Project, uid, gid); err != nil {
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
