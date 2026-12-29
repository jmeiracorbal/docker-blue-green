package deploy

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func receiveTestArchive(root, archive, expected string) (string, string, error) {
	temp, err := prepareArchiveBundle(root,archive,expected)
	if err != nil { return "", "", err }
	defer removePreparedBundle(temp)
	dest, _, err := publishDeploymentBundle(root,temp,expected)
	return dest, expected, err
}

func TestArchivePreservesBundleIdentityAndPermissions(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	dir := filepath.Join(source, "deploy")
	if err := os.Mkdir(dir, 0755); err != nil { t.Fatal(err) }
	if err := os.Chmod(dir, 0755); err != nil { t.Fatal(err) }
	for name, mode := range map[string]os.FileMode{"public":0644, "private":0600, "executable":0755} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(name), 0600); err != nil { t.Fatal(err) }
		if err := os.Chmod(p, mode); err != nil { t.Fatal(err) }
	}
	archive := filepath.Join(root, "deploy.tgz")
	id, err := PackBundle(source, archive)
	if err != nil { t.Fatal(err) }
	dest, received, err := receiveTestArchive(root, archive, id)
	if err != nil || received != id { t.Fatalf("receive: %s %v", received, err) }
	for name, mode := range map[string]os.FileMode{"public":0644, "private":0600, "executable":0755} {
		info, err := os.Stat(filepath.Join(dest, "deploy", name))
		if err != nil || info.Mode().Perm() != mode { t.Fatalf("mode mismatch for %s: %v", name, err) }
	}
	again, _, err := receiveTestArchive(root, archive, id)
	if err != nil || again != dest { t.Fatalf("archive not idempotent: %v", err) }
	if _, err := os.Stat(filepath.Join(root, "deploy")); !os.IsNotExist(err) { t.Fatal("archive left mutable deploy files") }
	if _, _, err := receiveTestArchive(root, archive, strings.Repeat("0", 64)); err == nil { t.Fatal("accepted incorrect digest") }
	if _, err := bundleDirectory(root, id); err != nil { t.Fatal("invalid receipt damaged retained bundle:", err) }
	entries, err := os.ReadDir(filepath.Join(root, ".bluegreen", "bundles"))
	if err != nil || len(entries) != 1 || entries[0].Name() != id { t.Fatalf("invalid receipt left artifacts: %v %v", entries, err) }
}

func TestArchiveRejectsUnsafeEntries(t *testing.T) {
	for name, entry := range map[string]tar.Header{
		"escape": {Name:"deploy/../outside", Typeflag:tar.TypeReg, Mode:0644},
		"absolute": {Name:"/outside", Typeflag:tar.TypeReg, Mode:0644},
		"symlink": {Name:"deploy/link", Typeflag:tar.TypeSymlink, Linkname:"/etc/passwd", Mode:0777},
		"hardlink": {Name:"deploy/link", Typeflag:tar.TypeLink, Linkname:"deploy", Mode:0644},
		"special": {Name:"deploy/file", Typeflag:tar.TypeReg, Mode:04755},
		"fifo": {Name:"deploy/pipe", Typeflag:tar.TypeFifo, Mode:0644},
		"missing-parent": {Name:"deploy/missing/file", Typeflag:tar.TypeReg, Mode:0644},
		"duplicate": {Name:"deploy", Typeflag:tar.TypeDir, Mode:0755},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			archive := filepath.Join(root,"bundle.tgz")
			f, err := os.Create(archive)
			if err != nil { t.Fatal(err) }
			gz := gzip.NewWriter(f)
			tw := tar.NewWriter(gz)
			if err := tw.WriteHeader(&tar.Header{Name:"deploy", Typeflag:tar.TypeDir, Mode:0755}); err != nil { t.Fatal(err) }
			if err := tw.WriteHeader(&entry); err != nil { t.Fatal(err) }
			if err := tw.Close(); err != nil { t.Fatal(err) }
			if err := gz.Close(); err != nil { t.Fatal(err) }
			if err := f.Close(); err != nil { t.Fatal(err) }
			if _, _, err := receiveTestArchive(root,archive,strings.Repeat("0",64)); err == nil || strings.Contains(err.Error(),"do not match the expected SHA-256") { t.Fatalf("unsafe entry was not rejected before digest verification: %v",err) }
			entries, err := os.ReadDir(filepath.Join(root,".bluegreen","bundles"))
			if err != nil || len(entries) != 0 { t.Fatalf("unsafe archive left artifacts: %v %v",entries,err) }
		})
	}
}

func TestArchiveDeployDoesNotUseMutableSource(t *testing.T) {
	source := testRoot(t)
	root := filepath.Join(t.TempDir(),"demo")
	if err := os.Mkdir(root,0700); err != nil { t.Fatal(err) }
	prepareTestEdge(t,root,&fakeRunner{})
	registerTestProject(t,root)
	if err := os.RemoveAll(filepath.Join(source,"deploy","infrastructure")); err != nil { t.Fatal(err) }
	archive := filepath.Join(root,"bundle.tgz")
	id, err := PackBundle(source,archive)
	if err != nil { t.Fatal(err) }
	if err := os.RemoveAll(filepath.Join(root,"deploy")); err != nil { t.Fatal(err) }
	c := Controller{Root:root,EnvFile:filepath.Join(root,".env"),Runner:&remoteTestRunner{}}
	if err := c.DeployArchive(context.Background(),release("v1"),archive,id); err != nil { t.Fatal(err) }
	state,err := readState(filepath.Join(root,".bluegreen"))
	if err != nil || state.ActiveBundle != id { t.Fatalf("wrong retained bundle: %+v %v",state,err) }
}

func TestArchiveFailureNeverFallsBackToLocalContract(t *testing.T) {
	root := testRoot(t)
	c := Controller{Root:root,Runner:&fakeRunner{}}
	if err := c.DeployArchive(context.Background(),release("v1"),"",strings.Repeat("a",64)); err == nil { t.Fatal("invalid archive selected local source") }
	if _, err := os.Stat(filepath.Join(root,".bluegreen","state.json")); !os.IsNotExist(err) { t.Fatal("invalid archive changed state") }
}
