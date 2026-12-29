package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// BuildTarget is one application image to build. Context and Dockerfile are
// slash-separated paths relative to the project root; the root itself is ".".
type BuildTarget struct {
	Service    string `json:"service"`
	Context    string `json:"context"`
	Dockerfile string `json:"dockerfile"`
	Target     string `json:"target"`
}

// BuildInspection describes one declared build, including an independently
// actionable diagnostic. A malformed build never hides the other services.
type BuildInspection struct {
	Service string
	Target BuildTarget
	Issues []BuildIssue
}

// BuildIssue is a validation failure with the same diagnostic identifier
// and repair guidance in doctor, check and publication.
type BuildIssue struct {
	Check string
	Err error
	Fix string
}

const (
	applicationBuildBase    = "deploy"
	infrastructureBuildBase = "deploy/infrastructure"
)

// InspectBuilds interprets application Compose for validation, diagnostics
// and publication. Paths are relative to deploy/. In incomplete mode, only
// missing build declarations are allowed; all declared builds are validated.
func InspectBuilds(root string, data []byte, complete bool) ([]BuildInspection, error) {
	return inspectBuilds(root, applicationBuildBase, "application", data, complete)
}

// InspectInfrastructureBuilds interprets the builds declared by shared
// services. Paths are relative to deploy/infrastructure/. A service without a
// build keeps using the image it names; only declared builds are validated.
func InspectInfrastructureBuilds(root string, data []byte) ([]BuildInspection, error) {
	return inspectBuilds(root, infrastructureBuildBase, "infrastructure", data, false)
}

