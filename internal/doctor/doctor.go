// Package doctor diagnoses a project's Blue-Green contract. It is read-only and
// offline: every check inspects files in the repository and reports all
// problems at once, each with its cause and the way to fix it. State that lives
// outside the repository (server, registry, CI secrets) is deliberately not
// inspected here.
package doctor

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/jmeiracorbal/docker-blue-green/internal/config"
)

type Level string

const (
	Error   Level = "error"
	Warning Level = "warning"
)

// Finding is one diagnosed problem. Check is a stable identifier.
type Finding struct {
	Check   string `json:"check"`
	Level   Level  `json:"level"`
	Subject string `json:"subject,omitempty"`
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"`
}

type service struct {
	Environment yaml.Node `yaml:"environment"`
	EnvFile     yaml.Node `yaml:"env_file"`
}

type composeFile struct {
	Services map[string]service `yaml:"services"`
}

type project struct {
	root     string
	revision string
	cfg      *config.Document
	app      composeFile
	infra    composeFile
	appRaw   []byte
	infraRaw []byte
}

// Diagnose runs every check against the project in root. revision is the
// immutable revision of the running CLI (empty for development builds).
func Diagnose(root, revision string) []Finding {
	p := &project{root: root, revision: revision}
	var findings []Finding
	findings = append(findings, p.load()...)
	if len(findings) > 0 {
		// An unreadable contract makes every other check repeat the same cause.
		return findings
	}
	findings = append(findings, p.checkContract()...)
	findings = append(findings, p.checkBuilds()...)
	findings = append(findings, p.checkInterpolation()...)
	findings = append(findings, p.checkSecrets()...)
	findings = append(findings, p.checkTrackedEnvFiles()...)
	findings = append(findings, p.checkWorkflowPins()...)
	sort.SliceStable(findings, func(i, j int) bool { return findings[i].Level == Error && findings[j].Level != Error })
	return findings
}

// Report is the machine-readable result of a diagnosis.
type Report struct {
	Status   string    `json:"status"`
	Summary  Summary   `json:"summary"`
	Findings []Finding `json:"findings"`
}

type Summary struct {
	Errors   int `json:"errors"`
	Warnings int `json:"warnings"`
}

// NewReport summarizes findings. Status is "error" when any finding blocks a
// release, "warning" when only warnings remain and "ok" otherwise.
func NewReport(findings []Finding) Report {
	if findings == nil {
		findings = []Finding{}
	}
	r := Report{Status: "ok", Findings: findings}
	for _, f := range findings {
		if f.Level == Error {
			r.Summary.Errors++
		} else {
			r.Summary.Warnings++
		}
	}
	switch {
	case r.Summary.Errors > 0:
		r.Status = "error"
	case r.Summary.Warnings > 0:
		r.Status = "warning"
	}
	return r
}

// Write renders the report for people, or as JSON for agents and automation.
func Write(out io.Writer, report Report, asJSON bool) error {
	if asJSON {
		b, err := json.Marshal(report)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, string(b))
		return err
	}
	for _, f := range report.Findings {
		subject := ""
		if f.Subject != "" {
			subject = " [" + f.Subject + "]"
		}
		fmt.Fprintf(out, "%-7s %s%s: %s\n", f.Level, f.Check, subject, f.Message)
		if f.Fix != "" {
			fmt.Fprintf(out, "        fix: %s\n", f.Fix)
		}
	}
	if len(report.Findings) == 0 {
		fmt.Fprintln(out, "No problems found in the project contract.")
	} else {
		fmt.Fprintf(out, "%d error(s), %d warning(s)\n", report.Summary.Errors, report.Summary.Warnings)
	}
	fmt.Fprintln(out, "Not inspected: server state, registry and CI secrets, DNS and runners.")
	return nil
}

func (p *project) load() []Finding {
	var findings []Finding
	data, err := os.ReadFile(filepath.Join(p.root, "deploy", "compose.yml"))
	if err != nil {
		return []Finding{{Check: "contract", Level: Error, Subject: "deploy/compose.yml", Message: "cannot read the application Compose file: " + err.Error(), Fix: "run bluegreen init to generate the deployment contract"}}
	}
	p.appRaw = data
	if err := yaml.Unmarshal(data, &p.app); err != nil {
		findings = append(findings, Finding{Check: "contract", Level: Error, Subject: "deploy/compose.yml", Message: "invalid YAML: " + err.Error()})
	}
	if infra, err := os.ReadFile(filepath.Join(p.root, "deploy", "infrastructure", "compose.yml")); err == nil {
		p.infraRaw = infra
		if err := yaml.Unmarshal(infra, &p.infra); err != nil {
			findings = append(findings, Finding{Check: "contract", Level: Error, Subject: "deploy/infrastructure/compose.yml", Message: "invalid YAML: " + err.Error()})
		}
	}
	return findings
}

