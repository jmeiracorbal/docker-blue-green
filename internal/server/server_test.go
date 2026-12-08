package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	_ = binary.Write(&wire, binary.BigEndian, uint32(11))
	wire.WriteString("ssh-ed25519")
	_ = binary.Write(&wire, binary.BigEndian, uint32(len(public)))
	wire.Write(public)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(wire.Bytes())
}

func TestReadPublicKey(t *testing.T) {
	key := testKey(t)
	got, err := readPublicKey(strings.NewReader(key + " ci@example.com\n"))
	if err != nil || got != key {
		t.Fatalf("public key: %q, %v", got, err)
	}
	for _, invalid := range []string{
		"ssh-ed25519 invalid", "ssh-rsa AAAA", "restrict " + key,
		key + "\n" + key, "-----BEGIN OPENSSH PRIVATE KEY-----",
		strings.Repeat("x", 4097),
	} {
		if _, err := readPublicKey(strings.NewReader(invalid)); err == nil {
			t.Fatalf("accepted malformed public key")
		}
	}
}

func TestAuthorizePreservesExistingKeysAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	first, second := testKey(t), testKey(t)
	if err := authorize(home, first); err != nil {
		t.Fatal(err)
	}
	if err := authorize(home, second); err != nil {
		t.Fatal(err)
	}
	if err := authorize(home, first); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".ssh", "authorized_keys")
	b, err := os.ReadFile(path)
	if err != nil || string(b) != first+"\n"+second+"\n" {
		t.Fatalf("unexpected keys: %s (%v)", b, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("unexpected key permissions: %v", err)
	}
	restricted := "restrict,command=\"true\" " + first + "\n"
	if err := os.WriteFile(path, []byte(restricted), 0600); err != nil {
		t.Fatal(err)
	}
	if err := authorize(home, first); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	if string(b) != restricted {
		t.Fatal("an existing restricted key was bypassed")
	}
}

func TestAuthorizeRejectsSymlink(t *testing.T) {
	home := t.TempDir()
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(home, ".ssh", "authorized_keys")); err != nil {
		t.Fatal(err)
	}
	if err := authorize(home, testKey(t)); err == nil {
		t.Fatal("accepted symlink")
	}
	b, _ := os.ReadFile(target)
	if string(b) != "unchanged" {
		t.Fatal("modified symlink target")
	}
}

type edgeRunner struct {
	calls []string
	fail bool
}

func (r *edgeRunner) Run(_ context.Context, _ string, _ []string, name string, args ...string) error {
	r.calls = append(r.calls, name+" "+strings.Join(args, " "))
	if r.fail {
		return errors.New("simulated Docker failure")
	}
	return nil
}

func TestPrepareProjectSharedEdgeAndRetry(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	r := &edgeRunner{}
	settings := map[string]string{"CADDY_ACME_EMAIL":"admin@example.invalid","HTTP_PORT":"18080","HTTPS_PORT":"18443"}
	root, err := prepareProject(ctx, home, "first", settings, r)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".env")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(original), "CADDY_ACME_EMAIL=admin@example.invalid") {
		t.Fatalf("unexpected settings: %s", original)
	}
	extra := append(append([]byte{}, original...), []byte("APP_MODE=production\n")...)
	if err := os.WriteFile(path, extra, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareProject(ctx, home, "first", settings, r); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(after, extra) {
		t.Fatal("existing project environment overwritten")
	}
	second, err := prepareProject(ctx, home, "second", nil, r)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := os.ReadFile(filepath.Join(second, ".env"))
	if !bytes.Equal(other, original) {
		t.Fatal("second project did not reuse shared Edge")
	}
	if _, err := prepareProject(ctx, home, "conflict", map[string]string{"HTTP_PORT":"19080"}, r); err == nil {
		t.Fatal("conflicting port accepted")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "conflict", ".env")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created conflicting project environment")
	}
	r.fail = true
	if _, err := prepareProject(ctx, home, "retry", nil, r); err == nil {
		t.Fatal("expected Docker error")
	}
	r.fail = false
	if _, err := prepareProject(ctx, home, "retry", nil, r); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"edge", "../outside", "", "invalid/name"} {
		if _, err := prepareProject(ctx, home, name, nil, r); err == nil {
			t.Fatalf("accepted invalid project %q", name)
		}
	}
}

func TestPrepareProjectRejectsSymlinkDirectory(t *testing.T) {
	home := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(home, ".local")); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareProject(context.Background(), home, "demo", nil, &edgeRunner{}); err == nil {
		t.Fatal("accepted redirected home directory")
	}
}