func inspectBuilds(root, base, kind string, data []byte, complete bool) ([]BuildInspection, error) {
	var model struct {
		Services map[string]struct {
			Build yaml.Node `yaml:"build"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(data, &model); err != nil {
		return nil, fmt.Errorf("parse %s Compose: %w", kind, err)
	}
	projectRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if projectRoot, err = filepath.EvalSymlinks(projectRoot); err != nil {
		return nil, fmt.Errorf("resolve project root: %w", err)
	}
	names := make([]string, 0, len(model.Services))
	for name := range model.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	var inspections []BuildInspection
	for _, name := range names {
		node := model.Services[name].Build
		item := BuildInspection{Service: name}
		if node.IsZero() || node.Tag == "!!null" {
			if complete {
				item.Issues = append(item.Issues, BuildIssue{
					Check: "build-context",
					Err: fmt.Errorf("service %q has no build definition", name),
					Fix: "declare a repository-local build for every application service; shared services belong in infrastructure",
				})
				inspections = append(inspections, item)
			}
			continue
		}
		spec, err := buildSpec(node)
		if argsErr := validateBuildArgs(spec.Args); argsErr != nil {
			item.Issues = append(item.Issues, BuildIssue{
				Check: "build-args",
				Err: fmt.Errorf("service %q: %w", name, argsErr),
				Fix: "read configuration from the container environment at runtime; keep non-secret literals in Compose environment and secrets in OpenBao",
			})
		}
		if err == nil {
			item.Target, err = resolveBuild(projectRoot, base, name, spec)
		}
		if err != nil {
			issue := BuildIssue{
				Check: "build-context",
				Err: fmt.Errorf("service %q: %w", name, err),
				Fix: fmt.Sprintf("use a literal repository-local build context relative to %s/ and a Dockerfile relative to that context", base),
			}
			var missing *missingBuildContext
			if errors.As(err, &missing) {
				issue.Fix = missing.Fix
			}
			item.Issues = append(item.Issues, issue)
		}
		inspections = append(inspections, item)
	}
	return inspections, nil
}

func inspectionErrors(inspections []BuildInspection) error {
	var failures []error
	for _, item := range inspections {
		for _, issue := range item.Issues {
			failures = append(failures, issue.Err)
		}
	}
	return errors.Join(failures...)
}

// ValidateBuildContexts checks every declared build before init writes its
// generated files. An unfinished scaffold may have no build definitions yet.
func ValidateBuildContexts(root string, data []byte) error {
	inspections, err := InspectBuilds(root, data, false)
	if err != nil {
		return err
	}
	return inspectionErrors(inspections)
}

// ValidateInfrastructureBuildContexts is ValidateBuildContexts for the builds
// declared by shared services, resolved relative to deploy/infrastructure/.
func ValidateInfrastructureBuildContexts(root string, data []byte) error {
	inspections, err := InspectInfrastructureBuilds(root, data)
	if err != nil {
		return err
	}
	return inspectionErrors(inspections)
}

// BuildTargets requires one valid build per application service for
// publication, followed by the builds that shared infrastructure services
// declare. An application and an infrastructure service cannot share a name:
// the name selects the published image and its release variable.
func BuildTargets(root string) ([]BuildTarget, error) {
	data, err := os.ReadFile(filepath.Join(root, "deploy", "compose.yml"))
	if err != nil {
		return nil, fmt.Errorf("read application Compose: %w", err)
	}
	inspections, err := InspectBuilds(root, data, true)
	if err != nil {
		return nil, err
	}
	if err := inspectionErrors(inspections); err != nil {
		return nil, err
	}
	if len(inspections) == 0 {
		return nil, errors.New("deploy/compose.yml must declare application services with build definitions")
	}
	targets := make([]BuildTarget, 0, len(inspections))
	applications := make(map[string]bool, len(inspections))
	for _, item := range inspections {
		targets = append(targets, item.Target)
		applications[item.Service] = true
	}
	infrastructure, err := InfrastructureBuildTargets(root)
	if err != nil {
		return nil, err
	}
	for _, target := range infrastructure {
		if applications[target.Service] {
			return nil, fmt.Errorf("infrastructure service %q has the same name as an application service; rename one of them", target.Service)
		}
	}
	return append(targets, infrastructure...), nil
}

// InfrastructureBuildTargets returns the valid builds declared in
// deploy/infrastructure/compose.yml. A project may have no shared Compose.
func InfrastructureBuildTargets(root string) ([]BuildTarget, error) {
	data, err := readInfrastructure(root)
	if err != nil || data == nil {
		return nil, err
	}
	inspections, err := InspectInfrastructureBuilds(root, data)
	if err != nil {
		return nil, err
	}
	if err := inspectionErrors(inspections); err != nil {
		return nil, err
	}
	targets := make([]BuildTarget, 0, len(inspections))
	for _, item := range inspections {
		targets = append(targets, item.Target)
	}
	return targets, nil
}

// InfrastructureBuildServices names the shared services built from the
// repository. They are released as immutable images like application services.
func InfrastructureBuildServices(root string) (map[string]bool, error) {
	data, err := readInfrastructure(root)
	if err != nil {
		return nil, err
	}
	return infrastructureBuildServices(data)
}

func infrastructureBuildServices(data []byte) (map[string]bool, error) {
	built := map[string]bool{}
	if data == nil {
		return built, nil
	}
	var model struct {
		Services map[string]struct {
			Build yaml.Node `yaml:"build"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(data, &model); err != nil {
		return nil, fmt.Errorf("parse infrastructure Compose: %w", err)
	}
	for name, service := range model.Services {
		if !service.Build.IsZero() && service.Build.Tag != "!!null" {
			built[name] = true
		}
	}
	return built, nil
}

// BuildMatrix is the machine-readable form consumed by CI image publication.
func BuildMatrix(root string) ([]byte, error) {
	targets, err := BuildTargets(root)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Include []BuildTarget `json:"include"`
	}{Include: targets})
}

type buildDefinition struct {
	Context    string `yaml:"context"`
	Dockerfile string `yaml:"dockerfile"`
	Target     string `yaml:"target"`
	Args       any    `yaml:"args"`
}

func buildSpec(node yaml.Node) (buildDefinition, error) {
	var spec buildDefinition
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag != "!!str" {
			return spec, errors.New("build must be a path or a mapping")
		}
		spec.Context = node.Value
	case yaml.MappingNode:
		if err := node.Decode(&spec); err != nil {
			return spec, err
		}
		if spec.Context == "" {
			spec.Context = "."
		}
	default:
		return spec, errors.New("build must be a path or a mapping")
	}
	if spec.Dockerfile == "" {
		spec.Dockerfile = "Dockerfile"
	}
	if err := localBuildPath(spec.Context); err != nil {
		return spec, fmt.Errorf("build context: %w", err)
	}
	if err := localBuildPath(spec.Dockerfile); err != nil {
		return spec, fmt.Errorf("Dockerfile: %w", err)
	}
	if strings.Contains(spec.Target, "$") {
		return spec, errors.New("build target must be literal")
	}
	return spec, nil
}

func localBuildPath(path string) error {
	if path == "" || filepath.IsAbs(path) || strings.ContainsAny(path, "$\\:") ||
		strings.HasPrefix(path, "git@") || strings.HasPrefix(path, "github.com/") ||
		strings.HasPrefix(path, "~") {
		return errors.New("must be a literal relative local path; remote, absolute and interpolated paths are not supported")
	}
	return nil
}