// configureFix is the repair for an unfinished contract. configure asks for
// missing values on a terminal; agents and CI pass them as flags.
const configureFix = "run bluegreen configure; without a terminal pass --project, --host/--service/--port, --registry-host/--registry-repository/--registry-username, --deploy-host/--deploy-user/--deploy-port/--deploy-known-hosts and --ci-runner-labels"

var hints = []struct{ contains, fix string }{
	{"healthcheck is required", "add a healthcheck whose probe succeeds only when the service can serve traffic"},
	{"published ports", "remove ports and declare a route under x-bluegreen.ingress"},
	{"host bind mount", "use a named volume, or mount read-only"},
	{"image must be supplied", "use image: ${SERVICE_IMAGE}, as generated by bluegreen init"},
	{"must use name:", "set name: ${PROJECT_NAME}-${DEPLOYMENT_SLOT}"},
	{"container_name", "remove container_name; names are assigned per slot"},
	{"network_mode", "remove network_mode; slot networks are managed"},
	{"must declare the Edge network", "run bluegreen configure --host HOST --service SERVICE --port PORT for the routed service; it joins the bluegreen network with the alias ${PROJECT_NAME}-${DEPLOYMENT_SLOT}-<service>"},
	{"configure the project with", configureFix},
	{"configure OCI registry", configureFix},
}

func hintFor(message string) string {
	for _, h := range hints {
		if strings.Contains(message, h.contains) {
			return h.fix
		}
	}
	return ""
}

func (p *project) checkContract() []Finding {
	cfg, err := config.Load(p.root)
	if err != nil {
		return []Finding{{Check: "contract", Level: Error, Subject: "deploy/bluegreen.yml", Message: err.Error(), Fix: hintFor(err.Error())}}
	}
	p.cfg = &cfg
	var findings []Finding
	steps := []struct {
		name string
		run  func() error
	}{
		{"contract version", cfg.RequireCurrentVersion},
		{"deploy/bluegreen.yml", func() error { return cfg.Validate(true) }},
		{"application services", func() error { return cfg.ValidateApplicationServices(p.root) }},
		{"infrastructure services", func() error { return cfg.ValidateInfrastructureServices(p.root) }},
		{"slot isolation", func() error { return cfg.ValidateSlotIsolation(p.root) }},
		{"publication", func() error { _, err := cfg.Export(); return err }},
	}
	seen := map[string]bool{}
	for _, step := range steps {
		if err := step.run(); err != nil && !seen[err.Error()] {
			seen[err.Error()] = true
			findings = append(findings, Finding{Check: "contract", Level: Error, Subject: step.name, Message: err.Error(), Fix: hintFor(err.Error())})
		}
	}
	return findings
}

func (p *project) checkBuilds() []Finding {
	var findings []Finding
	for _, name := range sortedServices(p.app.Services) {
		if envFileNode(p.app.Services[name].EnvFile) {
			findings = append(findings, Finding{Check: "env-file", Level: Warning, Subject: name,
				Message: "env_file points to a file that exists only on a workstation, not in CI or on the server",
				Fix: "declare the variables with bluegreen configure --env-file and keep literals in Compose environment"})
		}
	}
	inspections, err := config.InspectBuilds(p.root, p.appRaw, true)
	if err != nil {
		return append(findings, Finding{Check: "build-context", Level: Error, Message: err.Error()})
	}
	if len(inspections) == 0 {
		return append(findings, Finding{Check: "build-context", Level: Error,
			Message: "deploy/compose.yml must declare application services with build definitions",
			Fix: "declare a local build definition for the application"})
	}
	findings = append(findings, p.inspectionFindings(inspections)...)
	if p.infraRaw != nil {
		infra, err := config.InspectInfrastructureBuilds(p.root, p.infraRaw)
		if err != nil {
			return append(findings, Finding{Check: "build-context", Level: Error, Message: err.Error()})
		}
		findings = append(findings, p.inspectionFindings(infra)...)
	}
	return findings
}

