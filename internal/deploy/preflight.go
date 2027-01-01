package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

type remotePrerequisites struct {
	ingressNetwork string
	comparableUIDs bool
}

func (c Controller) remotePrerequisites(ctx context.Context, root string, r Release) (remotePrerequisites, error) {
	var p remotePrerequisites
	if c.EnvFile == "" {
		return p, RemoteEnvironmentFailure()
	}
	network, err := c.edge(root).CheckProjectConfiguration(r.Project)
	if err != nil {
		return p, RemoteEnvironmentFailure()
	}
	p.ingressNetwork = network
	var fs syscall.Statfs_t
	if err := syscall.Statfs(root, &fs); err != nil || fs.Bavail == 0 || (fs.Files > 0 && fs.Ffree == 0) {
		return p, safeFailure(ctx, "preflight", "storage", "storage", "deployment filesystem has no verifiable available space", err)
	}
	env := c.environment(r, "blue")
	options, err := c.Runner.Output(ctx, root, env, "docker", "info", "--format", "{{json .SecurityOptions}}")
	if err != nil {
		return p, safeFailure(ctx, "preflight", "docker_info", "daemon", "Docker daemon is unavailable", err)
	}
	var security []string
	if err := json.Unmarshal([]byte(options), &security); err != nil {
		return p, safeFailure(ctx, "preflight", "docker_info", "configuration", "Docker security options could not be verified", err)
	}
	p.comparableUIDs = true
	for _, option := range security {
		if strings.Contains(option, "name=rootless") || strings.Contains(option, "name=userns") {
			p.comparableUIDs = false
		}
	}
	version, err := c.Runner.Output(ctx, root, env, "docker", "compose", "version", "--short")
	if err != nil || strings.TrimSpace(version) == "" {
		return p, safeFailure(ctx, "preflight", "compose_version", "configuration", "Docker Compose is unavailable", err)
	}
	return p, nil
}

type resolvedResource struct {
	Name     string `json:"name"`
	External bool   `json:"external"`
	File     string `json:"file"`
}
type resolvedMount struct {
	Type     string `json:"type"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only"`
	Bind struct {
		CreateHostPath bool `json:"create_host_path"`
	} `json:"bind"`
}
type resolvedHealthcheck struct {
    Disable bool `json:"disable"`
    Test []string `json:"test"`
}
type resolvedService struct {
    Image string `json:"image"`
    Healthcheck *resolvedHealthcheck `json:"healthcheck"`
	User       string          `json:"user"`
	UserNSMode string          `json:"userns_mode"`
	Volumes    []resolvedMount `json:"volumes"`
}
type resolvedCompose struct {
    Name string `json:"name"`
	Services map[string]resolvedService  `json:"services"`
	Networks map[string]resolvedResource `json:"networks"`
	Volumes  map[string]resolvedResource `json:"volumes"`
	Configs  map[string]resolvedResource `json:"configs"`
	Secrets  map[string]resolvedResource `json:"secrets"`
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for name := range m { keys = append(keys, name) }
	sort.Strings(keys)
	return keys
}

