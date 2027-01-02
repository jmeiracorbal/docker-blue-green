package deploy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
)

const (
	phasePreparing = "preparing"
	phaseSwitching = "switching"
	operationDeploy = "deploy"
	operationRollback = "rollback"
)

// slotRecord is the complete immutable identity needed to recover an operation
// without consulting the incoming deployment directory or resolving new secrets.
type slotRecord struct {
	Release Release `json:"release"`
	Slot string `json:"slot"`
	Hash string `json:"hash"`
	LifecycleHash string `json:"lifecycle_hash,omitempty"`
	SecretRevision string `json:"secret_revision,omitempty"`
	SecretOverlay string `json:"secret_overlay,omitempty"`
	Bundle string `json:"bundle"`
	ImageEvidenceVersion int `json:"image_evidence_version,omitempty"`
	ExternalImages map[string]string `json:"external_images,omitempty"`
}

type transition struct {
	Operation string `json:"operation"`
	Target slotRecord `json:"target"`
	PullIntent []string `json:"pull_intent,omitempty"`
	AcquiredImages []string `json:"acquired_images,omitempty"`
}

func (s State) active(project string) slotRecord {
	return slotRecord{
		Release: Release{Project: project, Version: s.ActiveVersion, Images: s.ActiveImages, Routes: s.ActiveRoutes},
		Slot: s.ActiveSlot, Hash: s.ActiveHash, LifecycleHash: s.ActiveLifecycleHash,
		SecretRevision: s.ActiveSecretRevision, SecretOverlay: s.ActiveSecretOverlay, Bundle: s.ActiveBundle, ImageEvidenceVersion:s.ActiveImageEvidenceVersion,ExternalImages:s.ActiveExternalImages,
	}
}

func (s State) previous(project string) slotRecord {
	return slotRecord{
		Release: Release{Project: project, Version: s.PreviousVersion, Images: s.PreviousImages, Routes: s.PreviousRoutes},
		Slot: s.PreviousSlot, Hash: s.PreviousHash, LifecycleHash: s.PreviousLifecycleHash,
		SecretRevision: s.PreviousSecretRevision, SecretOverlay: s.PreviousSecretOverlay, Bundle: s.PreviousBundle, ImageEvidenceVersion:s.PreviousImageEvidenceVersion,ExternalImages:s.PreviousExternalImages,
	}
}

func (s *State) setPrevious(p slotRecord) {
	s.PreviousSlot, s.PreviousVersion, s.PreviousHash = p.Slot, p.Release.Version, p.Hash
	s.PreviousImages, s.PreviousRoutes = p.Release.Images, p.Release.Routes
	s.PreviousExternalImages=p.ExternalImages
	s.PreviousImageEvidenceVersion=p.ImageEvidenceVersion
	s.PreviousLifecycleHash, s.PreviousBundle = p.LifecycleHash, p.Bundle
	s.PreviousSecretRevision, s.PreviousSecretOverlay = p.SecretRevision, p.SecretOverlay
}

func (s State) committed(project string) State {
	target := s.Pending.Target
	next := State{
		ActiveSlot: target.Slot, ActiveVersion: target.Release.Version, ActiveHash: target.Hash,
		ActiveImages: target.Release.Images, ActiveRoutes: target.Release.Routes, ActiveExternalImages:target.ExternalImages,ActiveImageEvidenceVersion:target.ImageEvidenceVersion,
		ActiveLifecycleHash: target.LifecycleHash, ActiveBundle: target.Bundle,
		ActiveSecretRevision: target.SecretRevision, ActiveSecretOverlay: target.SecretOverlay,
		AutoReconcilePaused: s.Pending.Operation == operationRollback,
		ImageInventory:s.ImageInventory,
	}
	next.setPrevious(s.active(project))
	return next
}

// retainedSlotRoot verifies persisted release identity, contract and local
// secret snapshot metadata before a retained slot can affect Docker or Edge.
func retainedSlotRoot(root string, record slotRecord) (string, error) {
	if record.Slot != "blue" && record.Slot != "green" {
		return "", errors.New("invalid retained slot")
	}
	if err := Validate(record.Release); err != nil {
		return "", err
	}
	if record.SecretRevision != "" && !bundleIDPattern.MatchString(record.SecretRevision) {
		return "", errors.New("invalid retained secret revision")
	}
	if err:=validateImageEvidence(record.ImageEvidenceVersion,record.ExternalImages);err!=nil{return "",err}
	if record.Hash != deploymentIdentity(record.Release, record.SecretRevision, record.Bundle,record.ImageEvidenceVersion,record.ExternalImages) {
		return "", errors.New("retained release identity differs from persisted hash")
	}
	source, err := bundleDirectory(root, record.Bundle)
	if err != nil {
		return "", err
	}
	if err:=record.verifyContract(root,source);err!=nil{return "",err}
	return source,nil
}

