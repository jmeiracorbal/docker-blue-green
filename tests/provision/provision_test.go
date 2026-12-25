//go:build provision

// Package provision is the full installer acceptance test. It installs a
// whole Blue-Green server on the machine it runs on, so it only runs on a
// disposable GitHub-hosted runner:
//
//	go test -tags provision -count=1 -timeout 18m -v ./tests/provision
//
// The version under test is not published, so the production installer runs
// under installer-harness.sh, which only replaces the release download.
package provision

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func newHost(t *testing.T) *host {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" {
		t.Fatal("This test requires a disposable GitHub-hosted runner")
	}
	if os.Geteuid() == 0 || os.Getenv("SSH_CONNECTION") != "" {
		t.Fatal("Run as the runner user, not as root and not over SSH")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	account := "bluegreen-provision-ci"
	home := "/home/" + account
	return &host{
		t: t, root: root, harness: filepath.Join(root, "tests/provision/installer-harness.sh"),
		account: account, binary: "/usr/local/bin/bluegreen",
		home: home, base: home + "/.local/share/docker-blue-green",
		version: "v0.0.0-ci", baoRoot: "/var/lib/bluegreen/openbao",
		// A hosted runner may already use 80 or 443, and this test needs the
		// Edge only to be published and reachable, so it runs on high ports.
		// A real server keeps the defaults; the unit tests cover them.
		httpPort: "18080", httpsPort: "18443",
	}
}

func TestProvision(t *testing.T) {
	h := newHost(t)
	h.preflight()
	t.Cleanup(h.cleanup)
	h.resetRunner()
	h.prepareRelease()
	h.corruptBinary()
	h.interruptedInstall()
	h.managedOpenBao()
	h.reinstall()
	h.publicEndpoint()
	h.enrollmentAndImport()
	h.reconcile()
	h.rollbackOnConflict()
	h.layout()
	h.legacyOperations()
	h.sshAccess()
	h.noImplicitUpgrade()
}

// preflight refuses to run where something real could be overwritten.
func (h *host) preflight() {
	h.section("preflight")
	if _, _, err := execute(command{}, "getent", "passwd", h.account); err == nil {
		h.t.Fatal("Refusing to overwrite an existing account")
	}
	if _, err := os.Lstat(h.binary); err == nil {
		h.t.Fatal("Refusing to overwrite an existing engine")
	}
	for _, path := range []string{h.baoRoot, "/etc/bluegreen/openbao-host", "/etc/bluegreen/server.json"} {
		h.require(!h.exists(path), "Refusing to overwrite an existing engine: %s", path)
	}
	if _, err := exec.LookPath("docker"); err == nil {
		containers := strings.TrimSpace(h.run("docker", "ps", "-aq"))
		volumes := strings.TrimSpace(h.run("docker", "volume", "ls", "-q"))
		h.require(containers == "" && volumes == "", "Refusing to reset a runner with containers or volumes")
	}
	tmp, err := os.MkdirTemp(os.Getenv("RUNNER_TEMP"), "bluegreen-provision.")
	h.require(err == nil, "temporary directory: %v", err)
	h.tmp = tmp
	h.recoveryDir = strings.TrimSpace(h.sudo("mktemp", "-d", "/root/bluegreen-recovery-ci.XXXXXXXX"))
	h.recovery = h.recoveryDir + "/recovery.json"
	hosts, err := os.ReadFile("/etc/hosts")
	h.require(err == nil, "read hosts: %v", err)
	h.require(os.WriteFile(filepath.Join(h.tmp, "hosts.original"), hosts, 0o600) == nil, "save hosts")
}

