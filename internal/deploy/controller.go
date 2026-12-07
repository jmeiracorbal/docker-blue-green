package deploy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

    "github.com/jmeiracorbal/docker-blue-green/internal/config"
    "github.com/jmeiracorbal/docker-blue-green/internal/edge"
)

type Route struct {
	Host    string `json:"host"`
	Service string `json:"service"`
	Port    int    `json:"port"`
    Shared bool `json:"shared,omitempty"`
}

type Release struct {
	Project string            `json:"project"`
	Version string            `json:"version"`
	Images  map[string]string `json:"images"`
	Routes  []Route           `json:"routes"`
}

type State struct {
	ActiveSlot      string            `json:"active_slot,omitempty"`
	ActiveVersion   string            `json:"active_version,omitempty"`
	ActiveHash      string            `json:"active_hash,omitempty"`
	ActiveRoutes    []Route           `json:"active_routes,omitempty"`
	PreviousSlot    string            `json:"previous_slot,omitempty"`
	PreviousVersion string            `json:"previous_version,omitempty"`
	PreviousHash    string            `json:"previous_hash,omitempty"`
	ActiveLifecycleHash string `json:"active_lifecycle_hash,omitempty"`
	PreviousLifecycleHash string `json:"previous_lifecycle_hash,omitempty"`
	PreviousRoutes  []Route           `json:"previous_routes,omitempty"`
	ActiveImages    map[string]string `json:"active_images,omitempty"`
	PreviousImages  map[string]string `json:"previous_images,omitempty"`
	ActiveSecretRevision string `json:"active_secret_revision,omitempty"`
	PreviousSecretRevision string `json:"previous_secret_revision,omitempty"`
	ActiveSecretOverlay string `json:"active_secret_overlay,omitempty"`
	PreviousSecretOverlay string `json:"previous_secret_overlay,omitempty"`
    ActiveBundle string `json:"active_bundle,omitempty"`
    PreviousBundle string `json:"previous_bundle,omitempty"`
	AutoReconcilePaused bool `json:"auto_reconcile_paused,omitempty"`
	Phase           string            `json:"phase,omitempty"`
	PendingSlot     string            `json:"pending_slot,omitempty"`
	PendingVersion  string            `json:"pending_version,omitempty"`
}

type Runner interface {
	Run(ctx context.Context, dir string, environment []string, binary string, args ...string) error
	Output(ctx context.Context, dir string, environment []string, binary string, args ...string) (string, error)
}

type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, dir string, environment []string, binary string, args ...string) error {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	cmd.Env = environment
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %w: %s", binary, args, err, strings.TrimSpace(string(out)))
	}
	return nil
}
func (ExecRunner) Output(ctx context.Context, dir string, environment []string, binary string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	cmd.Env = environment
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s %v: %w: %s", binary, args, err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

type Controller struct {
	Root        string
	EnvFile     string
	Runner      Runner
	WaitTimeout time.Duration
	SecretResolver SecretResolver
	SecretOverlay string
	Automatic bool
	ExpectedActiveHash string
}

var projectPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
var versionPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
var servicePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
var hostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
var digestPattern = regexp.MustCompile(`@sha256:[a-f0-9]{64}$`)

func ParseRelease(path string) (Release, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Release{}, err
	}
	var r Release
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Release{}, fmt.Errorf("release manifest: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Release{}, errors.New("release manifest has trailing content")
	}
	return r, nil
}
func Validate(r Release) error {
	if !projectPattern.MatchString(r.Project) {
		return fmt.Errorf("invalid project name %q", r.Project)
	}
	if !versionPattern.MatchString(r.Version) {
		return fmt.Errorf("invalid version %q", r.Version)
	}
	if len(r.Images) == 0 {
		return errors.New("no images provided")
	}
	for s, img := range r.Images {
		if !servicePattern.MatchString(s) {
			return fmt.Errorf("invalid service %q", s)
		}
		if !digestPattern.MatchString(img) {
			return fmt.Errorf("image for %s must be pinned to a sha256 digest", s)
		}
	}
	if len(r.Routes) == 0 {
		return errors.New("no public routes specified")
	}
	hosts := map[string]bool{}
	for _, rt := range r.Routes {
		if !hostPattern.MatchString(rt.Host) || strings.Contains(rt.Host, "..") {
			return fmt.Errorf("invalid route host %q", rt.Host)
		}
		if !servicePattern.MatchString(rt.Service) {
			return fmt.Errorf("invalid routed service %q", rt.Service)
		}
		if !rt.Shared {
            if _,ok:=r.Images[rt.Service];!ok{return fmt.Errorf("route for %q has no image",rt.Service)}
        }else if _,ok:=r.Images[rt.Service];ok {
            return fmt.Errorf("shared ingress %q cannot target a versioned application image",rt.Host)
        }
		if rt.Port < 1 || rt.Port > 65535 {
			return fmt.Errorf("invalid route port %d", rt.Port)
		}
		if hosts[strings.ToLower(rt.Host)] {
			return fmt.Errorf("duplicate hostname %s", rt.Host)
		}
		hosts[strings.ToLower(rt.Host)] = true
	}
	return nil
}