// verifyContract is shared by retained slots and explicit historical
// adoption. The caller must first verify the release identity and archive.
func (record slotRecord) verifyContract(root,source string)error{
    cfg,err:=validateResolvedContract(source,record.Release,record.ImageEvidenceVersion,record.ExternalImages)
    if err!=nil{return err}
    fingerprint,err:=lifecycleFingerprint(cfg.Lifecycle)
    if err!=nil{return err}
    if fingerprint!=record.LifecycleHash{return errors.New("retained lifecycle differs from persisted hash")}
    return validateRetainedSecrets(root,source,cfg,record.Release,record.Slot,record.SecretRevision,record.SecretOverlay)
}

func validateTransition(s State, project string) error {
    if err:=validateImageInventory(s.ImageInventory,project);err!=nil{return err}
    active, previous := s.active(project), s.previous(project)
    empty := (State{}).active(project)
    for _, record := range []slotRecord{active, previous} {
        if record.Release.Version == "" {
            if !reflect.DeepEqual(record, empty) {
                return errors.New("incomplete persisted release identity")
            }
            continue
        }
        if record.Slot != "blue" && record.Slot != "green" {
            return errors.New("invalid persisted slot")
        }
        if err := Validate(record.Release); err != nil { return err }
        if err:=validateImageEvidence(record.ImageEvidenceVersion,record.ExternalImages);err!=nil{return err}
        if record.ImageEvidenceVersion==currentImageEvidenceVersion&&s.ImageInventory==nil{return errors.New("current slot has no image inventory")}
    }
    if previous.Release.Version != "" && (active.Release.Version == "" || previous.Slot == active.Slot) {
        return errors.New("previous release must occupy a distinct inactive slot")
    }
	if s.Pending == nil {
		if s.Phase != "" {
			return errors.New("incomplete transaction journal; refusing recovery")
		}
		return nil
	}
	p := s.Pending
	if err:=validateImageEvidence(p.Target.ImageEvidenceVersion,p.Target.ExternalImages);err!=nil{return err}
	if err:=validatePullEvidence(s.ImageInventory,p);err!=nil{return err}
	if p.Target.Release.Project != project || p.Target.Slot != otherSlot(s.ActiveSlot) {
		return errors.New("transaction target differs from the requested project or inactive slot")
	}
	switch p.Operation {
	case operationDeploy:
		if p.Target.ImageEvidenceVersion!=currentImageEvidenceVersion{return errors.New("historical incomplete deployment must be recovered with its original engine before upgrade")}
        if s.ImageInventory==nil{return errors.New("current deployment has no image inventory")}
		if s.Phase != phasePreparing && s.Phase != phaseSwitching {
			return errors.New("invalid deployment transaction phase")
		}
		if !reflect.DeepEqual(s.previous(project), (State{}).previous(project)) {
			return errors.New("deployment transaction must invalidate the previous slot")
		}
	case operationRollback:
		if s.Phase != phaseSwitching || s.ActiveVersion == "" || !reflect.DeepEqual(p.Target, s.previous(project)) {
			return errors.New("rollback transaction differs from retained history")
		}
	default:
		return errors.New("unknown deployment transaction operation")
	}
	return nil
}

// beginDeployment persists intent and invalidates the previous slot before
// any command can mutate that slot. Two slots cannot retain three releases.
func beginDeployment(dir string, s *State, target slotRecord,daemonID string) error {
	if err:=s.rememberEvictedGeneration(target.Release.Project,daemonID);err!=nil{return err}
	s.ImageInventory.Recovered=nil
	s.setPrevious(slotRecord{})
	s.Pending = &transition{Operation: operationDeploy, Target: target}
	s.Phase = phasePreparing
	return saveState(dir, *s)
}

// switchTransition is the only traffic cutover path for deploy and rollback.
// The stable state is never replaced before Caddy has acknowledged the reload.
func (c Controller) switchTransition(ctx context.Context, root, dir string, s State, project string) error {
	s.Phase = phaseSwitching
	if s.Pending!=nil&&len(s.Pending.PullIntent)!=0{return errors.New("unresolved image pull evidence before cutover")}
	if err := validateTransition(s, project); err != nil {
		return err
	}
	if err := saveState(dir, s); err != nil {
		return err
	}
	target := s.Pending.Target
	if err := c.setRoutes(ctx, root, target.Release, target.Slot, target.Release.Routes); err != nil {
		return fmt.Errorf("switch Caddy traffic: %w", err)
	}
	next := s.committed(project)
	if err := saveState(dir, next); err != nil {
		return fmt.Errorf("traffic switched but state commit is uncertain; recover before retrying: %w", err)
	}
	if err := pruneRetainedState(root, next, ""); err != nil {
		return err
	}
	if err := c.reconcileImages(ctx, root, next, project); err != nil {
		return fmt.Errorf("traffic switched; prune old images: %w", err)
	}
	return nil
}