// resetRunner removes the Docker and OpenSSH the runner image ships, to
// exercise the real APT bootstrap. No user or production server runs this.
func (h *host) resetRunner() {
	h.section("reset runner to a clean machine")
	h.sudoWith(command{stdin: "\n127.0.0.1 bao.localhost renamed.localhost conflict.localhost\n"}, "tee", "-a", "/etc/hosts")
	for _, service := range []string{"docker.socket", "docker.service", "containerd.service", "ssh.socket", "ssh.service"} {
		state, _, _ := execute(command{}, "systemctl", "show", "-p", "LoadState", "--value", service)
		if strings.TrimSpace(state) == "loaded" {
			h.sudo("systemctl", "stop", service)
		}
	}
	var packages []string
	for _, pkg := range strings.Fields("docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin docker-ce-rootless-extras docker.io docker-compose docker-compose-v2 docker-doc docker-buildx podman-docker containerd runc moby-engine moby-cli moby-containerd moby-runc moby-buildx moby-compose openssh-server") {
		status, _, _ := execute(command{}, "dpkg-query", "-W", "-f=${db:Status-Status}", pkg)
		if strings.TrimSpace(status) == "installed" {
			packages = append(packages, pkg)
		}
	}
	if len(packages) > 0 {
		h.sudo(append([]string{"env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "purge", "-y"}, packages...)...)
	}
	h.sudo("rm", "-rf", "/var/lib/docker", "/var/lib/containerd")
	h.sudo("rm", "-f", "/etc/apt/sources.list.d/docker.list", "/etc/apt/sources.list.d/docker.sources", "/etc/apt/keyrings/docker.asc")
	_, err := exec.LookPath("docker")
	h.require(err != nil, "docker is still installed")
	h.require(!h.exists("/var/lib/docker") && !h.exists("/var/lib/containerd"), "Docker state was not removed")
	status, _, _ := execute(command{}, "dpkg-query", "-W", "-f=${db:Status-Status}", "openssh-server")
	h.require(strings.TrimSpace(status) != "installed", "openssh-server is still installed")
}

func (h *host) prepareRelease() {
	h.section("build the release under test")
	h.revision = strings.TrimSpace(h.runWith(command{dir: h.root}, "git", "rev-parse", "HEAD"))
	h.arch = strings.TrimSpace(h.run("dpkg", "--print-architecture"))
	h.asset = "bluegreen-linux-" + h.arch
	release := filepath.Join(h.tmp, "release")
	h.run("bash", filepath.Join(h.root, "scripts/build-release.sh"), h.version, release)
	h.run("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(h.tmp, "ci-key"))
	// Prepare a local consumer without declaring a backend before the server exists.
	consumer := filepath.Join(h.tmp, "consumer")
	h.require(os.Mkdir(consumer, 0o755) == nil, "create consumer")
	h.run(filepath.Join(release, h.asset), "init", "--dir", consumer)
	// The developer supplies the real service healthcheck and ingress contract,
	// and the publishable consumer needs an actual repository-local build context.
	compose, err := os.ReadFile(filepath.Join(h.root, "tests/fixtures/openbao-demo/deploy/compose.yml"))
	h.require(err == nil, "read compose fixture: %v", err)
	var lines []string
	for _, line := range strings.Split(string(compose), "\n") {
		lines = append(lines, line)
		if line == "  app:" {
			lines = append(lines, "    build: ..")
		}
	}
	h.require(os.WriteFile(filepath.Join(consumer, "deploy/compose.yml"), []byte(strings.Join(lines, "\n")), 0o644) == nil, "write compose")
	h.require(os.WriteFile(filepath.Join(consumer, "Dockerfile"), []byte("FROM scratch\n"), 0o644) == nil, "write Dockerfile")
	h.require(os.WriteFile(filepath.Join(h.tmp, "declaration.env"), []byte("APP_TOKEN=\n"), 0o644) == nil, "write declaration")
}

// corruptBinary must fail before packages are installed or accounts created.
func (h *host) corruptBinary() {
	h.section("a corrupt binary is rejected before any change")
	release, corrupt := filepath.Join(h.tmp, "release"), filepath.Join(h.tmp, "corrupt")
	h.run("cp", "-a", release, corrupt)
	file, err := os.OpenFile(filepath.Join(corrupt, h.asset), os.O_APPEND|os.O_WRONLY, 0)
	h.require(err == nil, "open copy: %v", err)
	_, err = file.WriteString("corrupt")
	h.require(err == nil && file.Close() == nil, "corrupt copy")
	h.expectError("Binary integrity check failed", h.installArgs(corrupt, h.version, "--acme-email", "ci@example.invalid")...)
	_, lookErr := exec.LookPath("docker")
	h.require(lookErr != nil, "docker was installed by a rejected installation")
	_, _, err = execute(command{}, "getent", "passwd", h.account)
	h.require(err != nil, "account was created by a rejected installation")
	_, err = os.Lstat(h.binary)
	h.require(os.IsNotExist(err), "binary was installed by a rejected installation")
}

// interruptedInstall stops the first provisioning at a real configuration
// boundary: packages, verified binary and account exist, Edge does not.
func (h *host) interruptedInstall() {
	h.section("interrupted first installation")
	release := filepath.Join(h.tmp, "release")
	h.expectError("Edge requires CADDY_ACME_EMAIL", h.installArgs(release, h.version)...)
	info, err := os.Stat(h.binary)
	h.require(err == nil && info.Mode()&0o111 != 0, "binary is not executable")
	h.expectError("configure the Blue-Green server before inviting projects", "sudo", h.binary, "server", "invite", "first")
	h.require(!h.exists(h.base+"/first"), "a project was prepared before configuration")
	h.expectError("run this command as the dedicated deployment account", "sudo", h.binary, "--internal-server-worker", "project", "forbidden")
	h.require(!h.exists(h.base+"/forbidden"), "the internal worker ran as root")
	h.run("docker", "--version")
	h.sudo("docker", "info")
	h.sudo(h.binary, "version", "--require-revision", h.revision)
	// The installer must validate SSH even on a socket-activated host, before
	// the first authenticated connection has started ssh.service.
	h.require(h.exists("/run/sshd"), "/run/sshd is missing")
	h.require(h.stat("%u", "/run/sshd") == "0", "/run/sshd is not owned by root")
	h.sudo("/usr/sbin/sshd", "-t")
	// Rerun the same installer against the partially prepared machine.
	h.install(release, h.version, "--acme-email", "ci@example.invalid")
	h.require(h.stat("%u:%a", h.binary) == "0:755", "unexpected binary ownership or mode")
	keys := h.home + "/.ssh/authorized_keys"
	h.require(h.stat("%U:%a", keys) == h.account+":600", "unexpected authorized_keys ownership or mode")
	h.require(strings.Count(h.cat(keys), "\n") == 1, "authorized_keys must hold exactly one key")
}

// managedOpenBao checks the default shared OpenBao: loopback, persistent
// Raft storage, a dedicated CA, initialized and unsealed with operator custody.
func (h *host) managedOpenBao() {
	h.section("managed OpenBao")
	baoID := strings.TrimSpace(h.baoCompose("ps", "-q", "openbao"))
	h.require(baoID != "", "OpenBao container is missing")
	var health struct {
		Initialized bool `json:"initialized"`
		Sealed      bool `json:"sealed"`
	}
	raw := h.sudo("curl", "--silent", "--show-error", "--cacert", h.baoRoot+"/tls/ca.pem", internalOrigin+"/v1/sys/health")
	h.require(json.Unmarshal([]byte(raw), &health) == nil && health.Initialized && !health.Sealed, "OpenBao is not initialized and unsealed: %s", raw)
	h.require(h.stat("%u:%a", h.recovery) == "0:600", "recovery material has unsafe permissions")
	h.require(!h.exists(h.base+"/first") && !h.exists("/etc/bluegreen/openbao-host/projects"), "projects exist before any invitation")
	first := h.invite("first")
	group := strings.TrimSpace(h.run("id", "-gn", h.account))
	h.require(h.stat("%u:%a", "/etc/bluegreen") == "0:755", "unexpected /etc/bluegreen permissions")
	h.require(h.stat("%u:%a", "/etc/bluegreen/openbao") == "0:755", "unexpected /etc/bluegreen/openbao permissions")
	h.require(h.stat("%u:%G:%a", "/etc/bluegreen/openbao/first") == "0:"+group+":750", "unexpected project directory permissions")
	h.require(h.stat("%u:%G:%a", "/etc/bluegreen/openbao/first/proxy.hcl") == "0:"+group+":640", "unexpected proxy configuration permissions")
	h.active("bluegreen-openbao-first.service")
	h.active("bluegreen-secrets-first.timer")
	h.require(h.stat("%U:%a", "/run/bluegreen/first/openbao.sock") == h.account+":600", "unexpected proxy socket ownership or mode")
	h.require(!h.exists("/etc/bluegreen/openbao/first/origin"), "origin file must not exist")
	h.require(len(h.cat("/etc/bluegreen/openbao/first/binding")) == 64, "binding must be 64 bytes")
	h.require(!h.exists("/etc/bluegreen/openbao/first/client_origin"), "client_origin file must not exist")
	h.require(!h.exists("/etc/bluegreen/openbao-host/authorization.json"), "host authorization file must not exist")
	h.asAccount("curl", "--silent", "--show-error", "--fail", "--unix-socket", "/run/bluegreen/first/openbao.sock", "http://openbao-proxy/v1/auth/token/lookup-self")
	h.require(strings.TrimSpace(h.sudo("docker", "port", baoID, "8200/tcp")) == "127.0.0.1:8200", "OpenBao must listen on loopback only")
	h.state = map[string]string{
		"bao_id": baoID, "bao_ca": h.sums(h.baoRoot + "/tls/ca.pem"), "first_code": first,
	}
}

// reinstall preserves actual existing configuration, credentials and binary.
func (h *host) reinstall() {
	h.section("repeated installation changes nothing")
	release := filepath.Join(h.tmp, "release")
	h.asAccount("sh", "-c", `printf "%s\n" APP_MODE=production >> "$1"`, "sh", h.base+"/first/.env")
	keys := h.home + "/.ssh/authorized_keys"
	before := h.sums(h.binary, h.base+"/first/.env", keys)
	h.install(release, h.version, "--acme-email", "ci@example.invalid")
	h.require(h.sums(h.binary, h.base+"/first/.env", keys) == before, "a repeated installation changed existing files")
	h.state["second_code"] = h.invite("second")
	h.require(strings.TrimSpace(h.baoCompose("ps", "-q", "openbao")) == h.state["bao_id"], "OpenBao container was recreated")
	h.require(h.sums(h.baoRoot+"/tls/ca.pem") == h.state["bao_ca"], "OpenBao CA changed")
	h.active("bluegreen-openbao-second.service")
}

// publicEndpoint verifies the Edge publishes the requested host ports and
// serves the .localhost test domain with Caddy's locally trusted CA.
func (h *host) publicEndpoint() {
	h.section("Edge public endpoint")
	edgeID := strings.TrimSpace(h.edgeCompose("ps", "-q", "caddy"))
	h.require(edgeID != "", "Edge container is missing")
	h.require(hasLineSuffix(h.sudo("docker", "port", edgeID, "80/tcp"), ":"+h.httpPort), "Edge does not publish HTTP on %s", h.httpPort)
	h.require(hasLineSuffix(h.sudo("docker", "port", edgeID, "443/tcp"), ":"+h.httpsPort), "Edge does not publish HTTPS on %s", h.httpsPort)
	h.publicCA = filepath.Join(h.tmp, "edge-ca.pem")
	rootCA := filepath.Join(h.tmp, "edge-ca.root.pem")
	url := "https://bao.localhost:" + h.httpsPort + "/v1/sys/health"
	var status int
	for attempt := 0; attempt < 30; attempt++ {
		_, _, copyErr := execute(command{}, "sudo", "docker", "cp", edgeID+":/data/caddy/pki/authorities/local/root.crt", rootCA)
		if copyErr == nil {
			_, _, installErr := execute(command{}, "sudo", "install", "-m", "0644", "-o", strconv.Itoa(os.Getuid()), "-g", strconv.Itoa(os.Getgid()), rootCA, h.publicCA)
			if installErr == nil {
				if code, ok := h.probe(url); ok {
					status = code
					break
				}
			}
		}
		time.Sleep(time.Second)
	}
	info, err := os.Stat(h.publicCA)
	h.require(err == nil && info.Size() > 0, "the Edge CA was not published")
	h.require(status == 404, "public health route answered %d, want 404", status)
}

func (h *host) enrollmentAndImport() {
	consumer := filepath.Join(h.tmp, "consumer")
	env := command{env: []string{"SSL_CERT_FILE=" + h.publicCA}}
	// Real one-use delivery and exact path validation, then import with no BAO credentials.
	h.enrollment(h.publicCA, map[string]string{"first": h.invite("first"), "second": h.state["second_code"]})

	h.section("connect a project with its invitation and import secrets")
	connect := func(code string, args ...string) (string, error) {
		c := env
		c.stdin = code + "\n"
		_, combined, err := execute(c, append([]string{h.binary}, args...)...)
		return combined, err
	}
	out, err := connect(h.state["first_code"], "configure", "--dir", consumer, "--project", "first",
		"--host", "app.localhost", "--service", "app", "--port", "80",
		"--registry-host", "ghcr.io", "--registry-repository", "ci/first", "--registry-username", "ci",
		"--connect", "--env-file", filepath.Join(h.tmp, "declaration.env"), "--env-service", "app")
	h.require(err == nil, "configure with the invitation failed: %v\n%s", err, out)
	h.run(h.binary, "config", "check", "--dir", consumer)
	contract := filepath.Join(consumer, "deploy/bluegreen.yml")
	original, err := os.ReadFile(contract)
	h.require(err == nil, "read contract: %v", err)
	_, err = connect(h.state["first_code"], "configure", "--dir", consumer, "--connect")
	h.require(err != nil, "Invitation was reusable")
	h.require(os.WriteFile(filepath.Join(h.tmp, "selected.env"), []byte("APP_TOKEN=fixture-https-import\n"), 0o644) == nil, "write selected env")
	h.importSecrets(env, consumer)
	h.requireSameContract(contract, original)
	socket := []string{"curl", "--silent", "--show-error", "--fail", "--unix-socket", "/run/bluegreen/first/openbao.sock"}
	h.asAccount(append(socket, "http://openbao-proxy/v1/kv/data/projects/first/env/app")...)
	_, err = os.Stat(filepath.Join(consumer, ".env"))
	h.require(os.IsNotExist(err), "the consumer received a .env file")
	// Project registration has already verified authenticated readiness. Both
	// seeded objects must be readable through the real project's private socket.
	h.asAccount(append(socket, "http://openbao-proxy/v1/kv/data/projects/first/env/backend")...)
	h.state["contract"] = string(original)
}

func (h *host) importSecrets(env command, consumer string) {
	env.stdin = "yes\n"
	h.runWith(env, h.binary, "secrets", "import", "--dir", consumer, "--env-file", filepath.Join(h.tmp, "selected.env"))
}

func (h *host) requireSameContract(path string, want []byte) {
	got, err := os.ReadFile(path)
	h.require(err == nil && string(got) == string(want), "the project contract changed")
}

var enrollmentFiles = func(h *host) []string {
	return []string{
		"/etc/bluegreen/openbao-host/projects/first.json", "/etc/bluegreen/openbao-host/projects/second.json",
		"/etc/bluegreen/openbao/first/role_id", "/etc/bluegreen/openbao/first/secret_id", "/etc/bluegreen/openbao/first/binding",
	}
}

func (h *host) reconcile() {
	h.section("reconcile the whole host")
	consumer := filepath.Join(h.tmp, "consumer")
	env := command{env: []string{"SSL_CERT_FILE=" + h.publicCA}}
	contract := filepath.Join(consumer, "deploy/bluegreen.yml")
	// The host ports cannot change implicitly after the Edge exists.
	h.expectError("explicit migration", "sudo", h.binary, "server", "configure", "--https-port", "28443")
	// Reconcile the entire host without changing identities, secret data or contracts.
	enrollmentBefore := h.sums(enrollmentFiles(h)...)
	h.sudo(h.binary, "server", "configure", "--openbao-domain", "renamed.localhost", "--acme-email", "changed@example.invalid")
	h.require(h.sums(enrollmentFiles(h)...) == enrollmentBefore, "enrollment material changed")
	h.require(strings.TrimSpace(h.baoCompose("ps", "-q", "openbao")) == h.state["bao_id"], "OpenBao container was recreated")
	h.require(h.sums(h.baoRoot+"/tls/ca.pem") == h.state["bao_ca"], "OpenBao CA changed")
	ingress := h.cat(h.base + "/edge/apps/bluegreen-openbao.caddy")
	h.require(hasLinePrefix(ingress, "renamed.localhost {"), "renamed ingress is missing")
	h.require(!hasLinePrefix(ingress, "bao.localhost {"), "Old OpenBao ingress was retained")
	h.require(hasLine(h.cat(h.base+"/edge/.env"), "CADDY_ACME_EMAIL=changed@example.invalid"), "Edge ACME email not updated")
	projectEnv := h.cat(h.base + "/first/.env")
	h.require(hasLine(projectEnv, "CADDY_ACME_EMAIL=changed@example.invalid"), "project ACME email not updated")
	h.require(hasLine(projectEnv, "APP_MODE=production"), "project configuration was lost")
	h.active("bluegreen-openbao-first.service")
	h.active("bluegreen-secrets-second.timer")
	h.asAccount("curl", "--silent", "--fail", "--unix-socket", "/run/bluegreen/first/openbao.sock", "http://openbao-proxy/v1/kv/data/projects/first/env/app")
	// A new invitation still works after the hostname change.
	newCode := h.invite("first")
	c := env
	c.stdin = newCode + "\n"
	h.runWith(c, h.binary, "configure", "--dir", consumer, "--connect")
	h.requireSameContract(contract, []byte(h.state["contract"]))
	h.importSecrets(env, consumer)
	h.state["enrollment_before"] = enrollmentBefore
}

// rollbackOnConflict: an occupied application hostname must reject the
// entire transaction and restore every setting.
func (h *host) rollbackOnConflict() {
	h.section("a conflicting hostname rolls the transaction back")
	conflict := h.base + "/edge/apps/conflict.caddy"
	h.asAccount("sh", "-c", `printf "%s\n" "conflict.localhost {" "    respond 200" "}" > "$1"`, "sh", conflict)
	h.expectError("previous configuration restored", "sudo", h.binary, "server", "configure", "--openbao-domain", "conflict.localhost", "--acme-email", "rollback@example.invalid")
	h.sudo("rm", conflict)
	var state struct {
		Applied struct {
			Hostname string `json:"openbao_hostname"`
			Email    string `json:"acme_email"`
		} `json:"applied"`
		Pending any `json:"pending"`
	}
	h.require(json.Unmarshal([]byte(h.cat("/etc/bluegreen/server.json")), &state) == nil, "invalid server state")
	h.require(state.Applied.Hostname == "renamed.localhost" && state.Applied.Email == "changed@example.invalid" && state.Pending == nil,
		"the server state was not restored: %+v", state)
	h.require(hasLinePrefix(h.cat(h.base+"/edge/apps/bluegreen-openbao.caddy"), "renamed.localhost {"), "ingress was not restored")
	h.require(hasLine(h.cat(h.base+"/first/.env"), "CADDY_ACME_EMAIL=changed@example.invalid"), "project ACME email was not restored")
	h.require(h.sums(enrollmentFiles(h)...) == h.state["enrollment_before"], "enrollment material changed")
	h.expectError("already configured differently", "sudo", h.binary, "server", "configure", "--user", h.account,
		"--public-key-file", h.tmp+"/ci-key.pub", "--external-openbao", "https://bao.example.invalid", "--admin-token-file", h.recovery)
}

// layout checks the per-project files and that the shared Edge stays single.
func (h *host) layout() {
	h.section("project and Edge layout")
	keys := h.home + "/.ssh/authorized_keys"
	h.state["before"] = h.sums(h.binary, h.base+"/first/.env", keys)
	edge, second := h.cat(h.base+"/edge/.env"), h.cat(h.base+"/second/.env")
	h.require(strings.Join(without(edge, "DEPLOY_NETWORK="), "\n") == strings.Join(without(second, "DEPLOY_NETWORK="), "\n"),
		"the project environment differs from the Edge environment")
	network := func(content string) string {
		for _, line := range strings.Split(content, "\n") {
			if v, ok := strings.CutPrefix(line, "DEPLOY_NETWORK="); ok {
				return v
			}
		}
		return ""
	}
	hostNetwork := network(edge)
	h.require(hostNetwork != "", "the Edge network is missing")
	h.require(network(second) == hostNetwork+"-ingress-second", "unexpected network for the second project")
	h.require(network(h.cat(h.base+"/first/.env")) == hostNetwork+"-ingress-first", "unexpected network for the first project")
	h.require(h.stat("%U:%a", h.base+"/second/.env") == h.account+":600", "unexpected project environment ownership or mode")
	h.require(!h.exists(h.base+"/first/bluegreen") && !h.exists(h.base+"/second/bluegreen"), "a project received an engine copy")
}

func (h *host) legacyOperations() {
	h.section("legacy provisioning operations are rejected")
	h.expectError("unknown server command", "sudo", "runuser", "-u", h.account, "--", h.binary, "server", "project", "--project", "conflict", "--http-port", "19080")
	h.expectError("unknown server command", "sudo", h.binary, "server", "setup", "--user", h.account)
	h.expectError("unknown server command", "sudo", "runuser", "-u", h.account, "--", h.binary, "server", "edge")
	h.expectError("unknown server command", "sudo", "runuser", "-u", h.account, "--", h.binary, "server", "authorize")
	h.expectError("usage: bluegreen server openbao unseal", "sudo", "runuser", "-u", h.account, "--", h.binary, "server", "openbao", "ingress")
	// The writer role contains metadata only. Each SecretID is generated by OpenBao.
	var project struct {
		Reader map[string]any `json:"reader"`
		Writer map[string]any `json:"writer"`
	}
	h.require(json.Unmarshal([]byte(h.cat("/etc/bluegreen/openbao-host/projects/first.json")), &project) == nil, "invalid project record")
	secret, _ := project.Reader["secret_id"].(string)
	_, writerHasSecret := project.Writer["secret_id"]
	h.require(secret != "" && !writerHasSecret, "unexpected AppRole secret placement")
	h.require(!h.exists(h.base+"/conflict/.env"), "a rejected project left files behind")
	count := strings.Fields(h.sudo("docker", "ps", "-q", "--filter", "label=com.docker.compose.project=bluegreen-edge"))
	h.require(len(count) == 1, "expected exactly one Edge container, got %d", len(count))
	h.edgeCompose("exec", "-T", "caddy", "caddy", "validate", "--config", "/etc/caddy/Caddyfile")
	h.edgeCompose("exec", "-T", "caddy", "wget", "-qO-", "http://127.0.0.1:2019/config/")
}

// sshAccess verifies actual key authentication and Docker access, not
// only that the files exist.
func (h *host) sshAccess() {
	h.section("SSH key authentication")
	hostKey := strings.Fields(h.cat("/etc/ssh/ssh_host_ed25519_key.pub"))
	h.require(len(hostKey) >= 2, "invalid SSH host key")
	knownHosts := filepath.Join(h.tmp, "known_hosts")
	h.require(os.WriteFile(knownHosts, []byte("127.0.0.1 "+hostKey[0]+" "+hostKey[1]+"\n"), 0o600) == nil, "write known_hosts")
	h.run("ssh", "-i", filepath.Join(h.tmp, "ci-key"), "-o", "UserKnownHostsFile="+knownHosts, "-o", "StrictHostKeyChecking=yes",
		"-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "ConnectTimeout=10",
		h.account+"@127.0.0.1", h.binary+" version --require-revision "+h.revision+" && docker info >/dev/null")
}

// noImplicitUpgrade: a different, correctly checksummed release is not an
// implicit upgrade.
func (h *host) noImplicitUpgrade() {
	h.section("a different release is not an implicit upgrade")
	other := filepath.Join(h.tmp, "other")
	h.require(os.Mkdir(other, 0o755) == nil, "create other release")
	pkg := "github.com/jmeiracorbal/docker-blue-green/internal/buildinfo"
	h.runWith(command{dir: h.root, env: []string{"CGO_ENABLED=0"}}, "go", "build", "-trimpath",
		"-ldflags", "-X "+pkg+".version=v0.0.1-ci -X "+pkg+".revision="+h.revision,
		"-o", filepath.Join(other, h.asset), "./cmd/bluegreen")
	sums := h.runWith(command{dir: other}, "sha256sum", h.asset)
	h.require(os.WriteFile(filepath.Join(other, "SHA256SUMS"), []byte(sums), 0o644) == nil, "write checksums")
	h.expectError("A different Blue-Green binary is installed", h.installArgs(other, "v0.0.1-ci", "--acme-email", "ci@example.invalid")...)
	h.require(h.sums(h.binary, h.base+"/first/.env", h.home+"/.ssh/authorized_keys") == h.state["before"], "a rejected upgrade changed existing files")
	h.t.Logf("Full installer acceptance test passed on %s", h.arch)
}
