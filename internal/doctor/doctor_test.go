package doctor

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const pin = "0123456789abcdef0123456789abcdef01234567"

const manifest = `version: 1
project: demo
registry:
    host: ghcr.io
    repository: acme/demo
    username: ci
ci:
    runner_labels: [self-hosted, linux]
deployment:
    enabled: true
    host: deploy.example.org
    user: deploy
    port: 22
    known_hosts: "deploy.example.org ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
`

const compose = `name: ${PROJECT_NAME}-${DEPLOYMENT_SLOT}
networks:
    bluegreen:
        external: true
        name: ${DEPLOY_NETWORK}
services:
    web:
        build:
            context: ..
            dockerfile: Dockerfile
        environment:
            SITE_NAME: demo
        expose: ["3000"]
        healthcheck:
            test: [CMD-SHELL, "wget -q --spider http://127.0.0.1:3000/"]
        image: ${WEB_IMAGE}
        networks:
            bluegreen:
                aliases: ["${PROJECT_NAME}-${DEPLOYMENT_SLOT}-web"]
x-bluegreen:
    ingress:
        - host: demo.example.org
          service: web
          port: 3000
`

const workflow = `jobs:
    validate:
        uses: acme/docker-blue-green/.github/workflows/validate-consumer.yml@` + pin + `
        with:
            engine_ref: ` + pin + `
`

type fixture map[string]string

