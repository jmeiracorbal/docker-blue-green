package scaffold

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jmeiracorbal/docker-blue-green/internal/buildinfo"
	"github.com/jmeiracorbal/docker-blue-green/internal/config"
	"gopkg.in/yaml.v3"
)

type WorkflowUpdate struct {
	Path     string
	Original []byte
	Data     []byte
}

func validateRunnerSelection(ci *config.CI) error {
	if ci == nil {
		return nil
	}
	return (config.Document{Version: 1, CI: ci}).Validate(false)
}

// generatedWorkflows uses the same structured rewrite for newly scaffolded
// projects and existing consumer workflows. It never embeds a provider choice.
func generatedWorkflows(ci *config.CI, revision string) ([]File, error) {
	if !buildinfo.ValidRevision(revision) {
		return nil, errors.New("workflow generation requires an immutable engine revision")
	}
	if err := validateRunnerSelection(ci); err != nil {
		return nil, err
	}
	files := []File{publishWorkflowFile(revision), validationWorkflowFile(revision)}
	if ci == nil {
		return files, nil
	}
	for i, f := range files {
		revised, err := updateWorkflow(f.Path, f.Data, ci, revision)
		if err != nil {
			return nil, fmt.Errorf("generate %s: %w", f.Path, err)
		}
		files[i].Data = revised
	}
	return files, nil
}

// PrepareWorkflowUpdate checks both managed files before any writes.
// It refuses missing, symlinked or unrelated files rather than replacing them.
func PrepareWorkflowUpdate(root string, ci *config.CI, revision string) ([]WorkflowUpdate, error) {
	if !buildinfo.ValidRevision(revision) {
		return nil, errors.New("workflow configuration requires an immutable engine revision")
	}
	if err := validateRunnerSelection(ci); err != nil {
		return nil, err
	}
	var updates []WorkflowUpdate
	for _, path := range []string{".github/workflows/release.yml", ".github/workflows/blue-green.yml"} {
		target := filepath.Join(root, path)
		info, err := os.Lstat(target)
		if err != nil {
			return nil, fmt.Errorf("managed workflow %s is required: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("managed workflow %s must be a regular file", path)
		}
		current, err := os.ReadFile(target)
		if err != nil {
			return nil, err
		}
		next, err := updateWorkflow(path, current, ci, revision)
		if err != nil {
			return nil, fmt.Errorf("cannot reconcile %s: %w", path, err)
		}
		updates = append(updates, WorkflowUpdate{Path: path, Original: current, Data: next})
	}
	return updates, nil
}

// ApplyWorkflowUpdate stages every changed YAML file before replacing any
// source. Unchanged files are left untouched, preserving idempotence.
func ApplyWorkflowUpdate(root string, updates []WorkflowUpdate) error {
	type staged struct{ target, temp string }
	var staging []staged
	defer func() {
		for _, f := range staging {
			_ = os.Remove(f.temp)
		}
	}()
	for _, change := range updates {
		if change.Path != ".github/workflows/release.yml" && change.Path != ".github/workflows/blue-green.yml" {
			return fmt.Errorf("unmanaged workflow path %q", change.Path)
		}
		target := filepath.Join(root, change.Path)
		info, err := os.Lstat(target)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("managed workflow %s must be a regular file", change.Path)
		}
		current, err := os.ReadFile(target)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, change.Original) {
			return fmt.Errorf("workflow %s changed while configuring CI", change.Path)
		}
		if bytes.Equal(current, change.Data) {
			continue
		}
		f, err := os.CreateTemp(filepath.Dir(target), ".bluegreen-workflow-")
		if err != nil {
			return err
		}
		staging = append(staging, staged{target: target, temp: f.Name()})
		if err := f.Chmod(info.Mode().Perm()); err != nil {
			_ = f.Close()
			return err
		}
		if _, err := f.Write(change.Data); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	for _, f := range staging {
		if err := os.Rename(f.temp, f.target); err != nil {
			return err
		}
	}
	return nil
}

