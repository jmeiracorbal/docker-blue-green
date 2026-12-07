package deploycli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jmeiracorbal/docker-blue-green/internal/deploy"
)

func TestMigrationDigestCommand(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "deploy"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "deploy", "compose.yml"), []byte("services: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	want, err := deploy.BundleDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run([]string{"migrate", "digest", "--dir", root}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != want {
		t.Fatalf("unexpected digest %q", out.String())
	}
}

func TestMigrationRequiresCompleteEvidence(t *testing.T) {
	for _, args := range [][]string{
		{"migrate"},
		{"migrate", "--project", "demo", "--active-dir", "/archive", "--active-version", "v1"},
		{"migrate", "--project", "demo", "--active-dir", "/archive", "--active-version", "v1", "--active-sha256", strings.Repeat("a", 64), "--previous-dir", "/previous"},
		{"migrate", "digest"},
	} {
		var out bytes.Buffer
		if err := Run(args, &out); err == nil {
			t.Fatalf("accepted incomplete evidence: %v", args)
		}
		if out.Len() != 0 {
			t.Fatal("reported success after invalid migration")
		}
	}
}