func validateBuildArgs(args any) error {
	switch value := args.(type) {
	case nil:
		return nil
	case map[string]any:
		if len(value) == 0 { return nil }
	case []any:
		if len(value) == 0 { return nil }
	}
	return errors.New("build.args are not supported by immutable image publication")
}

// RebaseBuild uses the same build grammar when moving a source Compose file.
// Dockerfile paths stay relative to the build context, not the Compose file.
func RebaseBuild(raw any, sourceDir, destination string) (any, error) {
	data, err := yaml.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) != 1 {
		return nil, errors.New("invalid build definition")
	}
	spec, err := buildSpec(*document.Content[0])
	if err != nil {
		return nil, err
	}
	prefix, err := filepath.Rel(destination, sourceDir)
	if err != nil {
		return nil, err
	}
	context := filepath.ToSlash(filepath.Clean(filepath.Join(prefix, filepath.FromSlash(spec.Context))))
	switch value := raw.(type) {
	case string:
		return context, nil
	case map[string]any:
		value["context"] = context
		return value, nil
	default:
		return nil, errors.New("build must be a path or a mapping")
	}
}

type missingBuildContext struct {
	Path string
	Fix string
}

func (e *missingBuildContext) Error() string {
	return fmt.Sprintf("build context does not exist: %s", e.Path)
}

// resolveBuild resolves a build relative to base, the directory of the Compose
// file that declares it: deploy for the application, deploy/infrastructure for
// shared services.
func resolveBuild(projectRoot, base, service string, spec buildDefinition) (BuildTarget, error) {
	dockerfile := spec.Dockerfile
	baseDir := filepath.Join(projectRoot, filepath.FromSlash(base))
	context := filepath.Join(baseDir, filepath.FromSlash(spec.Context))
	if err := insideProject(projectRoot, context); err != nil {
		return BuildTarget{}, fmt.Errorf("build context: %w", err)
	}
	resolvedContext, err := filepath.EvalSymlinks(context)
	if err != nil {
		fix := fmt.Sprintf("build contexts are resolved relative to %s/; choose an existing directory inside the project", base)
		// Suggest the common root-relative mistake, but never resolve it as a fallback.
		candidate := filepath.Join(projectRoot, filepath.FromSlash(spec.Context))
		if resolved, candidateErr := filepath.EvalSymlinks(candidate); candidateErr == nil && insideProject(projectRoot, resolved) == nil {
			if info, statErr := os.Stat(resolved); statErr == nil && info.IsDir() {
				if relative, relErr := filepath.Rel(baseDir, resolved); relErr == nil {
					fix = fmt.Sprintf("the context is relative to %s/; write %q to reach the directory from %s/", base, filepath.ToSlash(relative), base)
				}
			}
		}
		return BuildTarget{}, &missingBuildContext{Path: spec.Context, Fix: fix}
	}
	if err := insideProject(projectRoot, resolvedContext); err != nil {
		return BuildTarget{}, fmt.Errorf("build context: %w", err)
	}
	if info, err := os.Stat(resolvedContext); err != nil || !info.IsDir() {
		return BuildTarget{}, fmt.Errorf("build context is not a directory: %s", spec.Context)
	}
	file := filepath.Join(resolvedContext, filepath.FromSlash(dockerfile))
	if err := insideProject(projectRoot, file); err != nil {
		return BuildTarget{}, fmt.Errorf("Dockerfile: %w", err)
	}
	resolvedFile, err := filepath.EvalSymlinks(file)
	if err != nil {
		return BuildTarget{}, fmt.Errorf("Dockerfile does not exist: %s", dockerfile)
	}
	if err := insideProject(projectRoot, resolvedFile); err != nil {
		return BuildTarget{}, fmt.Errorf("Dockerfile: %w", err)
	}
	if info, err := os.Stat(resolvedFile); err != nil || !info.Mode().IsRegular() {
		return BuildTarget{}, fmt.Errorf("Dockerfile is not a file: %s", dockerfile)
	}
	relContext, err := filepath.Rel(projectRoot, resolvedContext)
	if err != nil {
		return BuildTarget{}, err
	}
	relFile, err := filepath.Rel(projectRoot, resolvedFile)
	if err != nil {
		return BuildTarget{}, err
	}
	return BuildTarget{
		Service:    service,
		Context:    filepath.ToSlash(relContext),
		Dockerfile: filepath.ToSlash(relFile),
		Target:     spec.Target,
	}, nil
}

// insideProject accepts the project root and everything below it.
func insideProject(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("path escapes project: %s", path)
	}
	return nil
}
