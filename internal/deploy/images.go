package deploy

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// pruneImages removes the local images of this project's repositories that no
// retained release references. Rollback restores the previous release without
// pulling, so the active and previous releases are kept; every older digest,
// including ones pulled by a deployment that never became active, is removed.
// Only repositories named by those two releases are inspected, so images of
// other projects, shared infrastructure and the Edge are never candidates.
// Callers must hold the state lock and pass stable state.
func (c Controller) pruneImages(ctx context.Context, root string, s State, project string) error {
	if s.Pending != nil || s.Phase != "" {
		return errors.New("cannot prune images of an incomplete transaction")
	}
	active := s.active(project)
	keep := make(map[string]bool)
	repositories := make(map[string]bool)
	for _, record := range []slotRecord{active, s.previous(project)} {
		for _, reference := range record.Release.Images {
			repository, _, ok := strings.Cut(reference, "@")
			if !ok || repository == "" {
				continue
			}
			keep[reference] = true
			repositories[repository] = true
		}
	}
	names := make([]string, 0, len(repositories))
	for repository := range repositories {
		names = append(names, repository)
	}
	sort.Strings(names)
	environment := c.environment(active.Release, active.Slot)
	var failures []error
	for _, repository := range names {
		listing, err := c.Runner.Output(ctx, root, environment, "docker", "image", "ls", "--no-trunc", "--digests", "--format", "{{.Repository}}@{{.Digest}}", repository)
		if err != nil {
			failures = append(failures, fmt.Errorf("list images of %s: %w", repository, err))
			continue
		}
		var stale []string
		seen := make(map[string]bool)
		for _, reference := range strings.Fields(listing) {
			if !strings.HasPrefix(reference, repository+"@sha256:") || keep[reference] || seen[reference] {
				continue
			}
			seen[reference] = true
			stale = append(stale, reference)
		}
		if len(stale) == 0 {
			continue
		}
		sort.Strings(stale)
		if err := c.Runner.Run(ctx, root, environment, "docker", append([]string{"image", "rm"}, stale...)...); err != nil {
			failures = append(failures, fmt.Errorf("remove old images of %s: %w", repository, err))
		}
	}
	return errors.Join(failures...)
}
