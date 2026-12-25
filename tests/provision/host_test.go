//go:build provision

package provision

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// host drives one disposable machine. Commands that change or read the
// system run through sudo, exactly as an administrator would run them.
type host struct {
	t *testing.T

	root, tmp, harness    string
	account, binary       string
	home, base            string
	recoveryDir, recovery string
	version, revision     string
	arch, asset           string
	httpPort, httpsPort   string
	baoRoot               string
	publicCA              string

	// state carries values from one step to a later one.
	state map[string]string
}

type command struct {
	stdin string
	env   []string
	dir   string
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// execute runs argv and returns stdout, and stdout plus stderr in order.
func execute(c command, argv ...string) (stdout, combined string, err error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(), c.env...)
	cmd.Stdin = strings.NewReader(c.stdin)
	var out, both lockedBuffer
	cmd.Stdout = io.MultiWriter(&out, &both)
	cmd.Stderr = &both
	err = cmd.Run()
	return out.buf.String(), both.buf.String(), err
}

func (h *host) require(ok bool, format string, args ...any) {
	h.t.Helper()
	if !ok {
		h.t.Fatalf(format, args...)
	}
}

func (h *host) section(name string) { h.t.Logf("== %s", name) }

// run executes argv, failing the test on error, and returns its stdout.
func (h *host) run(argv ...string) string { return h.runWith(command{}, argv...) }

func (h *host) runWith(c command, argv ...string) string {
	h.t.Helper()
	stdout, combined, err := execute(c, argv...)
	if err != nil {
		h.t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, combined)
	}
	return stdout
}

func (h *host) sudo(argv ...string) string { return h.run(append([]string{"sudo"}, argv...)...) }

func (h *host) sudoWith(c command, argv ...string) string {
	return h.runWith(c, append([]string{"sudo"}, argv...)...)
}

// asAccount runs argv as the deployment account.
func (h *host) asAccount(argv ...string) string {
	return h.sudo(append([]string{"runuser", "-u", h.account, "--"}, argv...)...)
}

// fails requires the command to fail and returns its output.
func (h *host) fails(c command, argv ...string) string {
	h.t.Helper()
	_, combined, err := execute(c, argv...)
	h.require(err != nil, "unexpected success: %s", strings.Join(argv, " "))
	return combined
}

// expectError requires the command to fail with message in its output.
func (h *host) expectError(message string, argv ...string) {
	h.t.Helper()
	combined := h.fails(command{}, argv...)
	h.t.Log(strings.TrimRight(combined, "\n"))
	h.require(strings.Contains(combined, message), "output does not contain %q", message)
}

func (h *host) cat(path string) string { return h.sudo("cat", path) }

func (h *host) exists(path string) bool {
	_, _, err := execute(command{}, "sudo", "test", "-e", path)
	return err == nil
}

func (h *host) stat(format, path string) string {
	return strings.TrimSpace(h.sudo("stat", "-c", format, path))
}

func (h *host) sums(paths ...string) string {
	return h.sudo(append([]string{"sha256sum"}, paths...)...)
}

func (h *host) active(unit string) {
	h.t.Helper()
	h.sudo("systemctl", "is-active", "--quiet", unit)
}

func (h *host) edgeCompose(args ...string) string {
	return h.sudo(append([]string{"docker", "compose", "--env-file", h.base + "/edge/.env", "-f", h.base + "/edge/compose.yml"}, args...)...)
}

func (h *host) baoCompose(args ...string) string {
	return h.sudo(append([]string{"docker", "compose", "-f", h.baoRoot + "/compose.yml"}, args...)...)
}