func write(t *testing.T, files fixture) string {
	t.Helper()
	root := t.TempDir()
	base := fixture{
		"deploy/bluegreen.yml":          manifest,
		"deploy/compose.yml":            compose,
		"Dockerfile":                    "FROM scratch\n",
		".dockerignore":                 "**/.env\n**/.env.*\n!**/.env.example\n",
		".github/workflows/release.yml": workflow,
	}
	for name, content := range files {
		if content == "" {
			delete(base, name)
			continue
		}
		base[name] = content
	}
	for name, content := range base {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func checks(findings []Finding) map[string]Level {
	out := map[string]Level{}
	for _, f := range findings {
		out[f.Check] = f.Level
	}
	return out
}

func TestHealthyProjectHasNoFindings(t *testing.T) {
	findings := Diagnose(write(t, nil), pin)
	if len(findings) != 0 {
		t.Fatalf("unexpected findings: %+v", findings)
	}
	if got := NewReport(findings).Status; got != "ok" {
		t.Fatalf("status = %q", got)
	}
}

func TestDiagnosesKnownProblems(t *testing.T) {
	cases := []struct {
		name  string
		files fixture
		check string
		level Level
		fix   string
	}{
		{"context relative to the project root", fixture{"deploy/compose.yml": strings.Replace(compose, "context: ..", "context: backend", 1), "backend/Dockerfile": "FROM scratch\n"},
			"build-context", Error, `"../backend"`},
		{"build args", fixture{"deploy/compose.yml": strings.Replace(compose, "dockerfile: Dockerfile", "dockerfile: Dockerfile\n            args:\n                SITE_URL: x", 1)},
			"build-args", Error, "runtime"},
		{"healthcheck missing", fixture{"deploy/compose.yml": strings.Replace(compose, "        healthcheck:\n            test: [CMD-SHELL, \"wget -q --spider http://127.0.0.1:3000/\"]\n", "", 1)},
			"contract", Error, "healthcheck"},
		{"published ports", fixture{"deploy/compose.yml": strings.Replace(compose, "expose: [\"3000\"]", "ports: [\"3000:3000\"]", 1)},
			"contract", Error, "ingress"},
		{"ingress service without the edge network", fixture{"deploy/compose.yml": strings.Replace(compose, "        networks:\n            bluegreen:\n                aliases: [\"${PROJECT_NAME}-${DEPLOYMENT_SLOT}-web\"]\n", "", 1)},
			"contract", Error, "alias"},
		{"unprovided interpolation", fixture{"deploy/compose.yml": strings.Replace(compose, "SITE_NAME: demo", "SITE_NAME: ${SITE_NAME}", 1)},
			"interpolation", Warning, "literal"},
		{"sensitive literal", fixture{"deploy/compose.yml": strings.Replace(compose, "SITE_NAME: demo", "SITE_NAME: demo\n            API_TOKEN: abc", 1)},
			"secret-literal", Warning, "--env-file"},
		{"dockerignore without env", fixture{".dockerignore": "node_modules\n"},
			"dockerignore", Warning, "**/.env"},
		{"mutable engine reference", fixture{".github/workflows/release.yml": strings.ReplaceAll(workflow, pin, "main")},
			"workflow-pins", Error, "bluegreen version"},
		{"no workflows", fixture{".github/workflows/release.yml": ""},
			"workflow-pins", Warning, "bluegreen init"},
		{"manifest right after init", fixture{"deploy/bluegreen.yml": "version: 1\n"},
			"contract", Error, "--project"},
		{"registry not configured", fixture{"deploy/bluegreen.yml": "version: 1\nproject: demo\n"},
			"contract", Error, "--registry-host"},
		{"missing contract", fixture{"deploy/compose.yml": ""},
			"contract", Error, "bluegreen init"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := Diagnose(write(t, tc.files), pin)
			if got, ok := checks(findings)[tc.check]; !ok || got != tc.level {
				t.Fatalf("want %s %s, got %+v", tc.level, tc.check, findings)
			}
			for _, f := range findings {
				if f.Check == tc.check && strings.Contains(f.Fix, tc.fix) {
					return
				}
			}
			t.Fatalf("no fix containing %q in %+v", tc.fix, findings)
		})
	}
}

func TestEngineRevisionMismatchWarns(t *testing.T) {
	other := "fedcba9876543210fedcba9876543210fedcba98"
	findings := Diagnose(write(t, nil), other)
	if checks(findings)["workflow-pins"] != Warning {
		t.Fatalf("expected a pin mismatch warning, got %+v", findings)
	}
	if got := Diagnose(write(t, nil), ""); len(got) != 0 {
		t.Fatalf("a development build must not compare revisions: %+v", got)
	}
}

func TestDifferentPinsAcrossWorkflowsAreAnError(t *testing.T) {
	other := strings.ReplaceAll(workflow, pin, "fedcba9876543210fedcba9876543210fedcba98")
	findings := Diagnose(write(t, fixture{".github/workflows/other.yml": other}), pin)
	if checks(findings)["workflow-pins"] != Error {
		t.Fatalf("got %+v", findings)
	}
}

func TestEscapedAndDefaultedInterpolationIsAccepted(t *testing.T) {
	c := strings.Replace(compose, "SITE_NAME: demo", "SITE_NAME: ${SITE_NAME:-demo}\n            PRICE: $${PRICE}", 1)
	if findings := Diagnose(write(t, fixture{"deploy/compose.yml": c}), pin); len(findings) != 0 {
		t.Fatalf("unexpected findings: %+v", findings)
	}
}

func TestReportJSONAndStatus(t *testing.T) {
	findings := Diagnose(write(t, fixture{".dockerignore": "x\n"}), pin)
	report := NewReport(findings)
	if report.Status != "warning" || report.Summary.Warnings != 1 || report.Summary.Errors != 0 {
		t.Fatalf("report = %+v", report)
	}
	var out bytes.Buffer
	if err := Write(&out, report, true); err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || decoded.Status != "warning" || len(decoded.Findings) != 1 {
		t.Fatalf("json = %s (%v)", out.String(), err)
	}
	var empty bytes.Buffer
	if err := Write(&empty, NewReport(nil), true); err != nil || !strings.Contains(empty.String(), `"findings":[]`) {
		t.Fatalf("empty report must serialize findings as [], got %s", empty.String())
	}
}

func TestErrorsComeFirst(t *testing.T) {
	findings := Diagnose(write(t, fixture{".dockerignore": "x\n", ".github/workflows/release.yml": strings.ReplaceAll(workflow, pin, "main")}), pin)
	if len(findings) < 2 || findings[0].Level != Error {
		t.Fatalf("errors must be listed first: %+v", findings)
	}
}

func TestUnreadableComposeReportsOnlyTheCause(t *testing.T) {
	findings := Diagnose(write(t, fixture{"deploy/compose.yml": "services: [\n"}), pin)
	if len(findings) != 1 || findings[0].Check != "contract" {
		t.Fatalf("want one contract finding, got %+v", findings)
	}
}

func TestTrackedEnvFileIsAnError(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required")
	}
	root := write(t, fixture{"my config/.env.production": "A=1\n", ".env.example": "A=\n"})
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	var tracked []Finding
	for _, f := range Diagnose(root, pin) {
		if f.Check == "tracked-env" {
			tracked = append(tracked, f)
		}
	}
	if len(tracked) != 1 || tracked[0].Subject != "my config/.env.production" || tracked[0].Level != Error {
		t.Fatalf("want only the production env file, got %+v", tracked)
	}
}

