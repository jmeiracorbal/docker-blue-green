package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// FileUpdate is a proposed replacement of an existing project file.
type FileUpdate struct {
	Path string
	Original, Data []byte
}

type stagedUpdate struct {
	target, next, previous string
}

type FileUpdates struct {
	root string
	changes []FileUpdate
	staged []stagedUpdate
}

func checkUpdate(root string, change FileUpdate) (os.FileMode, error) {
	target := filepath.Join(root, change.Path)
	info, err := os.Lstat(target)
	if err != nil { return 0, err }
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("project file %s must be regular", change.Path)
	}
	current, err := os.ReadFile(target)
	if err != nil { return 0, err }
	if !bytes.Equal(current, change.Original) {
		return 0, fmt.Errorf("project file %s changed while configuring", change.Path)
	}
	return info.Mode().Perm(), nil
}

func stageFile(target string, data []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(target), ".bluegreen-update-")
	if err != nil { return "", err }
	name := f.Name()
	keep := false
	defer func() {
		_ = f.Close()
		if !keep { _ = os.Remove(name) }
	}()
	if err := f.Chmod(mode); err != nil { return "", err }
	if _, err := f.Write(data); err != nil { return "", err }
	if err := f.Sync(); err != nil { return "", err }
	if err := f.Close(); err != nil { return "", err }
	keep = true
	return name, nil
}

// PrepareFileUpdates checks the originals and stages all changed files
// before any project file is replaced. Close removes uncommitted staging.
func PrepareFileUpdates(root string, changes []FileUpdate) (*FileUpdates, error) {
	p := &FileUpdates{root: root, changes: changes}
	ready := false
	defer func() { if !ready { p.Close() } }()
	seen := map[string]bool{}
	for _, change := range changes {
		path := filepath.Clean(change.Path)
		if !filepath.IsLocal(path) || path == "." || seen[path] {
			return nil, fmt.Errorf("invalid or duplicate project update %q", change.Path)
		}
		seen[path] = true
		mode, err := checkUpdate(root, change)
		if err != nil { return nil, err }
		if bytes.Equal(change.Original, change.Data) { continue }
		target := filepath.Join(root, path)
		next, err := stageFile(target, change.Data, mode)
		if err != nil { return nil, err }
		p.staged = append(p.staged, stagedUpdate{target: target, next: next})
		previous, err := stageFile(target, change.Original, mode)
		if err != nil { return nil, err }
		p.staged[len(p.staged)-1].previous = previous
	}
	ready = true
	return p, nil
}

// Commit rechecks all originals before publishing. If a replacement fails,
// restore earlier replacements from the staged originals. This is not a
// crash-atomic filesystem transaction.
func (p *FileUpdates) Commit() error {
	for _, change := range p.changes {
		if _, err := checkUpdate(p.root, change); err != nil { return err }
	}
	for i, item := range p.staged {
		if err := os.Rename(item.next, item.target); err != nil {
			failures := []error{err}
			for j := i-1; j >= 0; j-- {
				previous := &p.staged[j]
				if restoreErr := os.Rename(previous.previous, previous.target); restoreErr != nil {
					failures = append(failures, fmt.Errorf("restore %s from %s: %w", previous.target, previous.previous, restoreErr))
					previous.previous = "" // preserve recovery material
				}
			}
			return errors.Join(failures...)
		}
	}
	return nil
}

func (p *FileUpdates) Close() {
	for _, item := range p.staged {
		if item.next != "" { _ = os.Remove(item.next) }
		if item.previous != "" { _ = os.Remove(item.previous) }
	}
}
