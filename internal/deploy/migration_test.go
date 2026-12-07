package deploy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type migrationRunner struct {
	fakeRunner
	badIdentity bool
}

func (r *migrationRunner) Output(ctx context.Context, dir string, env []string, bin string, args ...string) (string, error) {
	if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
		r.calls = append(r.calls, bin+" "+strings.Join(args, " "))
		return "sha256:" + strings.Repeat("a", 64), nil
	}
	if len(args) >= 3 && args[0] == "inspect" && strings.Contains(args[2], ".Image") {
		r.calls = append(r.calls, bin+" "+strings.Join(args, " "))
		slot := ""
		for _, v := range env {
			if strings.HasPrefix(v, "DEPLOYMENT_SLOT=") {
				slot = strings.TrimPrefix(v, "DEPLOYMENT_SLOT=")
			}
		}
		image := "sha256:" + strings.Repeat("a", 64)
		if r.badIdentity {
			image = "sha256:" + strings.Repeat("b", 64)
		}
		health := "healthy"
		if r.unhealthy {
			health = "unhealthy"
		}
		return strings.Join([]string{image, "demo-" + slot, "api", "true", health}, "\t"), nil
	}
	return r.fakeRunner.Output(ctx, dir, env, bin, args...)
}

func archiveForMigration(t *testing.T, root, version string) HistoricalBundle {
	t.Helper()
	archive := t.TempDir()
	if err := copyBundleTree(filepath.Join(root, "deploy"), filepath.Join(archive, "deploy")); err != nil {
		t.Fatal(err)
	}
	id, err := BundleDigest(archive)
	if err != nil {
		t.Fatal(err)
	}
	return HistoricalBundle{Root: archive, Version: version, SHA256: id}
}

