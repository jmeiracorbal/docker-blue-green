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

	"github.com/jmeiracorbal/docker-blue-green/internal/config"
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
	ReadOnly bool   `json:"read_only"`
	Bind struct {
		CreateHostPath bool `json:"create_host_path"`
	} `json:"bind"`
}
type resolvedService struct {
	User       string          `json:"user"`
	UserNSMode string          `json:"userns_mode"`
	Volumes    []resolvedMount `json:"volumes"`
}
type resolvedCompose struct {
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

// preflightRemote checks the extracted, digest-verified source before recovery,
// Edge reconciliation, secret snapshot writes or any Docker mutation. The
// resulting secret snapshot is kept in memory and used by the deployment.
func (c Controller) preflightRemote(ctx context.Context, root, source string, r Release, slot string, p remotePrerequisites) (config.Document, *secretSnapshot, error) {
	cfg, err := validateReleaseContract(source, r)
	if err != nil {
		return cfg, nil, safeFailure(ctx, "preflight", "release_contract", "configuration", "received project contract differs from the release manifest or is invalid", err)
	}
	for _, spec := range []struct{path, slot string}{
		{filepath.Join(source,"deploy","compose.yml"), slot},
		{filepath.Join(source,"deploy","infrastructure","compose.yml"), "blue"},
	} {
		if _, err := os.Stat(spec.path); errors.Is(err, os.ErrNotExist) && spec.slot == "blue" && filepath.Base(filepath.Dir(spec.path)) == "infrastructure" { continue } else if err != nil {
			return cfg, nil, safeFailure(ctx, "preflight", "compose_file", "configuration", "required Compose file is unavailable", err)
		}
		if err := c.checkComposeModel(ctx, root, source, spec.path, r, spec.slot, p); err != nil {
			return cfg, nil, err
		}
	}
	snapshot, err := c.loadSecrets(ctx, source, r)
	if err != nil {
		return cfg, nil, safeFailure(ctx, "preflight", "secret_references", "secrets", "declared OpenBao references could not be resolved", err)
	}
	return cfg, snapshot, nil
}

func (c Controller) checkComposeModel(ctx context.Context, root, source, compose string, r Release, slot string, p remotePrerequisites) error {
	env := c.environment(r, slot)
	raw, err := c.Runner.Output(ctx, root, env, "docker", c.composeArgs(compose, "config", "--format", "json")...)
	if err != nil {
		return safeFailure(ctx, "preflight", "compose_config", "configuration", "Compose could not resolve the remote configuration", err)
	}
	var model resolvedCompose
	if err := json.Unmarshal([]byte(raw), &model); err != nil || model.Services == nil {
		return safeFailure(ctx, "preflight", "compose_config", "configuration", "resolved Compose configuration is invalid", err)
	}
	for _, group := range []struct{kind string; resources map[string]resolvedResource}{
		{"network",model.Networks}, {"volume",model.Volumes},
	} {
		for _, name := range sortedKeys(group.resources) {
			resource := group.resources[name]
			if !resource.External { continue } // Compose owns creation.
			if group.kind == "network" && resource.Name == p.ingressNetwork { continue } // Edge owns creation.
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
					continue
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
