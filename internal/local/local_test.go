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
	target := Target{Root: filepath.Join(t.TempDir(), "sessions")}
	ctx := t.Context()
	for _, name := range []string{"alice", "bob"} {
		s := state{
			Spec:       app.Spec{Session: name, Module: "demo.wasm", Ports: map[string]int{"http": 8080, "health": 9090}},
			Revision:   "aabbccddeeff1234",
			BoundPorts: map[string]int{"http": 8080, "health": 9090},
		}
		dir := filepath.Join(target.Root, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := save(dir, s); err != nil {
			t.Fatal(err)
		}
		ws := filepath.Join(volumeDir(dir), "workspace")
		if err := os.MkdirAll(ws, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if err := target.Down(ctx, "../alice"); err == nil {
		t.Fatal("accepted invalid session")
	}
	// Down keeps the workspace.
	for range 2 {
		if err := target.Down(ctx, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(volumeDir(filepath.Join(target.Root, "alice"))); err != nil {
		t.Fatalf("workspace removed by down: %v", err)
	}
	// Destroy deletes the workspace.
	if err := target.Destroy(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(volumeDir(filepath.Join(target.Root, "alice"))); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("workspace survived destroy: %v", err)
	}

	items, err := target.List(ctx)
	if err != nil || len(items) != 1 || items[0].Session != "bob" || items[0].State != "stopped" {
		t.Fatal(items, err)
	}
}

func TestLegacyStateCanBeListedAndDestroyed(t *testing.T) {
	target := Target{Root: filepath.Join(t.TempDir(), "sessions")}
	dir := filepath.Join(target.Root, "alice")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"Spec":{"session":"alice","module":"echo.wasm","ports":[8080]},"Revision":"aabbccddeeff1234","BoundPorts":[8080]}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(volumeDir(dir), "workspace")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}

	items, err := target.List(t.Context())
	if err != nil || len(items) != 1 || items[0].Session != "alice" {
		t.Fatalf("List failed on legacy state: %+v %v", items, err)
	}
	if err := target.Destroy(t.Context(), "alice"); err != nil {
		t.Fatalf("Destroy failed on legacy state: %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("session dir survived destroy: %v", err)
	}
	if _, err := os.Stat(volumeDir(dir)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("volume dir survived destroy: %v", err)
	}
}