// inspectionFindings reports build problems and a missing .env exclusion for
// every inspected build, whichever Compose file declares it.
func (p *project) inspectionFindings(inspections []config.BuildInspection) []Finding {
	var findings []Finding
	for _, item := range inspections {
		for _, issue := range item.Issues {
			findings = append(findings, Finding{Check: issue.Check, Level: Error, Subject: item.Service,
				Message: issue.Err.Error(), Fix: issue.Fix})
		}
		if len(item.Issues) != 0 {
			continue
		}
		t := item.Target
		ignored := readEnvIgnore(filepath.Join(p.root, filepath.FromSlash(t.Context), ".dockerignore"))
		switch {
		case !ignored.root:
			findings = append(findings, Finding{Check: "dockerignore", Level: Warning, Subject: t.Service,
				Message: fmt.Sprintf("%s/.dockerignore does not exclude .env files, so a local checkout can bake them into the image", t.Context),
				Fix: envIgnoreFix})
		case !ignored.nested:
			findings = append(findings, Finding{Check: "dockerignore", Level: Warning, Subject: t.Service,
				Message: fmt.Sprintf("%s/.dockerignore excludes .env files only at the root of the context; nested ones such as sub/.env.local are still copied into the image", t.Context),
				Fix: envIgnoreFix})
		}
	}
	return findings
}

func envFileNode(n yaml.Node) bool { return !n.IsZero() && n.Tag != "!!null" }

// envIgnoreFix is the .dockerignore repair. Patterns without a leading "**/"
// match only at the root of the build context, so a nested file such as
// sub/.env.local would still be copied.
const envIgnoreFix = "add **/.env and **/.env.* (keeping !**/.env.example) to the .dockerignore of the build context"

// envIgnore reports how a .dockerignore covers environment files: at the root
// of the context, and at any depth.
type envIgnore struct{ root, nested bool }

func readEnvIgnore(path string) envIgnore {
	data, err := os.ReadFile(path)
	if err != nil {
		return envIgnore{}
	}
	var result envIgnore
	var base, variants bool
	for _, line := range strings.Split(string(data), "\n") {
		switch strings.TrimSpace(line) {
		case ".env", ".env*", ".env.*", "*.env":
			result.root = true
		case "**/.env":
			result.root, base = true, true
		case "**/.env.*":
			result.root, variants = true, true
		case "**/.env*":
			result.root, base, variants = true, true, true
		}
	}
	result.nested = base && variants
	return result
}

