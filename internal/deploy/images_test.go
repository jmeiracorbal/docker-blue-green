package deploy

import (
	"context"
	"strings"
	"testing"
)

func releaseWithDigest(version, digit string) Release {
	r := release(version)
	r.Images["api"] = "ghcr.io/example/api@sha256:" + strings.Repeat(digit, 64)
	return r
}

func removals(calls []string) []string {
	var out []string
	for _, call := range calls {
		if strings.HasPrefix(call, "docker image rm ") {
			out = append(out, strings.TrimPrefix(call, "docker image rm "))
		}
	}
	return out
}

func TestDeployRemovesImagesNoRetainedReleaseReferences(t *testing.T) {
	root := testRoot(t)
	runner := &fakeRunner{}
	c := Controller{Root: root, Runner: runner}
	ctx := context.Background()
	for _, r := range []Release{releaseWithDigest("v1", "1"), releaseWithDigest("v2", "2")} {
		if err := c.Deploy(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	old := "ghcr.io/example/api@sha256:" + strings.Repeat("0", 64)
	v1 := "ghcr.io/example/api@sha256:" + strings.Repeat("1", 64)
	v2 := "ghcr.io/example/api@sha256:" + strings.Repeat("2", 64)
	other := "ghcr.io/example/apiextra@sha256:" + strings.Repeat("9", 64)
	runner.images = strings.Join([]string{v2, v1, old, old, other, "ghcr.io/example/api@<none>"}, "\n")
	runner.calls = nil
	if err := c.Deploy(ctx, releaseWithDigest("v3", "3")); err != nil {
		t.Fatal(err)
	}
	// After v3: active v3, previous v2. v1 and the older digest are stale; a
	// repository that merely shares a prefix and untagged builds are left alone.
	got := removals(runner.calls)
	want := old + " " + v1
	if len(got) != 1 || !(got[0] == want || got[0] == v1+" "+old) {
		t.Fatalf("expected one removal of the stale digests, got %v", got)
	}
	if strings.Contains(got[0], v2) || strings.Contains(got[0], other) || strings.Contains(got[0], "<none>") {
		t.Fatalf("a retained or unrelated image was removed: %v", got)
	}
}

func TestDeployKeepsTheActiveAndPreviousImagesForRollback(t *testing.T) {
	root := testRoot(t)
	runner := &fakeRunner{}
	c := Controller{Root: root, Runner: runner}
	ctx := context.Background()
	if err := c.Deploy(ctx, releaseWithDigest("v1", "1")); err != nil {
		t.Fatal(err)
	}
	runner.images = "ghcr.io/example/api@sha256:" + strings.Repeat("1", 64)
	runner.calls = nil
	if err := c.Deploy(ctx, releaseWithDigest("v2", "2")); err != nil {
		t.Fatal(err)
	}
	if got := removals(runner.calls); len(got) != 0 {
		t.Fatalf("the previous release image must stay for rollback: %v", got)
	}
}

func TestImageCleanupFailureIsReportedAfterTheSwitch(t *testing.T) {
	root := testRoot(t)
	runner := &fakeRunner{}
	c := Controller{Root: root, Runner: runner}
	ctx := context.Background()
	if err := c.Deploy(ctx, releaseWithDigest("v1", "1")); err != nil {
		t.Fatal(err)
	}
	runner.images = "ghcr.io/example/api@sha256:" + strings.Repeat("0", 64)
	runner.failOn = "docker image rm"
	err := c.Deploy(ctx, releaseWithDigest("v2", "2"))
	if err == nil || !strings.Contains(err.Error(), "prune old images") {
		t.Fatalf("a cleanup failure must be reported, not hidden: %v", err)
	}
	state, serr := readState(root + "/.bluegreen")
	if serr != nil || state.ActiveVersion != "v2" || state.Pending != nil {
		t.Fatalf("the release must stay committed: %+v %v", state, serr)
	}
}