// preflightRemote resolves the infrastructure first so application dependencies
// can refer to resources explicitly created by that infrastructure.
func (c Controller) preflightRemote(ctx context.Context, root, source string, r Release, slot string, p remotePrerequisites) error {
	infra := filepath.Join(source, "deploy", "infrastructure", "compose.yml")
	provided := map[string]map[string]bool{"network": {}, "volume": {}}
	if _, err := os.Stat(infra); err == nil {
		model, err := c.resolveComposeModel(ctx, root, infra, r, "blue", "preflight")
		if err != nil { return err }
		if err := c.checkResolvedCompose(ctx, root, source, infra, r, "blue", p, model, nil); err != nil { return err }
		for _, group := range []struct{kind string; resources map[string]resolvedResource}{
			{"network", model.Networks}, {"volume", model.Volumes},
		} {
			for _, resource := range group.resources {
				if !resource.External && resource.Name != "" { provided[group.kind][resource.Name] = true }
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return safeFailure(ctx, "preflight", "compose_file", "configuration", "required Compose file is unavailable", err)
	}
	app := filepath.Join(source, "deploy", "compose.yml")
	model, err := c.resolveComposeModel(ctx, root, app, r, slot, "preflight")
	if err != nil { return err }
	return c.checkResolvedCompose(ctx, root, source, app, r, slot, p, model, provided)
}

func (c Controller) resolveComposeModel(ctx context.Context, root, compose string, r Release, slot, phase string,options ...string) (resolvedCompose, error) {
	var model resolvedCompose
	args:=append([]string{"config"},options...)
	args=append(args,"--format","json")
	raw, err := c.Runner.Output(ctx, root, c.environment(r, slot), "docker", c.composeArgs(compose,args...)...)
	if err != nil {
		return model, safeFailure(ctx, phase, "compose_config", "configuration", "Compose could not resolve the configuration", err)
	}
	if err := json.Unmarshal([]byte(raw), &model); err != nil || model.Services == nil {
		return model, safeFailure(ctx, phase, "compose_config", "configuration", "resolved Compose configuration is invalid", err)
	}
	return model, nil
}

func (c Controller) checkResolvedCompose(ctx context.Context, root, source, compose string, r Release, slot string, p remotePrerequisites, model resolvedCompose, provided map[string]map[string]bool) error {
	env := c.environment(r, slot)
	for _, group := range []struct{kind string; resources map[string]resolvedResource}{
		{"network",model.Networks}, {"volume",model.Volumes},
	} {
		for _, name := range sortedKeys(group.resources) {
			resource := group.resources[name]
			if !resource.External { continue } // Compose owns creation.
			if resource.Name != "" && group.kind == "network" && resource.Name == p.ingressNetwork { continue } // Edge owns creation.
			if provided[group.kind][resource.Name] { continue } // Infrastructure owns creation.
			if resource.Name == "" {
				return safeFailure(ctx, "preflight", group.kind+"_inspect", "configuration", "external resource has no resolved name", nil)
			}
			if _, err := c.Runner.Output(ctx, root, env, "docker", group.kind, "inspect", "--format", "{{.Name}}", "--", resource.Name); err != nil {
				return safeFailure(ctx, "preflight", group.kind+"_inspect", group.kind, "required external resource is unavailable", err)
			}
		}
	}
	for _, resources := range []map[string]resolvedResource{model.Configs,model.Secrets} {
		for _, name := range sortedKeys(resources) {
			resource := resources[name]
			if resource.File == "" { continue }
			info, err := os.Stat(resource.File)
			if err != nil || !info.Mode().IsRegular() {
				return safeFailure(ctx, "preflight", "file_reference", "configuration", "required Compose file reference is unavailable", err)
			}
		}
	}
	for _, name := range sortedKeys(model.Services) {
		if !servicePattern.MatchString(name) {
			return safeFailure(ctx, "preflight", "compose_service", "configuration", "invalid service identity", nil)
		}
		service := model.Services[name]
		for _, mount := range service.Volumes {
			if mount.Type != "bind" { continue }
			fail := func(kind, explanation string, err error) *Failure {
				f := safeFailure(ctx, "preflight", "bind_mount", kind, explanation, err)
				f.Service = name
				return f
			}
			if !filepath.IsAbs(mount.Source) {
				return fail("configuration","bind source is not an absolute resolved path",nil)
			}
			info, err := os.Stat(mount.Source)
			if err != nil {
				// Never silently create a missing immutable or read-only file.
				rel, relErr := filepath.Rel(source, mount.Source)
				outside := relErr == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
				if errors.Is(err,os.ErrNotExist) && outside && mount.Bind.CreateHostPath && !mount.ReadOnly {
					explicit, declarationErr := explicitlyCreatesBind(compose, name, mount.Target)
					if declarationErr != nil { return fail("configuration", "bind creation declaration could not be verified", declarationErr) }
					if explicit { continue }
				}
				kind := "configuration"
				if errors.Is(err,os.ErrPermission) { kind = "permissions" }
				return fail(kind, "required bind source is unavailable", err)
			}
			if p.comparableUIDs && (service.UserNSMode == "" || service.UserNSMode == "host") &&
				certainlyUnreadable(info, service.User) {
				return fail("permissions", "declared non-root service cannot read the bind source using its ordinary permission bits", nil)
			}
		}
	}
	return nil
}

// Compose normalizes short syntax to create_host_path=true. Only an explicit
// long-form declaration authorizes creating a missing host directory.
func explicitlyCreatesBind(compose, service, target string) (bool, error) {
	data, err := os.ReadFile(compose)
	if err != nil { return false, err }
	var doc struct { Services map[string]struct { Volumes []yaml.Node `yaml:"volumes"` } `yaml:"services"` }
	if err := yaml.Unmarshal(data, &doc); err != nil { return false, err }
	for _, node := range doc.Services[service].Volumes {
		if node.Kind != yaml.MappingNode { continue }
		var mount struct {
			Type string `yaml:"type"`
			Target string `yaml:"target"`
			Bind struct { CreateHostPath bool `yaml:"create_host_path"` } `yaml:"bind"`
		}
		if err := node.Decode(&mount); err != nil { return false, err }
		if mount.Type == "bind" && mount.Target == target && mount.Bind.CreateHostPath { return true, nil }
	}
	return false, nil
}

// Only reject when the numeric identity and ordinary mode bits establish the
// denial. Named/image-default identities, remapped UIDs and uncertain group
// or ACL membership cannot be proved by a host-side preflight.
func certainlyUnreadable(info os.FileInfo, user string) bool {
	if !info.Mode().IsRegular() && !info.IsDir() { return false }
	uidText, _, _ := strings.Cut(user, ":")
	uid, err := strconv.ParseUint(uidText, 10, 32)
	if err != nil || uid == 0 { return false }
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok { return false }
	required := os.FileMode(4)
	if info.IsDir() { required = 5 }
	mode := info.Mode().Perm()
	if uint32(uid) == st.Uid {
		return (mode>>6)&required != required
	}
	return (mode>>3)&required != required && mode&required != required
}
