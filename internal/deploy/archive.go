package deploy

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// PackBundle packages only deploy/ and returns the existing content-addressed
// identity (paths, ordinary permission bits, and bytes), independently of
// the tar/gzip representation. No owner or group identity is transported.
func PackBundle(root, output string) (identity string, result error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	output, err = filepath.Abs(output)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(filepath.Join(root, "deploy"), output)
	if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return "", errors.New("bundle archive must be outside deploy")
	}
	id, err := BundleDigest(root)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(filepath.Dir(output), ".archive-")
	if err != nil {
		return "", err
	}
	defer func() {
		if err := os.Remove(file.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}()
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	err = filepath.WalkDir(filepath.Join(root, "deploy"), func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if err := validateBundleEntry(info); err != nil {
			return err
		}
		name, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		h := &tar.Header{Name: filepath.ToSlash(name), Mode: int64(info.Mode().Perm()), Typeflag: tar.TypeReg, Size: info.Size(), Format: tar.FormatPAX}
		if info.IsDir() {
			h.Typeflag, h.Size = tar.TypeDir, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		_, err = io.Copy(tw, f)
		return errors.Join(err, f.Close())
	})
	err = errors.Join(err, tw.Close(), gz.Close(), file.Sync(), file.Close())
	if err != nil {
		return "", err
	}
	if err := os.Rename(file.Name(), output); err != nil {
		return "", err
	}
	return id, syncDirectory(filepath.Dir(output))
}

type archiveDirectory struct {
	path string
	mode os.FileMode
}

// extractBundle writes into a new private directory owned by the caller.
// A directory must be declared before its children. We never follow links,
// restore ownership, extract outside deploy/, or merge with an existing tree.
func extractBundle(archive, dest, expected string) error {
	if !bundleIDPattern.MatchString(expected) {
		return errors.New("invalid expected deployment bundle digest")
	}
	f, err := os.Open(archive)
	if err != nil {
		return errors.New("deployment archive unavailable")
	}
	defer f.Close()
	br := bufio.NewReader(f)
	gz, err := gzip.NewReader(br)
	if err != nil {
		return errors.New("invalid compressed deployment archive")
	}
	defer gz.Close()
	gz.Multistream(false)
	tr := tar.NewReader(gz)
	seen := map[string]bool{}
	var dirs []archiveDirectory
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.New("invalid deployment archive entry")
		}
		name := strings.TrimSuffix(h.Name, "/")
		if name == "" || name != path.Clean(name) || strings.ContainsAny(name, "\\\x00") ||
			(name != "deploy" && !strings.HasPrefix(name, "deploy/")) ||
			h.Mode < 0 || h.Mode & ^int64(0777) != 0 || h.Linkname != "" {
			return errors.New("unsafe deployment archive entry")
		}
		for key := range h.PAXRecords {
			if key != "path" && key != "size" {
				return errors.New("unsupported deployment archive metadata")
			}
		}
		if _, exists := seen[name]; exists || (name == "deploy" && h.Typeflag != tar.TypeDir) {
			return errors.New("duplicate or invalid deployment archive entry")
		}
		if name != "deploy" && !seen[path.Dir(name)] {
			return errors.New("deployment archive parent is not a declared directory")
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		mode := os.FileMode(h.Mode)
		switch h.Typeflag {
		case tar.TypeDir:
			if h.Size != 0 {
				return errors.New("invalid deployment archive directory")
			}
			if err := os.Mkdir(target, 0700); err != nil {
				return err
			}
			dirs = append(dirs, archiveDirectory{target, mode})
			seen[name] = true
		case tar.TypeReg:
			out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, tr)
			if err == nil {
				err = out.Chmod(mode)
			}
			if err == nil {
				err = out.Sync()
			}
			if err := errors.Join(err, out.Close()); err != nil {
				return err
			}
			seen[name] = false
		default:
			return errors.New("unsupported deployment archive entry type")
		}
	}
	// Read through gzip's checksum, and reject trailing tar or gzip streams.
	n, err := io.Copy(io.Discard, gz)
	if err != nil || n != 0 {
		return errors.New("invalid deployment archive trailer")
	}
	if _, err := br.Peek(1); err != io.EOF {
		return errors.New("unexpected data after deployment archive")
	}
	if !seen["deploy"] {
		return errors.New("deployment archive has no deploy directory")
	}
	for i := len(dirs)-1; i >= 0; i-- {
		if err := os.Chmod(dirs[i].path, dirs[i].mode); err != nil {
			return err
		}
		if err := syncDirectory(dirs[i].path); err != nil {
			return err
		}
	}
	actual, err := BundleDigest(dest)
	if err != nil {
		return fmt.Errorf("verify deployment bundle: %w", err)
	}
	if actual != expected {
		return errors.New("received deployment bundle contents or permissions do not match the expected SHA-256")
	}
	return syncDirectory(dest)
}

func prepareArchiveBundle(root, archive, expected string) (string, error) {
	temp, err := newPreparedBundle(root)
	if err != nil {
		return "", err
	}
	if err := extractBundle(archive, temp, expected); err != nil {
		return "", errors.Join(err, removePreparedBundle(temp))
	}
	return temp, nil
}
