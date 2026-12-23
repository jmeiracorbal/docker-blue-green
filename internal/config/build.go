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

// BuildTargets resolves the build definition of every application service in
// deploy/compose.yml. Compose paths are relative to the deployment file; they
// may point anywhere inside the project, including its root, but never outside
// it, even through symbolic links.
func BuildTargets(root string) ([]BuildTarget, error) {
	data, err := os.ReadFile(filepath.Join(root, "deploy", "compose.yml"))
	if err != nil {
		return nil, fmt.Errorf("read application Compose: %w", err)
	}
	var model struct {
		Services map[string]struct {
			Build yaml.Node `yaml:"build"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(data, &model); err != nil {
		return nil, fmt.Errorf("parse application Compose: %w", err)
	}
	projectRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if projectRoot, err = filepath.EvalSymlinks(projectRoot); err != nil {
		return nil, fmt.Errorf("resolve project root: %w", err)
	}
	var targets []BuildTarget
	for name, service := range model.Services {
		if service.Build.IsZero() || service.Build.Tag == "!!null" {
			continue
		}
		spec, err := buildSpec(service.Build)
		if err != nil {
			return nil, fmt.Errorf("service %q: %w", name, err)
		}
		target, err := resolveBuild(projectRoot, name, spec)
		if err != nil {
			return nil, fmt.Errorf("service %q: %w", name, err)
		}
		targets = append(targets, target)
	}
	if len(targets) == 0 {
		return nil, errors.New("no application services with a build definition were found in deploy/compose.yml")
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Service < targets[j].Service })
	return targets, nil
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
}

func buildSpec(node yaml.Node) (buildDefinition, error) {
	switch node.Kind {
	case yaml.ScalarNode:
		var context string
		if err := node.Decode(&context); err != nil {
			return buildDefinition{}, err
		}
		return buildDefinition{Context: context}, nil
	case yaml.MappingNode:
		var spec buildDefinition
		if err := node.Decode(&spec); err != nil {
			return buildDefinition{}, err
		}
		if spec.Context == "" {
			spec.Context = "."
		}
		return spec, nil
	}
	return buildDefinition{}, errors.New("build must be a path or a mapping")
}

func resolveBuild(projectRoot, service string, spec buildDefinition) (BuildTarget, error) {
	if spec.Context == "" || filepath.IsAbs(spec.Context) {
		return BuildTarget{}, errors.New("build context must be a relative path")
	}
	dockerfile := spec.Dockerfile
	if dockerfile == "" {
		dockerfile = "Dockerfile"
	}
	if filepath.IsAbs(dockerfile) {
		return BuildTarget{}, errors.New("Dockerfile must be a relative path")
	}
	context := filepath.Join(projectRoot, "deploy", filepath.FromSlash(spec.Context))
	if err := insideProject(projectRoot, context); err != nil {
		return BuildTarget{}, fmt.Errorf("build context: %w", err)
	}
	resolvedContext, err := filepath.EvalSymlinks(context)
	if err != nil {
		return BuildTarget{}, fmt.Errorf("build context does not exist: %s", spec.Context)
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
