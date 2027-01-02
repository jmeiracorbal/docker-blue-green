package deploy

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// HistoricalBundle identifies an independently authenticated archive of the
// actual deployed contract. Version and digest are mandatory; neither the
// incoming deploy/ directory nor a reconstructed contract is evidence.
type HistoricalBundle struct {
	Root    string
	Version string
	SHA256  string
}

// Migration explicitly adopts the historical active and (when present)
// previous release. Both are checked before any deployment state is replaced.
type Migration struct {
	Project  string
	Active   HistoricalBundle
	Previous HistoricalBundle
}

type historicalSlot struct {
	release   Release
	slot      string
	hash      string
	lifecycle string
	revision  string
	overlay   string
	bundle    string
	imageEvidenceVersion int
	externalImages map[string]string
	evidence  HistoricalBundle
}

type preparedMigration struct {
	temp string
	id   string
	hash string
}

func (c Controller) Migrate(ctx context.Context, m Migration) (result error) {
	if !projectPattern.MatchString(m.Project) {
		return errors.New("invalid migration project")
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
	state, err := readState(dir)
	if err != nil {
		return err
	}
	if state.Phase != "" || state.Pending != nil {
		return errors.New("cannot migrate an incomplete deployment")
	}
	if state.ActiveVersion == "" {
		return errors.New("cannot migrate before an initial deployment")
	}
	if err:=c.verifyHost(ctx,root,state);err!=nil{return err}

	active := historicalSlot{
		release: Release{Project: m.Project, Version: state.ActiveVersion, Images: state.ActiveImages, Routes: state.ActiveRoutes},
		slot: state.ActiveSlot, hash: state.ActiveHash, lifecycle: state.ActiveLifecycleHash,
		revision: state.ActiveSecretRevision, overlay: state.ActiveSecretOverlay, bundle: state.ActiveBundle, imageEvidenceVersion:state.ActiveImageEvidenceVersion,externalImages:state.ActiveExternalImages,evidence: m.Active,
	}
	previous := historicalSlot{
		release: Release{Project: m.Project, Version: state.PreviousVersion, Images: state.PreviousImages, Routes: state.PreviousRoutes},
		slot: state.PreviousSlot, hash: state.PreviousHash, lifecycle: state.PreviousLifecycleHash,
		revision: state.PreviousSecretRevision, overlay: state.PreviousSecretOverlay, bundle: state.PreviousBundle, imageEvidenceVersion:state.PreviousImageEvidenceVersion,externalImages:state.PreviousExternalImages,evidence: m.Previous,
	}
	hasPrevious := previous.release.Version != ""
	if !hasPrevious {
		if previous.slot != "" || previous.hash != "" || previous.lifecycle != "" || previous.revision != "" ||
			previous.overlay != "" || previous.bundle != "" || len(previous.release.Images) != 0 ||
			len(previous.release.Routes) != 0 || len(previous.externalImages)!=0 || previous.imageEvidenceVersion!=historicalImageEvidenceVersion || m.Previous != (HistoricalBundle{}) {
			return errors.New("previous release state or evidence is incomplete")
		}
	} else if previous.slot == active.slot {
		return errors.New("active and previous releases must occupy different slots")
	}
	if hasPrevious && (active.bundle == "") != (previous.bundle == "") {
		return errors.New("partially migrated deployment state; refusing to rewrite history")
	}

	slots := []historicalSlot{active}
	if hasPrevious {
		slots = append(slots, previous)
	}
	prepared := make([]preparedMigration, 0, len(slots))
	defer func() {
		for _, p := range prepared {
			result = errors.Join(result, removePreparedBundle(p.temp))
		}
	}()
	for _, slot := range slots {
		p, err := c.prepareHistoricalSlot(ctx, root, slot)
		if err != nil {
			return fmt.Errorf("release %s in slot %s: %w", slot.release.Version, slot.slot, err)
		}
		prepared = append(prepared, p)
	}
	if state.ActiveBundle != "" {
		// A retry validates the same evidence and retained history without
		// rewriting state or touching any running service.
		return nil
	}

	created := make([]string, 0, len(prepared))
	for _, p := range prepared {
		dest, isNew, err := publishDeploymentBundle(root, p.temp, p.id)
		if isNew {
			created = append(created, dest)
		}
		if err != nil {
			var cleanupErr error
			for _, path := range created {
				cleanupErr = errors.Join(cleanupErr, removePreparedBundle(path))
			}
			cleanupErr = errors.Join(cleanupErr, syncDirectory(filepath.Join(root, ".bluegreen", "bundles")))
			return errors.Join(err, cleanupErr)
		}
	}
	state.ActiveBundle, state.ActiveHash = prepared[0].id, prepared[0].hash
	if hasPrevious {
		state.PreviousBundle, state.PreviousHash = prepared[1].id, prepared[1].hash
	}
	// The bundles are durable before the one state commit. If state writing
	// reports an error after rename, do not remove potentially referenced
	// bundles. The same evidence can safely be retried.
	if err := saveState(dir, state); err != nil {
		return fmt.Errorf("persist migrated deployment state: %w", err)
	}
	return nil
}

func (c Controller) prepareHistoricalSlot(ctx context.Context, root string, slot historicalSlot) (prepared preparedMigration, result error) {
	var p preparedMigration
	if err := Validate(slot.release); err != nil {
		return p, err
	}
	if slot.slot != "blue" && slot.slot != "green" {
		return p, errors.New("invalid persisted slot")
	}
	e := slot.evidence
	if e.Root == "" || e.Version != slot.release.Version || !bundleIDPattern.MatchString(e.SHA256) {
		return p, errors.New("historical archive, exact persisted version and expected SHA-256 are required")
	}
	source, err := historicalSource(root, e.Root)
	if err != nil {
		return p, err
	}
	if slot.revision != "" && !bundleIDPattern.MatchString(slot.revision) {
		return p, errors.New("invalid persisted secret revision")
	}
	oldHash := releaseHashForRevision(slot.release, slot.revision)
	if err:=validateImageEvidence(slot.imageEvidenceVersion,slot.externalImages);err!=nil{return p,err}
	newHash := deploymentIdentity(slot.release,slot.revision,e.SHA256,slot.imageEvidenceVersion,slot.externalImages)
	if slot.bundle == "" {
		if slot.imageEvidenceVersion!=historicalImageEvidenceVersion||slot.hash != oldHash {
			return p, errors.New("persisted legacy release hash does not match its manifest")
		}
	} else {
		if slot.bundle != e.SHA256 || slot.hash != newHash {
			return p, errors.New("evidence differs from the adopted release identity")
		}
		if _, err := bundleDirectory(root, slot.bundle); err != nil {
			return p, err
		}
	}
	temp, id, err := prepareDeploymentBundle(root, source, e.SHA256)
	if err != nil {
		return p, err
	}
	complete := false
	defer func() {
		if !complete {
			result = errors.Join(result, removePreparedBundle(temp))
		}
	}()
	cfg, err := validateReleaseContract(temp, slot.release,slot.imageEvidenceVersion)
	if err != nil {
		return p, err
	}
	if err:=validateRetainedExternalImages(temp,cfg,slot.imageEvidenceVersion,slot.externalImages);err!=nil{return p,err}
	fingerprint, err := lifecycleFingerprint(cfg.Lifecycle)
	if err != nil {
		return p, err
	}
	if fingerprint != slot.lifecycle {
		return p, errors.New("historical lifecycle differs from persisted release")
	}
	if err := validateRetainedSecrets(root, temp, cfg, slot.release, slot.slot, slot.revision, slot.overlay); err != nil {
		return p, err
	}
	if err := c.verifyApplicationContainers(ctx, root, filepath.Join(temp, "deploy", "compose.yml"), slot.release, slot.slot); err != nil {
		return p, err
	}
	complete = true
	return preparedMigration{temp: temp, id: id, hash: newHash}, nil
}

func historicalSource(root, archive string) (string, error) {
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	source, err := filepath.Abs(archive)
	if err != nil {
		return "", err
	}
	source, err = filepath.EvalSymlinks(source)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(base, source)
	if err != nil {
		return "", err
	}
	if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("historical archive must be outside the mutable deployment root")
	}
	// Also reject a parent archive whose deploy directory contains the
	// deployment root itself.
	rel, err = filepath.Rel(filepath.Join(source, "deploy"), base)
	if err != nil {
		return "", err
	}
	if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("historical archive overlaps the deployment root")
	}
	return source, nil
}