var interpolation = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)([^}]*)\}`)

// platformVariable reports whether Blue-Green supplies the variable when it
// starts a slot.
func platformVariable(name string) bool {
	switch name {
	case "PROJECT_NAME", "DEPLOYMENT_SLOT", "DEPLOY_NETWORK", "CADDY_IMAGE", "CADDY_ACME_EMAIL", "HTTP_PORT", "HTTPS_PORT":
		return true
	}
	return strings.HasSuffix(name, "_IMAGE")
}

func (p *project) checkInterpolation() []Finding {
	var findings []Finding
	seen := map[string]bool{}
	for file, raw := range map[string][]byte{"deploy/compose.yml": p.appRaw, "deploy/infrastructure/compose.yml": p.infraRaw} {
		for _, m := range interpolation.FindAllSubmatchIndex(raw, -1) {
			name := string(raw[m[2]:m[3]])
			suffix := string(raw[m[4]:m[5]])
			if m[0] > 0 && raw[m[0]-1] == '$' {
				continue // escaped as $${...}
			}
			if platformVariable(name) || strings.HasPrefix(suffix, "-") || strings.HasPrefix(suffix, ":-") || seen[file+name] {
				continue
			}
			seen[file+name] = true
			findings = append(findings, Finding{Check: "interpolation", Level: Warning, Subject: file,
				Message: fmt.Sprintf("${%s} is not provided when a release starts, so it expands to an empty string", name),
				Fix:     "write the value as a literal in Compose environment, or declare it as a secret reference if it is sensitive"})
		}
	}
	sort.Slice(findings, func(i, j int) bool { return findings[i].Message < findings[j].Message })
	return findings
}

func environmentOf(n yaml.Node) map[string]string {
	out := map[string]string{}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			value := n.Content[i+1]
			if value.Tag == "!!null" {
				out[n.Content[i].Value] = ""
			} else {
				out[n.Content[i].Value] = value.Value
			}
		}
	case yaml.SequenceNode:
		for _, item := range n.Content {
			name, value, _ := strings.Cut(item.Value, "=")
			out[name] = value
		}
	}
	return out
}

var sensitiveName = regexp.MustCompile(`(SECRET|PASSWORD|PASSWD|TOKEN|PRIVATE)`)

func (p *project) checkSecrets() []Finding {
	var findings []Finding
	declared := map[string]bool{}
	if p.cfg != nil && p.cfg.OpenBao != nil {
		for _, ref := range p.cfg.OpenBao.Secrets {
			name := ref.Environment
			if name == "" {
				name = ref.Field
			}
			declared[ref.Service+"/"+name] = true
		}
	}
	for _, compose := range []composeFile{p.app, p.infra} {
		for _, svc := range sortedServices(compose.Services) {
			env := environmentOf(compose.Services[svc].Environment)
			for _, name := range sortedKeys(env) {
				value := env[name]
				if value == "" || strings.HasPrefix(value, "${") {
					continue
				}
				switch {
				case declared[svc+"/"+name]:
					findings = append(findings, Finding{Check: "secret-literal", Level: Error, Subject: svc + "/" + name,
						Message: "declared as an OpenBao secret but also has a literal value in Compose, which would be committed to Git",
						Fix:     "leave the Compose value empty and store the real value with bluegreen secrets import"})
				case sensitiveName.MatchString(name):
					findings = append(findings, Finding{Check: "secret-literal", Level: Warning, Subject: svc + "/" + name,
						Message: "the name suggests a secret but it has a literal value in Compose and no OpenBao reference",
						Fix:     "if it is sensitive, declare it with bluegreen configure --env-file and import its value; otherwise ignore this warning"})
				}
			}
		}
	}
	return findings
}

var envFilePattern = regexp.MustCompile(`(^|/)\.env(\..+)?$`)

func (p *project) checkTrackedEnvFiles() []Finding {
	tracked, ok := gitFiles(p.root)
	if !ok {
		return nil
	}
	var findings []Finding
	for _, file := range tracked {
		if envFilePattern.MatchString(file) && !strings.HasSuffix(file, ".example") {
			findings = append(findings, Finding{Check: "tracked-env", Level: Error, Subject: file,
				Message: "an environment file is tracked by Git and may contain credentials",
				Fix:     "git rm --cached " + file + " and add it to .gitignore; rotate any secret it held"})
		}
	}
	return findings
}

var (
	enginePin    = regexp.MustCompile(`docker-blue-green/\.github/workflows/[A-Za-z0-9_.-]+@([^\s"']+)`)
	engineRef    = regexp.MustCompile(`(?m)^\s*(?:engine_ref|ENGINE_REF):\s*["']?([^\s"']+)`)
	immutableRef = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

func (p *project) checkWorkflowPins() []Finding {
	files, _ := filepath.Glob(filepath.Join(p.root, ".github", "workflows", "*.yml"))
	pins := map[string]bool{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, m := range enginePin.FindAllSubmatch(data, -1) {
			pins[string(m[1])] = true
		}
		for _, m := range engineRef.FindAllSubmatch(data, -1) {
			pins[string(m[1])] = true
		}
	}
	if len(pins) == 0 {
		return []Finding{{Check: "workflow-pins", Level: Warning, Subject: ".github/workflows",
			Message: "no Blue-Green workflows were found, so nothing validates, publishes or deploys releases",
			Fix:     "restore .github/workflows from Git history; if the project never had them, run bluegreen init in an empty temporary directory with the same Compose file, copy its .github/workflows here and run bluegreen configure"}}
	}
	var findings []Finding
	for _, pin := range sortedKeysBool(pins) {
		if !immutableRef.MatchString(pin) {
			findings = append(findings, Finding{Check: "workflow-pins", Level: Error, Subject: ".github/workflows",
				Message: fmt.Sprintf("engine reference %q is not an immutable commit", pin),
				Fix:     "set every engine reference (uses @ref, engine_ref, ENGINE_REF) to the full commit printed by bluegreen version, then run bluegreen configure"})
		}
	}
	if len(pins) > 1 {
		findings = append(findings, Finding{Check: "workflow-pins", Level: Error, Subject: ".github/workflows",
			Message: "workflows pin different engine revisions",
			Fix:     "run bluegreen configure to align them"})
		return findings
	}
	pin := sortedKeysBool(pins)[0]
	if len(findings) == 0 && immutableRef.MatchString(p.revision) && pin != p.revision {
		findings = append(findings, Finding{Check: "workflow-pins", Level: Warning, Subject: ".github/workflows",
			Message: fmt.Sprintf("workflows pin %s but the installed CLI is %s; deployments require the server to run exactly the pinned revision", short(pin), short(p.revision)),
			Fix:     "make server, CLI and pins the same revision: upgrade the server first, then run bluegreen configure to re-pin"})
	}
	return findings
}

func short(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}

func sortedServices(m map[string]service) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedKeysBool(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