func updateWorkflow(path string, source []byte, ci *config.CI, revision string) ([]byte, error) {
	if !buildinfo.ValidRevision(revision) {
		return nil, errors.New("invalid engine revision")
	}
	var encoded string
	if ci != nil {
		value, err := json.Marshal(ci.RunnerLabels)
		if err != nil {
			return nil, err
		}
		encoded = string(value)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(source, &document); err != nil {
		return nil, err
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("workflow must contain one YAML mapping")
	}
	jobs, err := workflowEntry(document.Content[0], "jobs")
	if err != nil {
		return nil, err
	}
	if jobs.Kind != yaml.MappingNode {
		return nil, errors.New("workflow jobs must be a mapping")
	}
	switch path {
	case ".github/workflows/release.yml":
		for _, job := range []struct{ name, reusable string }{
			{"publish", "publish-images.yml"},
			{"deploy", "deploy-remote.yml"},
		} {
			if _, err := setReusableInput(jobs, job.name, job.reusable, encoded, revision); err != nil {
				return nil, err
			}
		}
	case ".github/workflows/blue-green.yml":
		previous, err := setReusableInput(jobs, "validate", "validate-consumer.yml", encoded, revision)
		if err != nil {
			return nil, err
		}
		for _, name := range []string{"repository-secrets", "blue-green"} {
			job, err := workflowEntry(jobs, name)
			if err != nil {
				return nil, err
			}
			runsOn, err := workflowEntry(job, "runs-on")
			if err != nil {
				return nil, err
			}
			if ci == nil {
				runsOn.Kind, runsOn.Tag, runsOn.Value = yaml.ScalarNode, "!!str", "ubuntu-latest"
				runsOn.Content = nil
				runsOn.Style = 0
			} else {
				runsOn.Kind, runsOn.Tag, runsOn.Value = yaml.SequenceNode, "!!seq", ""
				runsOn.Content = nil
				runsOn.Style = 0
				for _, label := range ci.RunnerLabels {
					runsOn.Content = append(runsOn.Content, &yaml.Node{
						Kind: yaml.ScalarNode, Tag: "!!str", Value: label,
					})
				}
			}
		}
		secrets, _ := workflowEntry(jobs, "repository-secrets")
		steps, err := workflowEntry(secrets, "steps")
		if err != nil || steps.Kind != yaml.SequenceNode {
			return nil, errors.New("repository-secrets must declare steps")
		}
		found := 0
		for _, step := range steps.Content {
			env, err := optionalWorkflowEntry(step, "env")
			if err != nil {
				return nil, err
			}
			if env == nil {
				continue
			}
			ref, err := optionalWorkflowEntry(env, "ENGINE_REF")
			if err != nil {
				return nil, err
			}
			if ref == nil {
				continue
			}
			if ref.Kind != yaml.ScalarNode || ref.Value != previous {
				return nil, errors.New("repository-secrets ENGINE_REF must match the validator revision")
			}
			ref.Value = revision
			found++
		}
		if found != 1 {
			return nil, errors.New("repository-secrets must declare exactly one ENGINE_REF")
		}
	default:
		return nil, fmt.Errorf("unsupported managed workflow %s", path)
	}
	return yaml.Marshal(&document)
}

func setReusableInput(jobs *yaml.Node, jobName, reusableName, encoded, revision string) (string, error) {
	job, err := workflowEntry(jobs, jobName)
	if err != nil {
		return "", err
	}
	uses, err := workflowEntry(job, "uses")
	if err != nil {
		return "", err
	}
	prefix := "jmeiracorbal/docker-blue-green/.github/workflows/" + reusableName + "@"
	if uses.Kind != yaml.ScalarNode || !strings.HasPrefix(uses.Value, prefix) {
		return "", fmt.Errorf("%s must call managed reusable workflow %s", jobName, reusableName)
	}
	ref := strings.TrimPrefix(uses.Value, prefix)
	if !buildinfo.ValidRevision(ref) {
		return "", fmt.Errorf("%s must pin an immutable engine commit", jobName)
	}
	with, err := workflowEntry(job, "with")
	if err != nil {
		return "", err
	}
	engine, err := workflowEntry(with, "engine_ref")
	if err != nil {
		return "", err
	}
	if engine.Kind != yaml.ScalarNode || engine.Value != ref {
		return "", fmt.Errorf("%s uses and engine_ref differ", jobName)
	}
	uses.Value = prefix + revision
	engine.Value = revision
	value, err := optionalWorkflowEntry(with, "runner_labels_json")
	if err != nil {
		return "", err
	}
	if encoded == "" {
		if value != nil {
			for i := 0; i+1 < len(with.Content); i += 2 {
				if with.Content[i].Value == "runner_labels_json" {
					with.Content = append(with.Content[:i], with.Content[i+2:]...)
					break
				}
			}
		}
	} else if value == nil {
		with.Content = append(with.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "runner_labels_json"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: encoded},
		)
	} else {
		value.Kind, value.Tag, value.Value = yaml.ScalarNode, "!!str", encoded
		value.Content = nil
	}
	return ref, nil
}

func workflowEntry(mapping *yaml.Node, key string) (*yaml.Node, error) {
	node, err := optionalWorkflowEntry(mapping, key)
	if err != nil {
		return nil, err
	}
	if node == nil {
		return nil, fmt.Errorf("missing managed workflow field %q", key)
	}
	return node, nil
}

func optionalWorkflowEntry(mapping *yaml.Node, key string) (*yaml.Node, error) {
	if mapping.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("expected YAML mapping for %s", key)
	}
	var value *yaml.Node
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			if value != nil {
				return nil, fmt.Errorf("duplicate workflow field %q", key)
			}
			value = mapping.Content[i+1]
		}
	}
	return value, nil
}