func legacyFixture(t *testing.T, withPrevious bool) (Controller, *migrationRunner, Migration, State) {
	t.Helper()
	root := testRoot(t)
	previous := release("v1")
	active := release("v2")
	m := Migration{Project: "demo"}
	if withPrevious {
		m.Previous = archiveForMigration(t, root, previous.Version)
	}
	compose := filepath.Join(root, "deploy", "compose.yml")
	file, err := os.OpenFile(compose, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("\n# active historical revision\n"); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	m.Active = archiveForMigration(t, root, active.Version)
	state := State{
		ActiveSlot: "green", ActiveVersion: active.Version, ActiveHash: hash(active),
		ActiveImages: active.Images, ActiveRoutes: active.Routes, AutoReconcilePaused: true,
	}
	if withPrevious {
		state.PreviousSlot, state.PreviousVersion, state.PreviousHash = "blue", previous.Version, hash(previous)
		state.PreviousImages, state.PreviousRoutes = previous.Images, previous.Routes
	}
	if err := saveState(filepath.Join(root, ".bluegreen"), state); err != nil {
		t.Fatal(err)
	}
	// The uploaded contract is neither historical version.
	if err := os.WriteFile(compose, []byte("unrelated incoming revision\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runner := &migrationRunner{}
	return Controller{Root: root, Runner: runner}, runner, m, state
}

func stateBytes(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, ".bluegreen", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMigrateLegacySlotsAndRollback(t *testing.T) {
	c, runner, m, before := legacyFixture(t, true)
	ctx := context.Background()
	if err := c.Migrate(ctx, m); err != nil {
		t.Fatal(err)
	}
	state, err := readState(filepath.Join(c.Root, ".bluegreen"))
	if err != nil {
		t.Fatal(err)
	}
	if state.ActiveBundle != m.Active.SHA256 || state.PreviousBundle != m.Previous.SHA256 ||
		state.ActiveHash != bundleReleaseHash(before.ActiveHash, m.Active.SHA256) ||
		state.PreviousHash != bundleReleaseHash(before.PreviousHash, m.Previous.SHA256) ||
		!state.AutoReconcilePaused || state.ActiveSlot != before.ActiveSlot || state.PreviousSlot != before.PreviousSlot {
		t.Fatalf("migration changed slot state or lost historical identity: %+v", state)
	}
	for _, call := range runner.calls {
		if !strings.Contains(call, " ps -q ") && !strings.Contains(call, " inspect --format ") {
			t.Fatalf("migration executed a non-read-only command: %s", call)
		}
	}
	first := stateBytes(t, c.Root)
	if err := c.Migrate(ctx, m); err != nil {
		t.Fatal(err)
	}
	if stateBytes(t, c.Root) != first {
		t.Fatal("retry rewrote migrated state")
	}
	entries, err := os.ReadDir(filepath.Join(c.Root, ".bluegreen", "bundles"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("unexpected retained trees: %v (%v)", entries, err)
	}
	if err := c.Rollback(ctx, "demo"); err != nil {
		t.Fatal(err)
	}
	state, err = readState(filepath.Join(c.Root, ".bluegreen"))
	if err != nil || state.ActiveBundle != m.Previous.SHA256 || state.PreviousBundle != m.Active.SHA256 {
		t.Fatalf("rollback did not restore migrated history: %+v %v", state, err)
	}
}

func TestMigrateLegacyInitialRelease(t *testing.T) {
	c, _, m, _ := legacyFixture(t, false)
	if err := c.Migrate(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	state, err := readState(filepath.Join(c.Root, ".bluegreen"))
	if err != nil || state.ActiveBundle != m.Active.SHA256 || state.PreviousBundle != "" {
		t.Fatalf("unexpected history: %+v %v", state, err)
	}
	if err := c.Rollback(context.Background(), "demo"); err == nil {
		t.Fatal("migration invented a previous release")
	}
}

func TestMigrationRejectsUnverifiedHistory(t *testing.T) {
	cases := []struct {
		name string
		change func(*testing.T, Controller, *migrationRunner, *Migration, *State)
	}{
		{"missing previous", func(_ *testing.T, _ Controller, _ *migrationRunner, m *Migration, _ *State) { m.Previous = HistoricalBundle{} }},
		{"version mismatch", func(_ *testing.T, _ Controller, _ *migrationRunner, m *Migration, _ *State) { m.Active.Version = "v999" }},
		{"digest mismatch", func(_ *testing.T, _ Controller, _ *migrationRunner, m *Migration, _ *State) { m.Active.SHA256 = strings.Repeat("f", 64) }},
		{"mutable source", func(_ *testing.T, c Controller, _ *migrationRunner, m *Migration, _ *State) { m.Active.Root = c.Root }},
		{"invalid state hash", func(_ *testing.T, _ Controller, _ *migrationRunner, _ *Migration, s *State) { s.ActiveHash = strings.Repeat("f", 64) }},
		{"pending deployment", func(_ *testing.T, _ Controller, _ *migrationRunner, _ *Migration, s *State) { s.Phase = "switching" }},
		{"different container image", func(_ *testing.T, _ Controller, r *migrationRunner, _ *Migration, _ *State) { r.badIdentity = true }},
		{"unhealthy container", func(_ *testing.T, _ Controller, r *migrationRunner, _ *Migration, _ *State) { r.unhealthy = true }},
		{"modified archive", func(t *testing.T, _ Controller, _ *migrationRunner, m *Migration, _ *State) {
			if err := os.WriteFile(filepath.Join(m.Active.Root, "deploy", "compose.yml"), []byte("tampered"), 0644); err != nil { t.Fatal(err) }
		}},
		{"symbolic link", func(t *testing.T, _ Controller, _ *migrationRunner, m *Migration, _ *State) {
			if err := os.Symlink("/etc/passwd", filepath.Join(m.Active.Root, "deploy", "symlink")); err != nil { t.Fatal(err) }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, runner, m, s := legacyFixture(t, true)
			tc.change(t, c, runner, &m, &s)
			if err := saveState(filepath.Join(c.Root, ".bluegreen"), s); err != nil { t.Fatal(err) }
			before := stateBytes(t, c.Root)
			if err := c.Migrate(context.Background(), m); err == nil { t.Fatal("accepted unverifiable history") }
			if stateBytes(t, c.Root) != before { t.Fatal("failed migration changed persisted state") }
			entries, err := os.ReadDir(filepath.Join(c.Root, ".bluegreen", "bundles"))
			if err == nil && len(entries) != 0 { t.Fatalf("failed migration left prepared trees: %v", entries) }
			if err != nil && !os.IsNotExist(err) { t.Fatal(err) }
		})
	}
}

func TestMigrateRetryRejectsCorruptedRetainedBundle(t *testing.T) {
	c, _, m, _ := legacyFixture(t, true)
	if err := c.Migrate(context.Background(), m); err != nil { t.Fatal(err) }
	before := stateBytes(t, c.Root)
	path := filepath.Join(c.Root, ".bluegreen", "bundles", m.Active.SHA256, "deploy", "compose.yml")
	if err := os.WriteFile(path, []byte("corrupt"), 0644); err != nil { t.Fatal(err) }
	if err := c.Migrate(context.Background(), m); err == nil { t.Fatal("retry accepted corrupt retained bundle") }
	if stateBytes(t, c.Root) != before { t.Fatal("retry changed state") }
}