func hasLine(content, line string) bool {
	for _, l := range strings.Split(content, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

func hasLineSuffix(content, suffix string) bool {
	for _, l := range strings.Split(content, "\n") {
		if strings.HasSuffix(l, suffix) {
			return true
		}
	}
	return false
}

// probe asks the public endpoint with the Edge CA. ok is false while the
// connection or the certificate is not ready yet.
func (h *host) probe(url string) (status int, ok bool) {
	pem, err := os.ReadFile(h.publicCA)
	if err != nil {
		return 0, false
	}
	resp, err := h.client(pem).Get(url)
	if err != nil {
		return 0, false
	}
	resp.Body.Close()
	return resp.StatusCode, true
}

func hasLinePrefix(content, prefix string) bool {
	for _, l := range strings.Split(content, "\n") {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

func without(content, prefix string) []string {
	var kept []string
	for _, l := range strings.Split(content, "\n") {
		if !strings.HasPrefix(l, prefix) {
			kept = append(kept, l)
		}
	}
	return kept
}

// invite issues a one-use connection code for a project.
func (h *host) invite(project string) string {
	h.t.Helper()
	for _, line := range strings.Split(h.sudo(h.binary, "server", "invite", project), "\n") {
		if code, ok := strings.CutPrefix(line, "Connection code: "); ok {
			h.require(strings.HasPrefix(code, "bg1."), "unexpected connection code format")
			return code
		}
	}
	h.t.Fatalf("no connection code printed for %s", project)
	return ""
}

// installArgs is the production installer invocation under the test seam.
func (h *host) installArgs(assets, version string, extra ...string) []string {
	argv := []string{"sudo", "--preserve-env=GITHUB_ACTIONS,RUNNER_ENVIRONMENT", "bash", h.harness, assets,
		"--server", "--version", version, "--user", h.account,
		"--public-key-file", h.tmp + "/ci-key.pub", "--recovery-file", h.recovery,
		"--openbao-domain", "bao.localhost",
		"--http-port", h.httpPort, "--https-port", h.httpsPort}
	return append(argv, extra...)
}

func (h *host) install(assets, version string, extra ...string) {
	h.t.Helper()
	h.run(h.installArgs(assets, version, extra...)...)
}

// cleanup removes everything the test created. It records failures without
// stopping, so one problem cannot leave the machine half cleaned.
func (h *host) cleanup() {
	t := h.t
	attempt := func(argv ...string) bool {
		_, combined, err := execute(command{}, argv...)
		if err != nil {
			t.Errorf("cleanup %s: %v\n%s", strings.Join(argv, " "), err, combined)
			return false
		}
		return true
	}
	best := func(argv ...string) {
		_, combined, _ := execute(command{}, argv...)
		t.Log(strings.TrimRight(combined, "\n"))
	}
	if t.Failed() {
		t.Log("Provisioning failed; systemd diagnostics:")
		for _, project := range []string{"first", "second"} {
			for _, unit := range []string{"bluegreen-openbao-" + project + ".service", "bluegreen-secrets-" + project + ".timer"} {
				if h.exists("/etc/systemd/system/" + unit) {
					best("sudo", "systemctl", "show", unit, "-p", "ActiveState", "-p", "SubState", "-p", "Result", "-p", "ExecMainStatus", "-p", "NRestarts")
					// This disposable runner holds only generated test identities.
					best("sudo", "journalctl", "-u", unit, "--no-pager", "-n", "40")
				}
			}
		}
		// A host port already taken makes the Edge fail to start; show who holds it.
		t.Log("Listening TCP sockets:")
		best("sudo", "ss", "-H", "-ltnp")
		if _, err := exec.LookPath("docker"); err == nil {
			t.Log("Docker containers:")
			best("sudo", "docker", "ps", "-a", "--format", "{{.Names}}\t{{.Status}}\t{{.Ports}}")
		}
	}
	for _, project := range []string{"first", "second"} {
		for _, unit := range []string{"bluegreen-secrets-" + project + ".timer", "bluegreen-secrets-" + project + ".service", "bluegreen-openbao-" + project + ".service"} {
			path := "/etc/systemd/system/" + unit
			if !h.exists(path) {
				continue
			}
			if strings.HasPrefix(unit, "bluegreen-secrets-") && strings.HasSuffix(unit, ".service") {
				attempt("sudo", "systemctl", "stop", unit)
			} else {
				attempt("sudo", "systemctl", "disable", "--now", unit)
			}
			attempt("sudo", "rm", "-f", "--", path)
		}
		attempt("sudo", "rm", "-rf", "--", "/etc/bluegreen/openbao/"+project)
	}
	attempt("sudo", "systemctl", "daemon-reload")
	if h.exists(h.baoRoot + "/compose.yml") {
		attempt("sudo", "docker", "compose", "-f", h.baoRoot+"/compose.yml", "down", "--remove-orphans")
	}
	if _, _, err := execute(command{}, "getent", "passwd", h.account); err == nil {
		if h.exists(h.base + "/edge/compose.yml") {
			attempt("sudo", "docker", "compose", "--env-file", h.base+"/edge/.env", "-f", h.base+"/edge/compose.yml", "down", "--volumes", "--remove-orphans")
		}
		// SSH authentication creates a logind session and a per-user systemd
		// manager that can outlive the completed SSH command. Terminate the
		// dedicated test account's sessions before deleting it.
		uidOut, _, _ := execute(command{}, "id", "-u", h.account)
		uid := strings.TrimSpace(uidOut)
		users, _, err := execute(command{}, "sudo", "loginctl", "list-users", "--no-legend")
		if err != nil {
			t.Errorf("cleanup: cannot list logind users")
		} else {
			for _, line := range strings.Split(users, "\n") {
				if fields := strings.Fields(line); len(fields) > 0 && fields[0] == uid {
					attempt("sudo", "loginctl", "terminate-user", uid)
					break
				}
			}
		}
		running := func() bool {
			_, _, err := execute(command{}, "sudo", "pgrep", "-u", uid)
			return err == nil
		}
		for i := 0; i < 30 && running(); i++ {
			time.Sleep(time.Second)
		}
		if running() {
			t.Errorf("Test account still has running processes after session termination")
			best("sudo", "ps", "-u", uid, "-o", "pid,ppid,stat,comm")
		} else {
			attempt("sudo", "userdel", "-r", h.account)
		}
		if _, _, err := execute(command{}, "getent", "passwd", h.account); err == nil || h.exists(h.home) {
			t.Errorf("Test account or home directory was not removed")
		}
	}
	attempt("sudo", "rm", "-rf", "--", h.recoveryDir)
	attempt("sudo", "rm", "-f", "--", "/usr/local/bin/bluegreen-bao")
	attempt("sudo", "rm", "-rf", "--", "/var/lib/bluegreen/openbao", "/etc/bluegreen/openbao-host")
	attempt("sudo", "rm", "-f", "--", "/etc/bluegreen/server.json", "/etc/bluegreen/server.lock")
	attempt("sudo", "rm", "-f", "--", h.binary)
	attempt("sudo", "cp", filepath.Join(h.tmp, "hosts.original"), "/etc/hosts")
	if err := os.RemoveAll(h.tmp); err != nil {
		t.Errorf("cleanup: %v", err)
	}
}

func (h *host) String() string { return fmt.Sprintf("host(%s)", h.account) }
