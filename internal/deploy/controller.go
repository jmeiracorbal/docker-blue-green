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
    "github.com/jmeiracorbal/docker-blue-green/internal/hostscope"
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
	ActiveImageEvidenceVersion int `json:"active_image_evidence_version,omitempty"`
	PreviousImageEvidenceVersion int `json:"previous_image_evidence_version,omitempty"`
	ActiveExternalImages map[string]string `json:"active_external_images,omitempty"`
	PreviousExternalImages map[string]string `json:"previous_external_images,omitempty"`
	ActiveSecretRevision string `json:"active_secret_revision,omitempty"`
	PreviousSecretRevision string `json:"previous_secret_revision,omitempty"`
	ActiveSecretOverlay string `json:"active_secret_overlay,omitempty"`
	PreviousSecretOverlay string `json:"previous_secret_overlay,omitempty"`
    ActiveBundle string `json:"active_bundle,omitempty"`
    PreviousBundle string `json:"previous_bundle,omitempty"`
	AutoReconcilePaused bool `json:"auto_reconcile_paused,omitempty"`
	Phase           string            `json:"phase,omitempty"`
	Pending *transition `json:"pending,omitempty"`
	ImageInventory *imageInventory `json:"image_inventory,omitempty"`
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
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", binary, err)
	}
	return nil
}
func (ExecRunner) Output(ctx context.Context, dir string, environment []string, binary string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	cmd.Env = environment
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w", binary, err)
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
	infrastructureImageLock string
	Automatic bool
	ExpectedActiveHash string
	daemonID string
}

var projectPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)
var versionPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
var servicePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
var hostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)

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
		if _,_,err:=parseImageReference(img);err!=nil {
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
    resolved,err:=filepath.EvalSymlinks(root)
    if err!=nil{return "","",err}
    if resolved!=root{return "","",errors.New("project root must not traverse symbolic links")}
    info,err:=os.Lstat(root)
    if err!=nil{return "","",err}
    if !info.IsDir(){return "","",errors.New("project root is not a directory")}
    stateDir=filepath.Join(root,".bluegreen")
    if info,err:=os.Lstat(stateDir);err==nil{
        if !info.IsDir(){return "","",errors.New("unsafe project state directory")}
    }else if !errors.Is(err,os.ErrNotExist){return "","",err}
    return root,stateDir,nil
}
func (c Controller) environment(r Release, slot string) []string {
	env := append([]string{}, os.Environ()...)
	if c.EnvFile!=""{
		// The validated server-local project environment owns this network.
		// Compose gives ambient variables precedence over --env-file.
		filtered:=env[:0]
		for _,entry:=range env{if !strings.HasPrefix(entry,"DEPLOY_NETWORK="){filtered=append(filtered,entry)}}
		env=filtered
	}
	env = append(env, "PROJECT_NAME="+r.Project, "DEPLOYMENT_SLOT="+slot)
	services := make([]string, 0, len(r.Images))
	for s := range r.Images {
		services = append(services, s)
	}
	sort.Strings(services)
	for _, s := range services {
		env = append(env, strings.ToUpper(strings.ReplaceAll(s, "-", "_"))+"_IMAGE="+r.Images[s])
	}
	return env
}
func (c Controller) composeArgs(path string, args ...string) []string {
	opts := []string{"compose"}
	if c.EnvFile != "" {
		opts = append(opts, "--env-file", c.EnvFile)
	}
	opts = append(opts, "-f", path)
	if c.SecretOverlay != "" && filepath.Base(path) == "compose.yml" {
		switch filepath.Base(filepath.Dir(path)){
		case "deploy":
			opts=append(opts,"-f",c.SecretOverlay)
		case "infrastructure":
			opts=append(opts,"-f",filepath.Join(filepath.Dir(c.SecretOverlay),"infrastructure.json"))
		}
	}
	if c.infrastructureImageLock!=""&&filepath.Base(filepath.Dir(path))=="infrastructure"&&filepath.Base(path)=="compose.yml"{
		opts=append(opts,"-f",c.infrastructureImageLock)
	}
	return append(opts, args...)
}
func (c Controller) run(ctx context.Context, root, path string, r Release, slot string, args ...string) error {
	err:=c.Runner.Run(ctx, root, c.environment(r, slot), "docker", c.composeArgs(path, args...)...)
	if err != nil {
		return c.composeFailure(ctx, root, path, r, slot, args, err, true)
	}
	return nil
}
func (c Controller) lock(stateDir string) (func(), error) {
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	if err := syncDirectory(filepath.Dir(stateDir)); err != nil { return nil, err }
	info,err:=os.Lstat(stateDir)
	if err!=nil{return nil,err}
	if !info.IsDir(){return nil,errors.New("unsafe project state directory")}
	f, err := os.OpenFile(filepath.Join(stateDir, "lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	opened,err:=f.Stat()
	if err!=nil||!opened.Mode().IsRegular(){f.Close();return nil,errors.New("unsafe project lock")}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another deployment is running: %w", err)
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}
// lockDeployment acquires the shared host lock before the project lock.
func (c Controller) lockDeployment(root,dir string)(func(),error){
    hostUnlock,err:=hostscope.LockDirectory(filepath.Dir(root),false)
    if err!=nil{return nil,err}
    projectUnlock,err:=c.lock(dir)
    if err!=nil{hostUnlock();return nil,err}
    return func(){projectUnlock();hostUnlock()},nil
}

// verifyHost binds the operation to the explicitly provisioned daemon
// scope, not merely to a directory selected by the caller.
func (c *Controller) verifyHost(ctx context.Context,root string,s State)error{
    scope,err:=hostscope.Verify(ctx,filepath.Dir(root),c.Runner)
    if err!=nil{return err}
    if err:=s.verifyImageDaemon(scope.DaemonID);err!=nil{return err}
    c.daemonID=scope.DaemonID
    return nil
}

func readState(dir string) (State, error) {
	path:=filepath.Join(dir,"state.json")
	info,err:=os.Lstat(path)
	if errors.Is(err,os.ErrNotExist){return State{},nil}
	if err!=nil{return State{},err}
	if !info.Mode().IsRegular(){return State{},errors.New("unsafe persisted deployment state")}
	f,err:=os.OpenFile(path,os.O_RDONLY|syscall.O_NOFOLLOW,0)
	if err!=nil{return State{},err}
	defer f.Close()
	opened,err:=f.Stat()
	if err!=nil||!os.SameFile(info,opened){return State{},errors.New("persisted deployment state changed while opening")}
	b,err:=io.ReadAll(f)
	if err!=nil{return State{},err}
	var s *State
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return State{}, fmt.Errorf("invalid or incompatible persisted deployment state: %w", err)
	}
	if s == nil { return State{}, errors.New("persisted deployment state must be an object") }
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return State{}, errors.New("persisted deployment state has trailing content")
	}
	return *s, nil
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
// validateReleaseContract applies the invariants of the declared contract.
// New deployment admission separately requires the current version; retained
// and explicitly adopted releases first prove their immutable identity.
func validateReleaseContract(sourceRoot string, r Release,evidenceVersion int) (config.Document, error) {
    cfg, err := config.Load(sourceRoot)
    if err != nil { return config.Document{}, err }
    if err := cfg.Validate(true); err != nil { return config.Document{}, err }
    if err := cfg.ValidateApplicationServices(sourceRoot); err != nil { return config.Document{}, err }
    switch evidenceVersion{
    case historicalImageEvidenceVersion:
        err=cfg.ValidateHistoricalSlotIsolation(sourceRoot)
    case currentImageEvidenceVersion:
        err=cfg.ValidateSlotIsolation(sourceRoot)
    default:
        return config.Document{},errors.New("unsupported image evidence version")
    }
    if err!=nil{return config.Document{},err}
    if err := cfg.ValidateReleaseImages(sourceRoot,r.Images);err!=nil{return config.Document{}, err}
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

// Deploy takes its source from the local deployment contract, or the committed
// bundle when invoked by automatic secret reconciliation.
func (c Controller) Deploy(ctx context.Context, r Release) error {
	return c.deploy(ctx, r, nil)
}

type archiveInput struct { path, digest string }

// DeployArchive explicitly selects an authenticated archive; an invalid or
// unavailable archive can never select the local deployment directory.
func (c Controller) DeployArchive(ctx context.Context, r Release, archive, digest string) error {
	if archive == "" || !bundleIDPattern.MatchString(digest) || c.Automatic {
		return errors.New("archive deployment requires an explicit valid bundle digest")
	}
	return c.deploy(ctx, r, &archiveInput{archive, digest})
}

func (c Controller) deploy(ctx context.Context, r Release, incoming *archiveInput) (result error) {
	c = c.defaults()
	if err := Validate(r); err != nil {
		return err
	}
	root, dir, err := c.rootAndState()
	if err != nil { return err }
	unlock, err := c.lockDeployment(root,dir)
	if err != nil { return err }
	defer unlock()
	s, err := readState(dir)
	if err != nil { return err }
	if s.ActiveVersion != "" && s.ActiveBundle == "" {
		return errors.New("active release lacks an immutable bundle; migration is required before deploying a replacement")
	}
	if c.Automatic && (s.AutoReconcilePaused || s.ActiveHash != c.ExpectedActiveHash) { return nil }

	var prepared, sourceRoot, bundleID string
	var prerequisites remotePrerequisites
	switch {
	case incoming != nil:
		prerequisites, err = c.remotePrerequisites(ctx, root, r)
		if err != nil { return err }
		prepared, err = prepareArchiveBundle(root, incoming.path, incoming.digest)
		if err != nil {
			kind := "archive_integrity"
			if errors.Is(err, syscall.ENOSPC) { kind = "storage" }
			if errors.Is(err, os.ErrPermission) { kind = "permissions" }
			return safeFailure(ctx, "preflight", "receive_bundle", kind, "deployment archive could not be safely received and verified", err)
		}
		bundleID = incoming.digest
		sourceRoot = prepared
	case c.Automatic:
		active := s.active(r.Project)
		if active.Release.Version == "" || hash(r) != hash(active.Release) {
			return errors.New("automatic reconciliation requires the exact committed release")
		}
		bundleID = active.Bundle
		sourceRoot, err = retainedSlotRoot(root, active)
		if err != nil { return err }
	default:
		prepared, bundleID, err = prepareDeploymentBundle(root, root, "")
		if err != nil { return fmt.Errorf("prepare immutable release bundle: %w", err) }
		sourceRoot = prepared
	}
	if prepared != "" {
		defer func() {
			if err := removePreparedBundle(prepared); err != nil {
				result = errors.Join(result, safeFailure(ctx, "preflight", "cleanup_bundle", "storage", "temporary bundle could not be removed", err))
			}
		}()
	}
	evidenceVersion:=currentImageEvidenceVersion
	if c.Automatic{evidenceVersion=s.ActiveImageEvidenceVersion}
	cfg, err := validateReleaseContract(sourceRoot, r,evidenceVersion)
	if err == nil && !c.Automatic {
		err = cfg.RequireCurrentVersion()
	}
	if err != nil {
		if incoming != nil {
			return safeFailure(ctx, "preflight", "release_contract", "configuration", "received project contract differs from the release manifest or is invalid", err)
		}
		return err
	}
	if incoming != nil {
		if err := c.preflightRemote(ctx, root, sourceRoot, r, otherSlot(s.ActiveSlot), prerequisites); err != nil { return err }
	}
	snapshot, err := c.loadSecrets(ctx, sourceRoot, r)
	if err != nil {
		if incoming != nil {
			return safeFailure(ctx, "preflight", "secret_references", "secrets", "declared OpenBao references could not be resolved", err)
		}
		return fmt.Errorf("resolve OpenBao secrets: %w", err)
	}
	// Every deployment validates its immutable source and journal before
	// checking the provisioned daemon and making any Docker mutation.
	if err:=validateTransition(s,r.Project);err!=nil{return err}
	if err:=c.verifyHost(ctx,root,s);err!=nil{return err}
	if err := c.recoverTransition(ctx, root, dir, r.Project, &s, prepared); err != nil { return err }
	retained:=imageProject{root:root,project:r.Project,state:s}
	if _,err:=retained.verifySlots();err!=nil{return err}
	// Prune only using persisted stable state, never an in-memory transition.
	defer func() {
		if result == nil { return }
		persisted, err := readState(dir)
		if err != nil { result = errors.Join(result, err); return }
		if persisted.Pending == nil && persisted.Phase == "" {
			result = errors.Join(result, pruneRetainedState(root, persisted, ""))
		}
	}()
	if prepared != "" {
		sourceRoot, _, err = publishDeploymentBundle(root, prepared, bundleID)
		if err != nil { return fmt.Errorf("retain immutable release bundle: %w", err) }
	}
	app := filepath.Join(sourceRoot,"deploy","compose.yml")
	infra := filepath.Join(sourceRoot,"deploy","infrastructure","compose.yml")
	if _,err=os.Stat(infra);errors.Is(err,os.ErrNotExist){infra=""}else if err!=nil{return err}
	lifecycleHash,err:=lifecycleFingerprint(cfg.Lifecycle)
	if err!=nil{return err}
	plan,err:=cfg.ExecutionPlan(sourceRoot)
	if err!=nil{return err}
	if !c.Automatic{
		for _,service:=range plan.OneOffInfrastructure{
			if retained.persistentServices[service]{
				return fmt.Errorf("cannot reclassify infrastructure service %s as one-off while a retained slot requires it",service)
			}
		}
	}
	externalImages,recorded,err:=s.externalResolution(root,r,bundleID)
	if err!=nil{return err}
	if !recorded&&len(plan.ExternalInfrastructureImages)>0{
		externalImages,err=c.resolveExternalImages(ctx,root,infra,r,plan)
		if err!=nil{return err}
	}
	revision := ""
	if snapshot != nil { revision = snapshot.revision }
	currentHash := deploymentIdentity(r,revision,bundleID,currentImageEvidenceVersion,externalImages)
	unchanged:=s.ActiveVersion==r.Version&&s.ActiveHash==deploymentIdentity(r,revision,bundleID,s.ActiveImageEvidenceVersion,externalImages)
	if !unchanged{
		if c.Automatic&&evidenceVersion!=currentImageEvidenceVersion{
			return errors.New("historical release requires a new deployment before secret reconciliation")
		}
		if err:=requireExternalImages(plan,externalImages);err!=nil{return err}
	}
	if err := c.edge(root).Ensure(ctx); err != nil {
		return fmt.Errorf("reconcile shared Edge: %w",err)
	}
	if s.ActiveSlot!="" {
		if err:=c.setRoutes(ctx,root,s.active(r.Project).Release,s.ActiveSlot,s.ActiveRoutes);err!=nil {
			return fmt.Errorf("reconcile project Edge routes: %w",err)
		}
	}
	if unchanged {
		if !c.Automatic && s.AutoReconcilePaused {
			s.AutoReconcilePaused = false
			if err := saveState(dir,s); err != nil { return err }
		}
		if err:=pruneRetainedState(root,s,"");err!=nil{return err}
		return c.reconcileImages(ctx,root,s,r.Project)
	}

	// Reconcile the single native lock artifact from a previously committed
	// operation before preparing another one. The journal owns its contents.
	if err:=removeInfrastructureImageLock(root);err!=nil{return err}
	slot := otherSlot(s.ActiveSlot)
	overlay, err := stageSecretOverlay(root, slot, snapshot)
	if err != nil { return fmt.Errorf("stage OpenBao secrets: %w", err) }
	if c.Automatic && snapshot!=nil && snapshot.hasInfrastructureEnvironment() {
		if err:=checkAutomaticInfrastructureEnvironment(s.ActiveSecretOverlay,overlay);err!=nil{return err}
	}
	c.SecretOverlay = overlay
	infraScope:=infrastructureScope(r)
	infraReferences:=selectImageReferences(r.Images,plan.InfrastructureImages)
	for service,ref:=range externalImages{infraReferences[service]=ref}
	persistentTargets:=map[string]runtimeTarget{}
	target := slotRecord{Release:r, Slot:slot, Hash:currentHash, LifecycleHash:lifecycleHash, Bundle:bundleID, SecretOverlay:overlay,ImageEvidenceVersion:currentImageEvidenceVersion,ExternalImages:externalImages}
	target.SecretRevision = revision
	// Validate the full effective image set before invalidating the rollback
	// slot. The native image lock is a journal-owned execution artifact.
	var infraTargets map[string]runtimeTarget
	if !c.Automatic {
		if len(externalImages)>0 {
			c.infrastructureImageLock,err=stageInfrastructureImageLock(root,externalImages)
			if err!=nil{return err}
		}
		infraTargets,err=c.resolvedRuntimeTargets(ctx,root,infra,r,infraScope,infraReferences,true)
		if err!=nil{return err}
	}
	appScope:=applicationScope(r,slot)
	appTargets,err:=c.resolvedRuntimeTargets(ctx,root,app,r,appScope,selectImageReferences(r.Images,plan.ApplicationImages),true)
	if err!=nil{return err}
	// A leftover container of an earlier abandoned task must be retired
	// through the same verified maintenance operation used after commit.
	// Protect both retained slots and every persistent target of this release.
	if !c.Automatic&&len(plan.OneOffInfrastructure)>0{
		for _,service:=range plan.PersistentInfrastructure{retained.persistentServices[service]=true}
		if err:=c.reconcileInfrastructureContainers(ctx,retained);err!=nil{return err}
	}
	if err := beginDeployment(dir, &s, target,c.daemonID); err != nil { return err }
	for _,service:=range plan.PersistentInfrastructure {
		if target,ok:=infraTargets[service];ok{persistentTargets[service]=target}
	}
	verifyInfrastructure:=func()error{
		return c.verifyRunningContainers(ctx,root,r,infraScope,persistentTargets)
	}

	// Shared infrastructure is outside application rollback; its changes
	// are not reverted by recovery. All images use the same acquisition
	// transaction and startup never pulls or builds.
	if infra!="" && !c.Automatic {
		if len(infraTargets)>0 {
			if err = c.pullReleaseImages(ctx,root,dir,&s,infra,r,infraScope,infraTargets); err != nil {
				return fmt.Errorf("pull infrastructure images: %w", err)
			}
		}
		if len(plan.PersistentInfrastructure)>0 {
			upArgs:=append([]string{"up","-d","--no-build","--wait","--wait-timeout",strconv.Itoa(int(c.WaitTimeout.Seconds())),"--pull","never"},plan.PersistentInfrastructure...)
			if err = c.run(ctx, root, infra, r, "blue", upArgs...); err != nil {
				return fmt.Errorf("start project infrastructure: %w", err)
			}
		}
		if err:=verifyInfrastructure();err!=nil{return fmt.Errorf("validate shared infrastructure: %w",err)}
	}
	// externalResolution has already verified that any matching release
	// version has exactly the same manifest, bundle and image resolution.
	secretOnly:=s.ActiveVersion==r.Version
	if !secretOnly {
		if err = c.pullReleaseImages(ctx,root,dir,&s,app,r,appScope,appTargets); err != nil {
			return fmt.Errorf("pull release images: %w", err)
		}
	}
	if cfg.Lifecycle!=nil && !c.Automatic && !secretOnly {
		if err=c.runLifecycle(ctx,root,app,infra,infraReferences,r,slot,"before_start",cfg.Lifecycle.BeforeStart);err!=nil{return err}
		if len(cfg.Lifecycle.BeforeStart)>0 {
			if err:=verifyInfrastructure();err!=nil{return fmt.Errorf("validate shared infrastructure after before_start: %w",err)}
		}
	}
	upArgs := []string{"up", "-d", "--no-build", "--wait", "--wait-timeout", strconv.Itoa(int(c.WaitTimeout.Seconds())), "--remove-orphans", "--pull", "never"}
	// Every actual deployment replaces the inactive slot. Compose can
	// otherwise reuse a container whose service hash is unchanged even
	// though a top-level bind-mounted secret now points at another snapshot.
	// Exact unchanged releases returned earlier, before any recreation.
	upArgs=append(upArgs,"--force-recreate")
	if err = c.run(ctx, root, app, r, slot, upArgs...); err != nil {
		return fmt.Errorf("start inactive slot: %w", err)
	}
	if err = c.verifyRunningContainers(ctx,root,r,appScope,appTargets); err != nil {
		return fmt.Errorf("validate inactive slot: %w", err)
	}
	if err:=verifyInfrastructure();err!=nil{return fmt.Errorf("validate shared infrastructure before cutover: %w",err)}
	if cfg.Lifecycle!=nil && !c.Automatic {
		if err=c.runLifecycle(ctx,root,app,infra,infraReferences,r,slot,"before_switch",cfg.Lifecycle.BeforeSwitch);err!=nil{return err}
		// Recheck after the last lifecycle hook, before switching.
		if len(cfg.Lifecycle.BeforeSwitch)>0 {
			if err = c.verifyRunningContainers(ctx,root,r,appScope,appTargets); err != nil {
				return fmt.Errorf("validate inactive slot: %w", err)
			}
			if err:=verifyInfrastructure();err!=nil{return fmt.Errorf("validate shared infrastructure after before_switch: %w",err)}
		}
	}
	return c.switchTransition(ctx, root, dir, s, r.Project)
}

func (c Controller) Rollback(ctx context.Context, project string) error {
	c = c.defaults()
	if !projectPattern.MatchString(project) {
		return fmt.Errorf("invalid project %q", project)
	}
	root, dir, err := c.rootAndState()
	if err != nil { return err }
	unlock, err := c.lockDeployment(root,dir)
	if err != nil { return err }
	defer unlock()
	s, err := readState(dir)
	if err != nil { return err }
	if err:=validateTransition(s,project);err!=nil{return err}
	if err:=c.verifyHost(ctx,root,s);err!=nil{return err}
	if err := c.recoverTransition(ctx, root, dir, project, &s, ""); err != nil { return err }
	if s.PreviousVersion == "" {
		return errors.New("no previous release available for rollback")
	}
	if _, err := retainedSlotRoot(root, s.active(project)); err != nil { return err }
	previous := s.previous(project)
	if previous.Slot != otherSlot(s.ActiveSlot) {
		return errors.New("previous release is not in the inactive slot")
	}
	source, err := retainedSlotRoot(root, previous)
	if err != nil { return err }
	if err := c.verifyApplicationContainers(ctx, root, filepath.Join(source,"deploy","compose.yml"), previous.Release, previous.Slot); err != nil {
		return fmt.Errorf("previous release cannot safely receive traffic: %w", err)
	}
	if err = c.edge(root).Ensure(ctx); err != nil { return err }
	s.Pending = &transition{Operation:operationRollback, Target:previous}
	return c.switchTransition(ctx, root, dir, s, project)
}