func TestDoctorReportsAllInvalidBuildContexts(t *testing.T) {
	value:=strings.Replace(compose,"context: ..","context: ../missing-a",1)
	value=strings.Replace(value,"x-bluegreen:", "    worker:\n        build: ../missing-b\n        image: ${WORKER_IMAGE}\n        healthcheck:\n            test: [CMD, 'true']\nx-bluegreen:",1)
	findings:=Diagnose(write(t,fixture{"deploy/compose.yml":value}),pin)
	contexts:=map[string]bool{}
	for _, finding:=range findings {
		if finding.Check=="build-context"&&finding.Level==Error{contexts[finding.Subject]=true}
	}
	if !contexts["web"]||!contexts["worker"]||len(contexts)!=2{
		t.Fatalf("expected both invalid contexts: %+v",findings)
	}
}

func TestDoctorReportsMissingBuildForIndividualService(t *testing.T) {
	value:=strings.Replace(compose,"x-bluegreen:", "    worker:\n        image: ${WORKER_IMAGE}\n        healthcheck:\n            test: [CMD, 'true']\nx-bluegreen:",1)
	findings:=Diagnose(write(t,fixture{"deploy/compose.yml":value}),pin)
	for _, finding:=range findings {
		if finding.Check=="build-context"&&finding.Level==Error&&finding.Subject=="worker"&&strings.Contains(finding.Message,"no build definition"){return}
	}
	t.Fatalf("missing build was not reported: %+v",findings)
}

const infrastructureWithBuild = `services:
    schema:
        image: ${SCHEMA_IMAGE}
        build:
            context: ../../database
        profiles: [schema]
`

func TestDoctorAcceptsInfrastructureBuild(t *testing.T) {
	findings := Diagnose(write(t, fixture{
		"deploy/infrastructure/compose.yml": infrastructureWithBuild,
		"database/Dockerfile":               "FROM scratch\n",
		"database/.dockerignore":            "**/.env\n**/.env.*\n!**/.env.example\n",
	}), pin)
	if len(findings) != 0 {
		t.Fatalf("a valid infrastructure build must be accepted: %+v", findings)
	}
}

func TestDoctorReportsInfrastructureBuildProblems(t *testing.T) {
	findings := Diagnose(write(t, fixture{
		"deploy/infrastructure/compose.yml": strings.Replace(infrastructureWithBuild, "../../database", "../database", 1),
	}), pin)
	for _, finding := range findings {
		if finding.Check == "build-context" && finding.Level == Error && finding.Subject == "schema" &&
			strings.Contains(finding.Fix, "deploy/infrastructure/") {
			return
		}
	}
	t.Fatalf("a bad infrastructure build context was not reported against deploy/infrastructure/: %+v", findings)
}

func TestDoctorWarnsWhenInfrastructureBuildCopiesEnvFiles(t *testing.T) {
	findings := Diagnose(write(t, fixture{
		"deploy/infrastructure/compose.yml": infrastructureWithBuild,
		"database/Dockerfile":               "FROM scratch\n",
	}), pin)
	for _, finding := range findings {
		if finding.Check == "dockerignore" && finding.Level == Warning && finding.Subject == "schema" {
			return
		}
	}
	t.Fatalf("missing .dockerignore for the infrastructure build was not reported: %+v", findings)
}