// recoverTransition always returns to the last committed release. The pending
// destination is not inferred from the current route file or incoming files.
// Until all recovery operations succeed the journal remains durable.
func (c Controller) recoverTransition(ctx context.Context, root, dir, project string, s *State, protected string) error {
	if err := validateTransition(*s, project); err != nil {
		return err
	}
	if s.Pending == nil {
		return nil
	}
	p := s.Pending
	targetRoot, err := retainedSlotRoot(root, p.Target)
	if err != nil {
		return fmt.Errorf("validate pending release: %w", err)
	}
	active := s.active(project)
	if active.Release.Version != "" {
		activeRoot, err := retainedSlotRoot(root, active)
		if err != nil {
			return fmt.Errorf("validate committed release: %w", err)
		}
		if err := c.verifyApplicationContainers(ctx, root, filepath.Join(activeRoot, "deploy", "compose.yml"), active.Release, active.Slot); err != nil {
			return fmt.Errorf("committed release cannot safely receive traffic: %w", err)
		}
	}
	if p.Operation==operationDeploy {
		// Complete a durable acquisition observation after an interrupted pull.
		if err:=c.observePull(ctx,root,dir,s);err!=nil{return err}
	}
	if err := c.edge(root).Ensure(ctx); err != nil {
		return err
	}
	if err := c.setRoutes(ctx, root, active.Release, active.Slot, active.Release.Routes); err != nil {
		return fmt.Errorf("restore committed traffic: %w", err)
	}
	if p.Operation == operationDeploy {
		c.SecretOverlay = p.Target.SecretOverlay
		// Remove only the abandoned inactive application project; never
		// delete volumes or shared infrastructure. Keep its artifacts until
		// Compose confirms cleanup so recovery can be retried.
		if err := c.run(ctx, root, filepath.Join(targetRoot, "deploy", "compose.yml"), p.Target.Release, p.Target.Slot, "down", "--remove-orphans"); err != nil {
			return fmt.Errorf("remove abandoned inactive slot: %w", err)
		}
		if len(p.AcquiredImages)>0 {
			// Only observed acquisitions become deletion candidates.
			s.ImageInventory.queue(p.AcquiredImages)
		}
        // An exact active release already owns its resolved references;
        // secret-only failure must not create another resolution record.
        if len(p.Target.ExternalImages)>0&&p.Target.Release.Version!=active.Release.Version{
            target:=p.Target
            s.ImageInventory.Recovered=&recoveredImageResolution{
                Release:target.Release,Bundle:target.Bundle,ExternalImages:target.ExternalImages,
                Identity:deploymentIdentity(target.Release,"",target.Bundle,currentImageEvidenceVersion,target.ExternalImages),
            }
        }
	}
	s.Phase, s.Pending = "", nil
	if err := saveState(dir, *s); err != nil {
		return err
	}
	return pruneRetainedState(root, *s, protected)
}

// Recover is safe after an uncertain command result. Unlike invoking rollback
// twice, it never reverses a successfully committed release.
func (c Controller) Recover(ctx context.Context, project string) error {
	if !projectPattern.MatchString(project) {
		return errors.New("invalid project")
	}
	c = c.defaults()
	root, dir, err := c.rootAndState()
	if err != nil {
		return err
	}
	unlock, err := c.lockDeployment(root,dir)
	if err != nil {
		return err
	}
	defer unlock()
	s, err := readState(dir)
	if err != nil {
		return err
	}
	if err := validateTransition(s, project); err != nil { return err }
	if err:=c.verifyHost(ctx,root,s);err!=nil{return err}
    if s.Pending != nil {
        if err:=c.recoverTransition(ctx,root,dir,project,&s,"");err!=nil{return err}
    }
	for _, record := range []slotRecord{s.active(project),s.previous(project)} {
        if record.Release.Version != "" {
            if _, err := retainedSlotRoot(root,record); err != nil { return err }
        }
    }
	if err:=pruneRetainedState(root,s,"");err!=nil{return err}
    return c.reconcileImages(ctx,root,s,project)
}

// Only stable state is eligible for pruning. Callers must hold the state lock.
func pruneRetainedState(root string, s State, protected string) error {
	if s.Pending != nil || s.Phase != "" {
		return errors.New("cannot prune an incomplete transaction")
	}
	// A failed state write may have renamed state.json but not durably
    // synced its parent. Do not remove referenced artifacts until the
    // visible stable state is durable across a second interruption.
    if err := syncDirectory(filepath.Join(root,".bluegreen")); err != nil {
        return fmt.Errorf("confirm durable state before pruning: %w",err)
    }
	if err:=removeInfrastructureImageLock(root);err!=nil{return err}
	if err := pruneSnapshots(root, s); err != nil {
		return fmt.Errorf("prune stale secret snapshots: %w", err)
	}
	if err := pruneDeploymentBundles(root, s, protected); err != nil {
		return fmt.Errorf("prune stale deployment bundles: %w", err)
	}
	return nil
}