func (c Controller) defaults() Controller {
	if c.Runner == nil {
		c.Runner = ExecRunner{}
	}
	if c.WaitTimeout <= 0 {
		c.WaitTimeout = 120 * time.Second
	}
	return c
}
// rootAndState never inspects the mutable incoming deployment directory.
// Recovery and automatic reconciliation operate on immutable bundles.
func (c Controller) rootAndState() (root, stateDir string, err error) {
    root,err=filepath.Abs(c.Root)
    if err!=nil{return "","",err}
    return root,filepath.Join(root,".bluegreen"),nil
}
func (c Controller) environment(r Release, slot string) []string {
	env := append([]string{}, os.Environ()...)
	env = append(env, "PROJECT_NAME="+r.Project, "DEPLOYMENT_SLOT="+slot)
	services := make([]string, 0, len(r.Images))
	for s := range r.Images {
		services = append(services, s)
	}
	sort.Strings(services)
	for _, s := range services {
		env = append(env, strings.ToUpper(strings.ReplaceAll(s, "-", "_"))+"_IMAGE="+r.Images[s])
	}
	if img, ok := r.Images["app"]; ok {
		env = append(env, "APPLICATION_IMAGE="+img)
	}
	return env
}
func (c Controller) composeArgs(path string, args ...string) []string {
	opts := []string{"compose"}
	if c.EnvFile != "" {
		opts = append(opts, "--env-file", c.EnvFile)
	}
	opts = append(opts, "-f", path)
	if c.SecretOverlay != "" && filepath.Base(path) == "compose.yml" && filepath.Base(filepath.Dir(path)) == "deploy" {
		opts = append(opts, "-f", c.SecretOverlay)
	}
	return append(opts, args...)
}
func (c Controller) run(ctx context.Context, root, path string, r Release, slot string, args ...string) error {
	return c.Runner.Run(ctx, root, c.environment(r, slot), "docker", c.composeArgs(path, args...)...)
}
func (c Controller) output(ctx context.Context, root, path string, r Release, slot string, args ...string) (string, error) {
	return c.Runner.Output(ctx, root, c.environment(r, slot), "docker", c.composeArgs(path, args...)...)
}
func (c Controller) lock(stateDir string) (func(), error) {
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(stateDir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another deployment is running: %w", err)
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}
func readState(dir string) (State, error) {
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return State{}, nil
	}
	if err != nil {
		return State{}, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return State{}, fmt.Errorf("invalid persisted deployment state: %w", err)
	}
	return s, nil
}
func atomicWrite(path string, content []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".bluegreen-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if _, err = f.Write(content); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil { return err }
	return syncDirectory(dir)
}
func saveState(dir string, s State) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, "state.json"), append(b, '\n'), 0600)
}
func routeFile(root,project string) string {
    return filepath.Join(edge.Root(root),"apps",project+".caddy")
}
func (c Controller) edge(root string) edge.Manager {
    return edge.Manager{Root:edge.Root(root),ProjectEnvFile:c.EnvFile,Runner:c.Runner}
}
func (c Controller) setRoutes(ctx context.Context,root string,r Release,slot string,routes []Route) error {
    items:=make([]edge.Route,0,len(routes))
    for _,route:=range routes {items=append(items,edge.Route{Host:route.Host,Service:route.Service,Port:route.Port,Shared:route.Shared})}
    return c.edge(root).Publish(ctx,r.Project,slot,items)
}
func hash(r Release) string {
	b, _ := json.Marshal(struct {
		Version string
		Images  map[string]string
		Routes  []Route
	}{r.Version, r.Images, r.Routes})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func bundleReleaseHash(releaseHash, bundleID string) string {
    digest := sha256.Sum256([]byte(releaseHash + ":" + bundleID))
    return hex.EncodeToString(digest[:])
}
func otherSlot(active string) string {
	if active == "blue" {
		return "green"
	}
	return "blue"
}
func (c Controller) verifyHealth(ctx context.Context, root, app string, r Release, slot string) error {
	services := make([]string, 0, len(r.Images))
	for svc := range r.Images {
		services = append(services, svc)
	}
	sort.Strings(services)
	for _, svc := range services {
		id, err := c.output(ctx, root, app, r, slot, "ps", "-q", svc)
		if err != nil {
			return err
		}
		if id == "" {
			return fmt.Errorf("service %s is not running", svc)
		}
		status, err := c.Runner.Output(ctx, root, c.environment(r, slot), "docker", "inspect", "--format", "{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}", id)
		if err != nil {
			return err
		}
		if strings.TrimSpace(status) != "healthy" {
			return fmt.Errorf("service %s is not healthy (health status: %s)", svc, status)
		}
	}
	return nil
}
func (c Controller) reconcile(ctx context.Context, root, stateDir string, r Release, s *State) error {
	if s.Phase == "" {
		return nil
	}
	if err := c.setRoutes(ctx, root, r, s.ActiveSlot, s.ActiveRoutes); err != nil {
		return fmt.Errorf("recover interrupted switch: %w", err)
	}
	s.Phase = ""
	s.PendingSlot = ""
	s.PendingVersion = ""
	return saveState(stateDir, *s)
}
// validateReleaseContract is shared by deployment and explicit historical adoption.
func validateReleaseContract(sourceRoot string, r Release) (config.Document, error) {
    cfg, err := config.Load(sourceRoot)
    if err != nil { return config.Document{}, err }
    if err := cfg.Validate(true); err != nil { return config.Document{}, err }
    if err := cfg.ValidateApplicationServices(sourceRoot); err != nil { return config.Document{}, err }
    if err := cfg.ValidateInfrastructureServices(sourceRoot);err!=nil{return config.Document{}, err}
    if err := cfg.ValidateSlotIsolation(sourceRoot);err!=nil{return config.Document{}, err}
    if err := cfg.ValidateReleaseImages(sourceRoot,r.Images);err!=nil{return config.Document{}, err}
    if err := cfg.ValidateLifecycleServices(r.Images);err!=nil{return config.Document{}, err}
    if cfg.Project != r.Project { return config.Document{}, errors.New("release project differs from deploy/bluegreen.yml") }
    if len(cfg.Routes) != len(r.Routes) { return config.Document{}, errors.New("release routes differ from deploy/bluegreen.yml") }
    permitted := make(map[string]config.Route,len(cfg.Routes))
    for _, route := range cfg.Routes { permitted[strings.ToLower(route.Host)] = route }
    for _, route := range r.Routes {
        want, ok := permitted[strings.ToLower(route.Host)]
        if !ok || route.Service != want.Service || route.Port != want.Port || route.Shared != want.Shared {
            return config.Document{}, errors.New("release routes differ from deploy/bluegreen.yml")
        }
    }
    return cfg, nil
}

func (c Controller) Deploy(ctx context.Context, r Release) error {
	c = c.defaults()
	if err := Validate(r); err != nil {
		return err
	}
    root, dir, err := c.rootAndState()
    if err != nil { return err }
    unlock, err := c.lock(dir)
    if err != nil { return err }
    defer unlock()
    state, err := readState(dir)
    if err != nil { return err }
    if state.ActiveVersion != "" && state.ActiveBundle == "" {
        return errors.New("active release lacks an immutable bundle; migration is required before deploying a replacement")
    }
    if c.Automatic && (state.AutoReconcilePaused || state.ActiveHash != c.ExpectedActiveHash) { return nil }
    sourceRoot := root
    bundleID := ""
    if c.Automatic {
        sourceRoot, err = bundleDirectory(root,state.ActiveBundle)
        if err != nil { return err }
        bundleID = state.ActiveBundle
    } else {
        sourceRoot, bundleID, err = stageDeploymentBundle(root)
        if err != nil { return fmt.Errorf("retain immutable release bundle: %w",err) }
    }
    app := filepath.Join(sourceRoot,"deploy","compose.yml")
    infra := filepath.Join(sourceRoot,"deploy","infrastructure","compose.yml")
    if _,err=os.Stat(infra);errors.Is(err,os.ErrNotExist){infra=""}else if err!=nil{return err}
    cfg, err := validateReleaseContract(sourceRoot, r)
    if err != nil { return err }
    s := state
    lifecycleHash,err:=lifecycleFingerprint(cfg.Lifecycle)
    if err!=nil{return err}
    if s.ActiveVersion==r.Version {
        if !maps.Equal(s.ActiveImages,r.Images) {
            return errors.New("release version already active with different OCI digests; publish a new version")
        }
        if s.ActiveLifecycleHash!=lifecycleHash {
            return errors.New("lifecycle changed for the active release; publish a new version before deployment")
        }
        if s.ActiveBundle!=bundleID {
            return errors.New("active release Compose changed; publish a new version before deployment")
        }
    }
	snapshot, err := c.loadSecrets(ctx, sourceRoot, r)
	if err != nil { return fmt.Errorf("resolve OpenBao secrets: %w", err) }
	currentHash := bundleReleaseHash(releaseHashWithSecrets(r,snapshot), bundleID)
	if err := c.edge(root).Ensure(ctx); err != nil {
        return fmt.Errorf("reconcile shared Edge: %w",err)
    }
    if s.ActiveSlot!="" && s.Phase=="" {
        if err:=c.setRoutes(ctx,root,r,s.ActiveSlot,s.ActiveRoutes);err!=nil {
            return fmt.Errorf("reconcile project Edge routes: %w",err)
        }
    }
    if s.ActiveHash == currentHash && s.ActiveVersion == r.Version && s.Phase == "" {
        return nil
    }
	if infra!="" {
        if err = c.run(ctx, root, infra, r, "blue", "up", "-d", "--wait", "--wait-timeout", strconv.Itoa(int(c.WaitTimeout.Seconds()))); err != nil {
            return fmt.Errorf("start project infrastructure: %w", err)
        }
    }
	if err = c.reconcile(ctx, root, dir, r, &s); err != nil {
		return err
	}
	slot := otherSlot(s.ActiveSlot)
	overlay, err := stageSecretOverlay(root, slot, snapshot)
	if err != nil { return fmt.Errorf("stage OpenBao secrets: %w", err) }
	c.SecretOverlay = overlay
	s.Phase = "preparing"
	s.PendingSlot = slot
	s.PendingVersion = r.Version
	if err = saveState(dir, s); err != nil {
		return err
	}
	// Credential-only rotation reuses the already pulled immutable images.
	// A timed reconciler never needs stored registry credentials.
	secretOnly := s.ActiveVersion == r.Version && maps.Equal(s.ActiveImages, r.Images) && s.ActiveBundle==bundleID
	if !secretOnly {
		if err = c.run(ctx, root, app, r, slot, "pull"); err != nil {
			return fmt.Errorf("pull release images: %w", err)
		}
	}
    if cfg.Lifecycle!=nil && !c.Automatic && !secretOnly {
        if err=c.runLifecycle(ctx,root,app,r,slot,"before_start",cfg.Lifecycle.BeforeStart);err!=nil{return err}
    }
	upArgs := []string{"up", "-d", "--no-build", "--wait", "--wait-timeout", strconv.Itoa(int(c.WaitTimeout.Seconds()))}
	if secretOnly { upArgs = append(upArgs, "--pull", "never", "--force-recreate") }
	if err = c.run(ctx, root, app, r, slot, upArgs...); err != nil {
		return fmt.Errorf("start inactive slot: %w", err)
	}
	if err = c.verifyHealth(ctx, root, app, r, slot); err != nil {
		return fmt.Errorf("validate inactive slot: %w", err)
	}
    if cfg.Lifecycle!=nil && !c.Automatic {
        if err=c.runLifecycle(ctx,root,app,r,slot,"before_switch",cfg.Lifecycle.BeforeSwitch);err!=nil{return err}
    }
	s.Phase = "switching"
	if err = saveState(dir, s); err != nil {
		return err
	}
	if err = c.setRoutes(ctx, root, r, slot, r.Routes); err != nil {
		return fmt.Errorf("switch Caddy traffic: %w", err)
	}
	next := State{ActiveSlot: slot, ActiveVersion: r.Version, ActiveHash: currentHash, ActiveLifecycleHash: lifecycleHash, PreviousLifecycleHash: s.ActiveLifecycleHash, ActiveRoutes: r.Routes, PreviousSlot: s.ActiveSlot, PreviousVersion: s.ActiveVersion, PreviousHash: s.ActiveHash, PreviousRoutes: s.ActiveRoutes, ActiveImages: r.Images, PreviousImages: s.ActiveImages, ActiveSecretOverlay: overlay, PreviousSecretOverlay: s.ActiveSecretOverlay, ActiveBundle:bundleID, PreviousBundle:s.ActiveBundle}
	if snapshot != nil { next.ActiveSecretRevision = snapshot.revision }
	next.PreviousSecretRevision = s.ActiveSecretRevision
	if err = saveState(dir, next); err != nil {
		return fmt.Errorf("Caddy switched but state persistence failed; next invocation will reconcile: %w", err)
	}
	if err := pruneSnapshots(root, next); err != nil { return fmt.Errorf("deployed but could not prune stale secret snapshots: %w", err) }
    if err := pruneDeploymentBundles(root,next);err!=nil{return fmt.Errorf("deployed but could not prune stale deployment bundles: %w",err)}
	return nil
}
func (c Controller) Rollback(ctx context.Context, project string) error {
	c = c.defaults()
	if !projectPattern.MatchString(project) {
		return fmt.Errorf("invalid project %q", project)
	}
	root, dir, err := c.rootAndState()
	if err != nil {
		return err
	}
	unlock, err := c.lock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	s, err := readState(dir)
	if err != nil {
		return err
	}
	if s.Phase != "" {
		return errors.New("incomplete deployment; retry deploy to reconcile before rollback")
	}
	if s.PreviousSlot == "" || s.PreviousVersion == "" || len(s.PreviousImages) == 0 {
		return errors.New("no previous release available for rollback")
	}
    // Previous slot must be checked against the previous immutable Compose.
    if s.PreviousBundle=="" {return errors.New("previous release has no retained deployment bundle")}
    previousRoot,err:=bundleDirectory(root,s.PreviousBundle)
    if err!=nil{return err}
    app:=filepath.Join(previousRoot,"deploy","compose.yml")
	previous := Release{Project: project, Version: s.PreviousVersion, Images: s.PreviousImages, Routes: s.PreviousRoutes}
	c.SecretOverlay = s.PreviousSecretOverlay
	if err := c.verifyHealth(ctx, root, app, previous, s.PreviousSlot); err != nil {
		return fmt.Errorf("previous release is unhealthy: %w", err)
	}
	if err=c.edge(root).Ensure(ctx);err!=nil{return err}
    if err = c.setRoutes(ctx, root, previous, s.PreviousSlot, s.PreviousRoutes); err != nil {
		return err
	}
	restored := State{ActiveSlot: s.PreviousSlot, ActiveVersion: s.PreviousVersion, ActiveHash: s.PreviousHash, ActiveLifecycleHash: s.PreviousLifecycleHash, PreviousLifecycleHash: s.ActiveLifecycleHash, ActiveRoutes: s.PreviousRoutes, PreviousSlot: s.ActiveSlot, PreviousVersion: s.ActiveVersion, PreviousHash: s.ActiveHash, PreviousRoutes: s.ActiveRoutes, ActiveImages: s.PreviousImages, PreviousImages: s.ActiveImages, ActiveSecretRevision: s.PreviousSecretRevision, PreviousSecretRevision: s.ActiveSecretRevision, ActiveSecretOverlay: s.PreviousSecretOverlay, PreviousSecretOverlay: s.ActiveSecretOverlay, ActiveBundle:s.PreviousBundle, PreviousBundle:s.ActiveBundle, AutoReconcilePaused: true}
	return saveState(dir, restored)
}
