package local

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/rakyll/wisp/internal/app"
)

func TestSessions(t *testing.T) {
	target := Target{Root: t.TempDir()}
	ctx := t.Context()
	for _, name := range []string{"alice", "bob"} {
		s := state{Spec: app.Spec{Session: name, Module: "demo.wasm"}, Revision: "aabbccddeeff1234"}
		dir := filepath.Join(target.Root, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := save(dir, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := target.Down(ctx, "../alice"); err == nil {
		t.Fatal("accepted invalid session")
	}
	for range 2 {
		if err := target.Down(ctx, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	items, err := target.List(ctx)
	if err != nil || len(items) != 1 || items[0].Session != "bob" || items[0].State != "stopped" {
		t.Fatal(items, err)
	}
}

func TestRetainedVolume(t *testing.T) {
	target := Target{Root: filepath.Join(t.TempDir(), "sessions")}
	spec := app.Spec{Session: "a", Filesystem: app.Filesystem{Size: "2Gi"}}
	dir := filepath.Join(target.Root, spec.Session)
	if err := ensureClaim(dir, spec); err != nil {
		t.Fatal(err)
	}
	spec.Filesystem.Size = "1Gi"
	if ensureClaim(dir, spec) == nil {
		t.Fatal("changed the retained volume size")
	}
	if err := target.Down(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := existingClaim(dir); err != nil {
		t.Fatal(err)
	}
	if err := target.Destroy(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(claimDir(dir)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("claim survived destroy")
	}
	if err := os.MkdirAll(claimDir(dir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := target.Destroy(t.Context(), "a"); err == nil {
		t.Fatal("removed an unowned directory")
	}
}

func TestInvalidPortCanBeRemovedButNotRestarted(t *testing.T) {
	target := Target{Root: t.TempDir()}
	dir := filepath.Join(target.Root, "legacy")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	old := state{Spec: app.Spec{Session: "legacy", Port: 80, Module: "old.wasm"}, Revision: "1234567890abcdef"}
	if err := save(dir, old); err != nil {
		t.Fatal(err)
	}
	if err := target.Restart(t.Context(), "legacy"); err == nil {
		t.Fatal("restarted session with invalid port")
	}
	if err := target.Down(t.Context(), "legacy"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("legacy session was not removed")
	}
}
