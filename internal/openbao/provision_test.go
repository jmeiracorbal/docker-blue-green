package openbao

import (
    "strings"
    "testing"
)

func TestRenderProjectProxy(t *testing.T) {
    p := proxyProvision{
        Project: "project-a", ServerURL: "https://openbao.internal:8200",
        DeployUser: "deploy-a",
    }
    cfg, unit, err := renderProxy(p, "/usr/local/bin/bao", 1234)
    if err != nil { t.Fatal(err) }
    for _, want := range []string{
        `address = "/run/bluegreen/project-a/openbao.sock"`,
        `address = "https://openbao.internal:8200"`,
        `use_auto_auth_token = "force"`,
        "remove_secret_id_file_after_reading = false",
        `socket_mode = "0600"`,
        `socket_user = "deploy-a"`,
        `socket_group = "1234"`,
    } {
        if !strings.Contains(cfg, want) { t.Errorf("config is missing %q", want) }
    }
    for _, want := range []string{"Type=exec", "User=deploy-a", "Environment=HOME=/etc/bluegreen/openbao/project-a", "Environment=BAO_CONFIG_PATH=/dev/null", "Environment=BAO_TOKEN_PATH=/dev/null", "UnsetEnvironment=BAO_TOKEN VAULT_TOKEN", "ProtectHome=true", "RuntimeDirectory=bluegreen/project-a", "UMask=0077", "NoNewPrivileges=yes"} {
        if !strings.Contains(unit, want) { t.Errorf("unit is missing %q", want) }
    }
    if !strings.Contains(cfg, `role_id_file_path = "/etc/bluegreen/openbao/project-a/role_id"`) ||
        !strings.Contains(cfg, `secret_id_file_path = "/etc/bluegreen/openbao/project-a/secret_id"`) {
        t.Error("proxy does not use enrolled identity paths")
    }
}

func TestRejectUnsafeProxySetup(t *testing.T) {
    valid := proxyProvision{
        Project:"project-a", ServerURL:"https://bao.internal",
        DeployUser:"deploy",
    }
    tests := []proxyProvision{
        {Project:"../escape", ServerURL:valid.ServerURL, DeployUser:valid.DeployUser},
        {Project:valid.Project, ServerURL:"http://bao.internal", DeployUser:valid.DeployUser},
        {Project:valid.Project, ServerURL:"https://user:password@bao.internal", DeployUser:valid.DeployUser},
        {Project:valid.Project, ServerURL:valid.ServerURL, DeployUser:"deploy;rm -rf /"},
    }
    for _, p := range tests {
        if err := validateProvision(p); err == nil { t.Errorf("unsafe proxy configuration allowed: %+v", p) }
    }
    if _, _, err := renderProxy(valid, "relative/bao", 1234); err == nil { t.Fatal("accepted relative executable") }
}

func TestRenderReconciliationTimer(t *testing.T) {
    p := proxyProvision{
        Project:"myapp",ServerURL:"https://openbao.internal",
        DeployUser:"deploy",
    }
    unit,timer,err:=renderReconciler(p,"/home/deploy")
    if err!=nil{t.Fatal(err)}
    for _,want:=range []string{
        "User=deploy",
        "secrets reconcile --project myapp",
        "ExecStart=/usr/local/bin/bluegreen secrets reconcile",
        "--env-file /home/deploy/.local/share/docker-blue-green/myapp/.env",
        "ConditionPathExists=/usr/local/bin/bluegreen",
        "ConditionPathExists=/home/deploy/.local/share/docker-blue-green/myapp/.env",
    }{
        if !strings.Contains(unit,want){t.Errorf("unit missing %q",want)}
    }
    if !strings.Contains(timer,"OnCalendar=*:0/5") || !strings.Contains(timer,"bluegreen-secrets-myapp.service") {
        t.Fatalf("invalid timer: %s",timer)
    }
    if _,_,err:=renderReconciler(p,"relative/home");err==nil {t.Fatal("accepted relative home")}
}
